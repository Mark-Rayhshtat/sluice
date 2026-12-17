package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	cwltypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/lambdacore"
	lctypes "github.com/aws/aws-sdk-go-v2/service/lambdacore/types"
	"github.com/aws/aws-sdk-go-v2/service/lambdamicrovms"
	mvtypes "github.com/aws/aws-sdk-go-v2/service/lambdamicrovms/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const testAccount = "111122223333"

// --- fakes: each embeds the interface, so an unexpected call panics ---

type fakeSTS struct{}

func (fakeSTS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String(testAccount), Arn: aws.String("arn:aws:iam::" + testAccount + ":user/admin")}, nil
}

type fakeEC2 struct {
	EC2API
	sgs     map[string]ec2types.SecurityGroup // by name
	created *ec2.CreateSecurityGroupInput
	// destroy
	sgDeleteErrs []error
	sgDeleted    []string
}

func (f *fakeEC2) DescribeVpcs(_ context.Context, in *ec2.DescribeVpcsInput, _ ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error) {
	return &ec2.DescribeVpcsOutput{Vpcs: []ec2types.Vpc{{VpcId: aws.String(in.VpcIds[0])}}}, nil
}

func (f *fakeEC2) DescribeSubnets(_ context.Context, in *ec2.DescribeSubnetsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	var out []ec2types.Subnet
	for i, id := range in.SubnetIds {
		out = append(out, ec2types.Subnet{SubnetId: aws.String(id), VpcId: aws.String("vpc-1"), AvailabilityZone: aws.String([]string{"us-east-1a", "us-east-1b"}[i%2])})
	}
	return &ec2.DescribeSubnetsOutput{Subnets: out}, nil
}

func (f *fakeEC2) DescribeSecurityGroups(_ context.Context, in *ec2.DescribeSecurityGroupsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSecurityGroupsOutput, error) {
	name := in.Filters[1].Values[0]
	if g, ok := f.sgs[name]; ok {
		return &ec2.DescribeSecurityGroupsOutput{SecurityGroups: []ec2types.SecurityGroup{g}}, nil
	}
	return &ec2.DescribeSecurityGroupsOutput{}, nil
}

func (f *fakeEC2) CreateSecurityGroup(_ context.Context, in *ec2.CreateSecurityGroupInput, _ ...func(*ec2.Options)) (*ec2.CreateSecurityGroupOutput, error) {
	f.created = in
	return &ec2.CreateSecurityGroupOutput{GroupId: aws.String("sg-new")}, nil
}

type fakeS3 struct {
	S3API
	exists  bool
	headErr error
	tags    []s3types.Tag
	calls   []string
	create  *s3.CreateBucketInput
	tagging *s3.PutBucketTaggingInput
	put     *s3.PutObjectInput
	// destroy
	versions      []s3types.ObjectVersion
	markers       []s3types.DeleteMarkerEntry
	deletedObjs   int
	bucketDeleted bool
}

func statusErr(code int) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: code}},
		Err:      errors.New(http.StatusText(code)),
	}}
}

func (f *fakeS3) HeadBucket(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	if f.headErr != nil {
		return nil, f.headErr
	}
	if !f.exists {
		return nil, statusErr(404)
	}
	return &s3.HeadBucketOutput{}, nil
}

func (f *fakeS3) GetBucketTagging(context.Context, *s3.GetBucketTaggingInput, ...func(*s3.Options)) (*s3.GetBucketTaggingOutput, error) {
	if f.tags == nil {
		return nil, &smithy.GenericAPIError{Code: "NoSuchTagSet"}
	}
	return &s3.GetBucketTaggingOutput{TagSet: f.tags}, nil
}

func (f *fakeS3) CreateBucket(_ context.Context, in *s3.CreateBucketInput, _ ...func(*s3.Options)) (*s3.CreateBucketOutput, error) {
	f.calls = append(f.calls, "CreateBucket")
	f.create = in
	return &s3.CreateBucketOutput{}, nil
}

func (f *fakeS3) PutPublicAccessBlock(context.Context, *s3.PutPublicAccessBlockInput, ...func(*s3.Options)) (*s3.PutPublicAccessBlockOutput, error) {
	f.calls = append(f.calls, "PutPublicAccessBlock")
	return &s3.PutPublicAccessBlockOutput{}, nil
}

func (f *fakeS3) PutBucketEncryption(context.Context, *s3.PutBucketEncryptionInput, ...func(*s3.Options)) (*s3.PutBucketEncryptionOutput, error) {
	f.calls = append(f.calls, "PutBucketEncryption")
	return &s3.PutBucketEncryptionOutput{}, nil
}

func (f *fakeS3) PutBucketVersioning(context.Context, *s3.PutBucketVersioningInput, ...func(*s3.Options)) (*s3.PutBucketVersioningOutput, error) {
	f.calls = append(f.calls, "PutBucketVersioning")
	return &s3.PutBucketVersioningOutput{}, nil
}

func (f *fakeS3) PutBucketTagging(_ context.Context, in *s3.PutBucketTaggingInput, _ ...func(*s3.Options)) (*s3.PutBucketTaggingOutput, error) {
	f.calls = append(f.calls, "PutBucketTagging")
	f.tagging = in
	return &s3.PutBucketTaggingOutput{}, nil
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	f.calls = append(f.calls, "PutObject")
	f.put = in
	return &s3.PutObjectOutput{}, nil
}

type fakeIAM struct {
	IAMAPI
	roles    map[string]iamtypes.Role
	created  map[string]*iam.CreateRoleInput
	inline   map[string][]string
	attached map[string][]string
	putErr   error
	deleted  []string
	// destroy: every role has one inline and one attached policy
	policiesDeleted, policiesDetached int
}

func newFakeIAM() *fakeIAM {
	return &fakeIAM{roles: map[string]iamtypes.Role{}, created: map[string]*iam.CreateRoleInput{},
		inline: map[string][]string{}, attached: map[string][]string{}}
}

func (f *fakeIAM) GetRole(_ context.Context, in *iam.GetRoleInput, _ ...func(*iam.Options)) (*iam.GetRoleOutput, error) {
	if r, ok := f.roles[*in.RoleName]; ok {
		return &iam.GetRoleOutput{Role: &r}, nil
	}
	return nil, &iamtypes.NoSuchEntityException{Message: aws.String("no role")}
}

func (f *fakeIAM) CreateRole(_ context.Context, in *iam.CreateRoleInput, _ ...func(*iam.Options)) (*iam.CreateRoleOutput, error) {
	f.created[*in.RoleName] = in
	arn := "arn:aws:iam::" + testAccount + ":role/" + *in.RoleName
	return &iam.CreateRoleOutput{Role: &iamtypes.Role{Arn: &arn, RoleName: in.RoleName}}, nil
}

func (f *fakeIAM) PutRolePolicy(_ context.Context, in *iam.PutRolePolicyInput, _ ...func(*iam.Options)) (*iam.PutRolePolicyOutput, error) {
	if f.putErr != nil {
		return nil, f.putErr
	}
	f.inline[*in.RoleName] = append(f.inline[*in.RoleName], *in.PolicyDocument)
	return &iam.PutRolePolicyOutput{}, nil
}

func (f *fakeIAM) AttachRolePolicy(_ context.Context, in *iam.AttachRolePolicyInput, _ ...func(*iam.Options)) (*iam.AttachRolePolicyOutput, error) {
	f.attached[*in.RoleName] = append(f.attached[*in.RoleName], *in.PolicyArn)
	return &iam.AttachRolePolicyOutput{}, nil
}

func (f *fakeIAM) DeleteRolePolicy(context.Context, *iam.DeleteRolePolicyInput, ...func(*iam.Options)) (*iam.DeleteRolePolicyOutput, error) {
	return &iam.DeleteRolePolicyOutput{}, nil
}

func (f *fakeIAM) DetachRolePolicy(context.Context, *iam.DetachRolePolicyInput, ...func(*iam.Options)) (*iam.DetachRolePolicyOutput, error) {
	return &iam.DetachRolePolicyOutput{}, nil
}

func (f *fakeIAM) DeleteRole(_ context.Context, in *iam.DeleteRoleInput, _ ...func(*iam.Options)) (*iam.DeleteRoleOutput, error) {
	f.deleted = append(f.deleted, *in.RoleName)
	return &iam.DeleteRoleOutput{}, nil
}

type fakeLogs struct {
	LogsAPI
	exists    bool
	tags      map[string]string
	created   *cloudwatchlogs.CreateLogGroupInput
	retention int32
	deleted   bool
}

func (f *fakeLogs) DescribeLogGroups(_ context.Context, in *cloudwatchlogs.DescribeLogGroupsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.DescribeLogGroupsOutput, error) {
	if !f.exists {
		return &cloudwatchlogs.DescribeLogGroupsOutput{}, nil
	}
	return &cloudwatchlogs.DescribeLogGroupsOutput{LogGroups: []cwltypes.LogGroup{
		{LogGroupName: aws.String(*in.LogGroupNamePrefix + "-other"), Arn: aws.String("arn:other:*")},
		{LogGroupName: in.LogGroupNamePrefix, Arn: aws.String("arn:aws:logs:us-east-1:" + testAccount + ":log-group:" + *in.LogGroupNamePrefix + ":*")},
	}}, nil
}

func (f *fakeLogs) ListTagsForResource(_ context.Context, in *cloudwatchlogs.ListTagsForResourceInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.ListTagsForResourceOutput, error) {
	if strings.HasSuffix(*in.ResourceArn, ":*") {
		return nil, errors.New("tags need the ARN without :*")
	}
	return &cloudwatchlogs.ListTagsForResourceOutput{Tags: f.tags}, nil
}

func (f *fakeLogs) CreateLogGroup(_ context.Context, in *cloudwatchlogs.CreateLogGroupInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogGroupOutput, error) {
	f.created = in
	return &cloudwatchlogs.CreateLogGroupOutput{}, nil
}

func (f *fakeLogs) PutRetentionPolicy(_ context.Context, in *cloudwatchlogs.PutRetentionPolicyInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.PutRetentionPolicyOutput, error) {
	f.retention = *in.RetentionInDays
	return &cloudwatchlogs.PutRetentionPolicyOutput{}, nil
}

type fakeConn struct {
	ConnectorAPI
	existing   string // ARN of an existing connector named nc-sluice-agent
	states     []lctypes.NetworkConnectorState
	created    *lambdacore.CreateNetworkConnectorInput
	createErrs []error // returned by the first CreateNetworkConnector calls
	subnets    []string
	sgIDs      []string // security groups of the existing connector
	// destroy
	deleted       bool
	deletingPolls int // DELETING answers before ResourceNotFound
}

func (f *fakeConn) ListNetworkConnectors(context.Context, *lambdacore.ListNetworkConnectorsInput, ...func(*lambdacore.Options)) (*lambdacore.ListNetworkConnectorsOutput, error) {
	out := &lambdacore.ListNetworkConnectorsOutput{NetworkConnectors: []lctypes.NetworkConnectorSummary{
		{Name: aws.String("someone-else"), Arn: aws.String("arn:other")},
	}}
	if f.existing != "" {
		out.NetworkConnectors = append(out.NetworkConnectors, lctypes.NetworkConnectorSummary{Name: aws.String(DefaultConnector), Arn: aws.String(f.existing)})
	}
	return out, nil
}

func (f *fakeConn) GetNetworkConnector(context.Context, *lambdacore.GetNetworkConnectorInput, ...func(*lambdacore.Options)) (*lambdacore.GetNetworkConnectorOutput, error) {
	if f.deleted {
		if f.deletingPolls > 0 {
			f.deletingPolls--
			return &lambdacore.GetNetworkConnectorOutput{State: lctypes.NetworkConnectorStateDeleting}, nil
		}
		return nil, &lctypes.ResourceNotFoundException{Message: aws.String("gone")}
	}
	st := f.states[0]
	if len(f.states) > 1 {
		f.states = f.states[1:]
	}
	sgs := f.sgIDs
	if sgs == nil {
		sgs = []string{"sg-1"}
	}
	return &lambdacore.GetNetworkConnectorOutput{State: st, StateReason: aws.String("reason"),
		Configuration: &lctypes.NetworkConnectorConfigurationMemberVpcEgressConfiguration{
			Value: lctypes.NetworkConnectorVpcEgressConfiguration{SubnetIds: f.subnets, SecurityGroupIds: sgs},
		}}, nil
}

func (f *fakeConn) CreateNetworkConnector(_ context.Context, in *lambdacore.CreateNetworkConnectorInput, _ ...func(*lambdacore.Options)) (*lambdacore.CreateNetworkConnectorOutput, error) {
	if len(f.createErrs) > 0 {
		err := f.createErrs[0]
		f.createErrs = f.createErrs[1:]
		return nil, err
	}
	f.created = in
	return &lambdacore.CreateNetworkConnectorOutput{Arn: aws.String("arn:aws:lambda:us-east-1:" + testAccount + ":network-connector:nc-new")}, nil
}

type fakeImages struct {
	ImageAPI
	existing string // ARN of an existing image
	gets     []lambdamicrovms.GetMicrovmImageOutput
	created  *lambdamicrovms.CreateMicrovmImageInput
	updated  *lambdamicrovms.UpdateMicrovmImageInput
	// destroy
	microvms        []mvtypes.MicrovmItem
	deleteErr       error // first DeleteMicrovmImage call
	deleted         bool
	versionsDeleted []string
}

func (f *fakeImages) ListMicrovmImages(context.Context, *lambdamicrovms.ListMicrovmImagesInput, ...func(*lambdamicrovms.Options)) (*lambdamicrovms.ListMicrovmImagesOutput, error) {
	if f.existing == "" {
		return &lambdamicrovms.ListMicrovmImagesOutput{}, nil
	}
	return &lambdamicrovms.ListMicrovmImagesOutput{Items: []mvtypes.MicrovmImageSummary{
		{Name: aws.String(DefaultImage), ImageArn: aws.String(f.existing), State: mvtypes.MicrovmImageStateCreated},
	}}, nil
}

func (f *fakeImages) GetMicrovmImage(context.Context, *lambdamicrovms.GetMicrovmImageInput, ...func(*lambdamicrovms.Options)) (*lambdamicrovms.GetMicrovmImageOutput, error) {
	if f.deleted {
		return nil, &mvtypes.ResourceNotFoundException{Message: aws.String("gone")}
	}
	out := f.gets[0]
	if len(f.gets) > 1 {
		f.gets = f.gets[1:]
	}
	return &out, nil
}

func (f *fakeImages) CreateMicrovmImage(_ context.Context, in *lambdamicrovms.CreateMicrovmImageInput, _ ...func(*lambdamicrovms.Options)) (*lambdamicrovms.CreateMicrovmImageOutput, error) {
	f.created = in
	return &lambdamicrovms.CreateMicrovmImageOutput{ImageArn: aws.String("arn:aws:lambda:us-east-1:" + testAccount + ":microvm-image:sluice-agent")}, nil
}

func (f *fakeImages) UpdateMicrovmImage(_ context.Context, in *lambdamicrovms.UpdateMicrovmImageInput, _ ...func(*lambdamicrovms.Options)) (*lambdamicrovms.UpdateMicrovmImageOutput, error) {
	f.updated = in
	return &lambdamicrovms.UpdateMicrovmImageOutput{}, nil
}

func img(state mvtypes.MicrovmImageState, active, failed string, tags map[string]string) lambdamicrovms.GetMicrovmImageOutput {
	o := lambdamicrovms.GetMicrovmImageOutput{State: state, Tags: tags}
	if active != "" {
		o.LatestActiveImageVersion = aws.String(active)
	}
	if failed != "" {
		o.LatestFailedImageVersion = aws.String(failed)
	}
	return o
}

// --- setup ---

type world struct {
	ec2   *fakeEC2
	s3    *fakeS3
	iam   *fakeIAM
	logs  *fakeLogs
	conn  *fakeConn
	imgs  *fakeImages
	out   *bytes.Buffer
	r     *Runner
	clock time.Time
}

func testConfig() Config {
	c, err := ParseConfig([]byte("init:\n  network:\n    vpc_id: vpc-1\n    subnets: [subnet-a, subnet-b]\n  tags:\n    team: platform\n"))
	if err != nil {
		panic(err)
	}
	return c
}

// newWorld returns a runner over fakes where nothing exists yet.
func newWorld(answers string) *world {
	w := &world{
		ec2:   &fakeEC2{sgs: map[string]ec2types.SecurityGroup{}},
		s3:    &fakeS3{},
		iam:   newFakeIAM(),
		logs:  &fakeLogs{},
		conn:  &fakeConn{states: []lctypes.NetworkConnectorState{lctypes.NetworkConnectorStatePending, lctypes.NetworkConnectorStateActive}, subnets: []string{"subnet-a", "subnet-b"}},
		imgs:  &fakeImages{gets: []lambdamicrovms.GetMicrovmImageOutput{img(mvtypes.MicrovmImageStateCreating, "", "", nil), img(mvtypes.MicrovmImageStateCreated, "1.0", "", nil)}},
		out:   &bytes.Buffer{},
		clock: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
	}
	w.r = &Runner{
		Cfg:      testConfig(),
		C:        Clients{STS: fakeSTS{}, EC2: w.ec2, S3: w.s3, IAM: w.iam, Logs: w.logs, Connectors: w.conn, Images: w.imgs},
		Region:   "us-east-1",
		Prompt:   NewPrompter(strings.NewReader(answers), io.Discard, false),
		Out:      w.out,
		Artifact: func() ([]byte, string, error) { return []byte("zip"), "test agent", nil },
		Version:  "v-test",
		Now:      func() time.Time { return w.clock },
		Poll:     time.Millisecond,
		IAMWait:  time.Second, ConnectorWait: time.Second, ImageWait: time.Second,
	}
	return w
}

// existingEverything makes every resource exist and be tagged by sluice.
func (w *world) existingEverything() {
	sluice := map[string]string{TagManagedBy: ManagedByValue}
	w.s3.exists = true
	w.s3.tags = []s3types.Tag{{Key: aws.String(TagManagedBy), Value: aws.String(ManagedByValue)}}
	w.logs.exists, w.logs.tags = true, sluice
	for _, n := range []string{DefaultBuildRole, DefaultExecutionRole, DefaultOperatorRole} {
		w.iam.roles[n] = iamtypes.Role{Arn: aws.String("arn:aws:iam::" + testAccount + ":role/" + n),
			Tags: []iamtypes.Tag{{Key: aws.String(TagManagedBy), Value: aws.String(ManagedByValue)}}}
	}
	w.ec2.sgs[DefaultSecurityGroup] = ec2types.SecurityGroup{GroupId: aws.String("sg-1"),
		Tags: []ec2types.Tag{{Key: aws.String(TagManagedBy), Value: aws.String(ManagedByValue)}}}
	w.conn.existing = "arn:aws:lambda:us-east-1:" + testAccount + ":network-connector:nc-1"
	w.conn.states = []lctypes.NetworkConnectorState{lctypes.NetworkConnectorStateActive}
	w.imgs.existing = "arn:aws:lambda:us-east-1:" + testAccount + ":microvm-image:sluice-agent"
	w.imgs.gets = []lambdamicrovms.GetMicrovmImageOutput{img(mvtypes.MicrovmImageStateCreated, "3.0", "", sluice)}
}

// --- tests ---

func TestRunCreatesEverything(t *testing.T) {
	w := newWorld("a\n") // "a" answers yes to this and every later question
	res, err := w.r.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, w.out)
	}

	bucket := DefaultBucket(testAccount, "us-east-1")
	if res.Bucket != bucket || res.ImageVersion != "1.0" ||
		res.ImageArn != "arn:aws:lambda:us-east-1:"+testAccount+":microvm-image:sluice-agent" ||
		res.ExecutionRoleArn != "arn:aws:iam::"+testAccount+":role/"+DefaultExecutionRole ||
		!strings.HasSuffix(res.ConnectorArn, ":nc-new") {
		t.Fatalf("result = %+v", res)
	}

	// Bucket: private, encrypted, versioned, tagged; no LocationConstraint in us-east-1.
	want := "CreateBucket PutPublicAccessBlock PutBucketEncryption PutBucketVersioning PutBucketTagging PutObject"
	if got := strings.Join(w.s3.calls, " "); got != want {
		t.Errorf("s3 calls = %s", got)
	}
	if w.s3.create.CreateBucketConfiguration != nil {
		t.Error("us-east-1 bucket must not send a LocationConstraint")
	}
	tagMap := map[string]string{}
	for _, tg := range w.s3.tagging.Tagging.TagSet {
		tagMap[*tg.Key] = *tg.Value
	}
	if tagMap[TagManagedBy] != ManagedByValue || tagMap[TagComponent] != ComponentBucket ||
		tagMap[TagVersion] != "v-test" || tagMap[TagCreatedAt] != "2026-12-17T10:00:00Z" || tagMap["team"] != "platform" {
		t.Errorf("bucket tags = %v", tagMap)
	}

	// Log group: tagged, 7 days.
	if w.logs.created.Tags[TagComponent] != ComponentLogGroup || w.logs.retention != LogRetentionDays {
		t.Errorf("log group: tags %v retention %d", w.logs.created.Tags, w.logs.retention)
	}

	// Roles.
	if !strings.Contains(*w.iam.created[DefaultBuildRole].AssumeRolePolicyDocument, `"aws:SourceAccount":"`+testAccount+`"`) {
		t.Errorf("build role trust = %s", *w.iam.created[DefaultBuildRole].AssumeRolePolicyDocument)
	}
	if !strings.Contains(w.iam.inline[DefaultBuildRole][0], "arn:aws:s3:::"+bucket+"/*") {
		t.Errorf("build policy = %s", w.iam.inline[DefaultBuildRole][0])
	}
	if !strings.Contains(w.iam.inline[DefaultExecutionRole][0], "log-group:/aws/lambda-microvms/*") ||
		strings.Contains(w.iam.inline[DefaultExecutionRole][0], "s3:") {
		t.Errorf("execution policy = %s", w.iam.inline[DefaultExecutionRole][0])
	}
	if got := w.iam.attached[DefaultOperatorRole]; len(got) != 1 || got[0] != "arn:aws:iam::aws:policy/AWSLambdaNetworkConnectorOperatorPolicy" {
		t.Errorf("operator policies = %v", got)
	}

	// Security group: in the VPC, Name tag.
	sg := w.ec2.created
	if *sg.GroupName != DefaultSecurityGroup || *sg.VpcId != "vpc-1" {
		t.Errorf("security group = %s in %s", *sg.GroupName, *sg.VpcId)
	}
	var named bool
	for _, tg := range sg.TagSpecifications[0].Tags {
		named = named || (*tg.Key == TagName && *tg.Value == DefaultSecurityGroup)
	}
	if !named {
		t.Error("security group has no Name tag")
	}

	// Connector: config subnets, new SG, operator role; waited from PENDING to ACTIVE.
	vc := w.conn.created.Configuration.(*lctypes.NetworkConnectorConfigurationMemberVpcEgressConfiguration).Value
	if !sameSet(vc.SubnetIds, []string{"subnet-a", "subnet-b"}) || vc.SecurityGroupIds[0] != "sg-new" ||
		vc.AssociatedComputeResourceTypes[0] != lctypes.ComputeResourceTypeMicroVm ||
		*w.conn.created.OperatorRole != "arn:aws:iam::"+testAccount+":role/"+DefaultOperatorRole {
		t.Errorf("connector = %+v role %s", vc, *w.conn.created.OperatorRole)
	}

	// Image: artifact under a timestamped key, logs to the log group, hooks enabled.
	if *w.s3.put.Key != "sluice-agent/20261217-100000/sluice-agent.zip" {
		t.Errorf("artifact key = %s", *w.s3.put.Key)
	}
	ci := w.imgs.created
	uri := ci.CodeArtifact.(*mvtypes.CodeArtifactMemberUri).Value
	if uri != "s3://"+bucket+"/sluice-agent/20261217-100000/sluice-agent.zip" {
		t.Errorf("code artifact = %s", uri)
	}
	if lg := ci.Logging.(*mvtypes.LoggingMemberCloudWatch).Value.LogGroup; *lg != DefaultLogGroup {
		t.Errorf("log group = %s", *lg)
	}
	if *ci.Hooks.Port != 8080 || ci.Hooks.MicrovmHooks.Run != mvtypes.HookStateEnabled ||
		*ci.BaseImageArn != "arn:aws:lambda:us-east-1:aws:microvm-image:al2023-1" ||
		*ci.BuildRoleArn != "arn:aws:iam::"+testAccount+":role/"+DefaultBuildRole ||
		ci.CpuConfigurations[0].Architecture != mvtypes.ArchitectureArm64 {
		t.Errorf("image input = %+v", ci)
	}
}

func TestRunFindsEverythingAndCreatesNothing(t *testing.T) {
	w := newWorld("") // any question would read EOF = no
	w.existingEverything()
	res, err := w.r.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, w.out)
	}
	if res.ImageVersion != "3.0" || res.ConnectorArn != w.conn.existing {
		t.Fatalf("result = %+v", res)
	}
	if len(w.s3.calls) != 0 || len(w.iam.created) != 0 || w.ec2.created != nil || w.conn.created != nil || w.imgs.created != nil || w.logs.created != nil {
		t.Fatalf("created something: s3 %v iam %v", w.s3.calls, w.iam.created)
	}
	if strings.Contains(w.out.String(), "warning") {
		t.Errorf("unexpected warning:\n%s", w.out)
	}
}

func TestFoundUnmanagedResourceWarns(t *testing.T) {
	w := newWorld("")
	w.existingEverything()
	w.iam.roles[DefaultExecutionRole] = iamtypes.Role{Arn: aws.String("arn:aws:iam::" + testAccount + ":role/" + DefaultExecutionRole)}
	if _, err := w.r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.out.String(), DefaultExecutionRole+"  (warning: not tagged managed-by=sluice") {
		t.Errorf("no warning:\n%s", w.out)
	}
}

func TestAnswerNoStops(t *testing.T) {
	w := newWorld("n\n")
	_, err := w.r.Run(context.Background())
	if !errors.Is(err, ErrDeclined) {
		t.Fatalf("err = %v, want ErrDeclined", err)
	}
	if len(w.s3.calls) != 0 || w.logs.created != nil || len(w.iam.created) != 0 {
		t.Error("something was created after answering no")
	}
}

func TestAnswerYesAsksAgain(t *testing.T) {
	w := newWorld("y\nn\n") // yes to the bucket, no to the log group
	_, err := w.r.Run(context.Background())
	if !errors.Is(err, ErrDeclined) || len(w.s3.calls) == 0 || w.logs.created != nil {
		t.Fatalf("err %v, s3 %v, log group %v", err, w.s3.calls, w.logs.created)
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	w := newWorld("")
	w.r.DryRun = true
	if _, err := w.r.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v\n%s", err, w.out)
	}
	if len(w.s3.calls) != 0 || len(w.iam.created) != 0 || w.ec2.created != nil || w.conn.created != nil || w.imgs.created != nil {
		t.Fatal("dry run created something")
	}
	if n := strings.Count(w.out.String(), "would create"); n != 8 {
		t.Errorf("%d 'would create' lines, want 8:\n%s", n, w.out)
	}
}

func TestBucketInOtherRegionSendsLocation(t *testing.T) {
	w := newWorld("a\n")
	w.r.Region = "eu-west-1"
	if _, err := w.r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := w.s3.create.CreateBucketConfiguration; c == nil || c.LocationConstraint != "eu-west-1" {
		t.Errorf("location = %+v", c)
	}
}

func TestBucketOfAnotherAccountFails(t *testing.T) {
	w := newWorld("a\n")
	w.s3.headErr = statusErr(403)
	_, err := w.r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not accessible") {
		t.Fatalf("err = %v", err)
	}
}

func TestRoleIsRemovedWhenPolicyFails(t *testing.T) {
	w := newWorld("a\n")
	w.iam.putErr = errors.New("access denied")
	_, err := w.r.Run(context.Background())
	if err == nil || len(w.iam.deleted) != 1 || w.iam.deleted[0] != DefaultBuildRole {
		t.Fatalf("err %v, deleted %v", err, w.iam.deleted)
	}
}

func TestConnectorRetriesWhileRoleIsNew(t *testing.T) {
	w := newWorld("a\n")
	w.conn.createErrs = []error{errors.New("InvalidParameterValueException: The role cannot be assumed by Lambda")}
	if _, err := w.r.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v\n%s", err, w.out)
	}
	if w.conn.created == nil {
		t.Fatal("connector not created after retry")
	}
}

func TestFailedConnectorStops(t *testing.T) {
	w := newWorld("")
	w.existingEverything()
	w.conn.states = []lctypes.NetworkConnectorState{lctypes.NetworkConnectorStateFailed}
	_, err := w.r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "FAILED") {
		t.Fatalf("err = %v", err)
	}
}

func TestImageBuildFailureIsReported(t *testing.T) {
	w := newWorld("a\n")
	w.imgs.gets = []lambdamicrovms.GetMicrovmImageOutput{img(mvtypes.MicrovmImageStateCreateFailed, "", "1.0", nil)}
	_, err := w.r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "build failed") || !strings.Contains(err.Error(), DefaultLogGroup) {
		t.Fatalf("err = %v", err)
	}
}

func TestRebuildWaitsForANewVersion(t *testing.T) {
	w := newWorld("y\n")
	w.existingEverything()
	w.r.RebuildImage = true
	w.imgs.gets = []lambdamicrovms.GetMicrovmImageOutput{
		img(mvtypes.MicrovmImageStateCreated, "3.0", "", map[string]string{TagManagedBy: ManagedByValue}), // lookup
		img(mvtypes.MicrovmImageStateCreated, "3.0", "", nil),                                             // update not visible yet
		img(mvtypes.MicrovmImageStateUpdating, "3.0", "", nil),
		img(mvtypes.MicrovmImageStateUpdated, "4.0", "", nil),
	}
	res, err := w.r.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, w.out)
	}
	if res.ImageVersion != "4.0" || w.imgs.updated == nil {
		t.Fatalf("version %s, updated %v", res.ImageVersion, w.imgs.updated != nil)
	}
}

func TestImageWithoutActiveVersionFails(t *testing.T) {
	w := newWorld("")
	w.existingEverything()
	w.imgs.gets = []lambdamicrovms.GetMicrovmImageOutput{img(mvtypes.MicrovmImageStateCreateFailed, "", "1.0", nil)}
	_, err := w.r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no active version") {
		t.Fatalf("err = %v", err)
	}
}
