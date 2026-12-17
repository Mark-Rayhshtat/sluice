package setup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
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
)

// Agent image settings.
const (
	agentPort        = 8080
	baseImage        = "al2023-1"
	artifactFileName = "sluice-agent.zip"

	operatorPolicy   = "AWSLambdaNetworkConnectorOperatorPolicy" // AWS managed
	buildPolicyName  = "sluice-build"
	execPolicyName   = "sluice-runtime-logs"
	placeholderStart = "(new "
)

// ErrDeclined is returned when the user answers no to a creation.
var ErrDeclined = errors.New("declined")

// Runner runs "sluice init". Fields other than the AWS clients have defaults.
type Runner struct {
	Cfg    Config
	C      Clients
	Region string

	Prompt       *Prompter
	Out          io.Writer
	DryRun       bool // only lookups; print what would be created
	RebuildImage bool // publish a new image version even if the image exists

	// Artifact returns the agent code artifact and where it came from.
	Artifact func() ([]byte, string, error)
	Version  string // CLI version, written to the sluice:version tag

	Now           func() time.Time
	Poll          time.Duration // between state checks
	IAMWait       time.Duration // retry time while a new role propagates
	ConnectorWait time.Duration // until the connector is ACTIVE
	ImageWait     time.Duration // until the image build ends

	account   string
	partition string
}

// Result is what init found or created; it fills the "session:" section.
type Result struct {
	Region           string
	Bucket           string
	ImageArn         string
	ImageVersion     string
	ExecutionRoleArn string
	ConnectorArn     string
}

func (r *Runner) defaults() {
	if r.Out == nil {
		r.Out = io.Discard
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.Poll == 0 {
		r.Poll = 5 * time.Second
	}
	if r.IAMWait == 0 {
		r.IAMWait = 90 * time.Second
	}
	if r.ConnectorWait == 0 {
		r.ConnectorWait = 10 * time.Minute
	}
	if r.ImageWait == 0 {
		r.ImageWait = 30 * time.Minute
	}
	if r.Version == "" {
		r.Version = "dev"
	}
}

// Run finds or creates every resource, in dependency order.
func (r *Runner) Run(ctx context.Context) (Result, error) {
	r.defaults()
	if err := r.identity(ctx); err != nil {
		return Result{}, err
	}
	if err := r.checkNetwork(ctx); err != nil {
		return Result{}, err
	}

	bucket := r.Cfg.Bucket
	if bucket == "" {
		bucket = DefaultBucket(r.account, r.Region)
	}
	if err := r.ensureBucket(ctx, bucket); err != nil {
		return Result{}, err
	}
	if err := r.ensureLogGroup(ctx); err != nil {
		return Result{}, err
	}

	buildRole, err := r.ensureRole(ctx, roleSpec{
		kind:      "build role",
		name:      r.Cfg.BuildRole,
		component: ComponentBuildRole,
		about:     "lets Lambda read the agent artifact and write build logs",
		trust:     r.trustLambda(true),
		inline:    map[string]string{buildPolicyName: r.buildPolicy(bucket)},
	})
	if err != nil {
		return Result{}, err
	}
	execRole, err := r.ensureRole(ctx, roleSpec{
		kind:      "execution role",
		name:      r.Cfg.ExecutionRole,
		component: ComponentExecutionRole,
		about:     "identity of the MicroVM; may only write its logs",
		trust:     r.trustLambda(false),
		inline:    map[string]string{execPolicyName: r.execPolicy()},
	})
	if err != nil {
		return Result{}, err
	}
	opRole, err := r.ensureRole(ctx, roleSpec{
		kind:      "connector operator role",
		name:      r.Cfg.OperatorRole,
		component: ComponentOperatorRole,
		about:     "lets Lambda create the connector's network interfaces (AWS managed " + operatorPolicy + ")",
		trust:     r.trustLambda(false),
		managed:   []string{"arn:" + r.partition + ":iam::aws:policy/" + operatorPolicy},
	})
	if err != nil {
		return Result{}, err
	}

	sgID, err := r.ensureSecurityGroup(ctx)
	if err != nil {
		return Result{}, err
	}
	connArn, err := r.ensureConnector(ctx, sgID, opRole)
	if err != nil {
		return Result{}, err
	}
	imageArn, version, err := r.ensureImage(ctx, bucket, buildRole)
	if err != nil {
		return Result{}, err
	}

	return Result{
		Region:           r.Region,
		Bucket:           bucket,
		ImageArn:         imageArn,
		ImageVersion:     version,
		ExecutionRoleArn: execRole,
		ConnectorArn:     connArn,
	}, nil
}

// --- shared flow ---

// lookup is the result of finding a resource.
type lookup struct {
	exists    bool
	id        string            // ARN or id used by later steps
	tags      map[string]string // nil when the service cannot report tags
	tagsKnown bool
	// unmanagedNote replaces "not tagged managed-by=sluice" in messages.
	unmanagedNote string
}

// ensure applies the init rule to one resource: use it when found, otherwise
// ask and create it. plan says what will be created.
func (r *Runner) ensure(kind, name, plan string, find func() (lookup, error), create func() (string, error)) (string, error) {
	l, err := find()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", kind, name, err)
	}
	if l.exists {
		note := ""
		if l.tagsKnown && !managed(l.tags) {
			note = "  (warning: not tagged " + TagManagedBy + "=" + ManagedByValue + "; used as is)"
		}
		r.line("found", kind, name+note)
		return l.id, nil
	}
	if r.DryRun {
		r.line("missing", kind, name+": would create "+plan)
		return placeholderStart + name + ")", nil
	}
	ok, err := r.Prompt.Confirm(fmt.Sprintf("%-8s %-24s %s: %s?", "create", kind, name, plan))
	if err != nil {
		return "", err
	}
	if !ok {
		r.line("skipped", kind, name)
		return "", fmt.Errorf("%s %s was not created; init stopped (later steps need it): %w", kind, name, ErrDeclined)
	}
	id, err := create()
	if err != nil {
		return "", fmt.Errorf("create %s %s: %w", kind, name, err)
	}
	r.line("created", kind, name)
	return id, nil
}

func (r *Runner) line(status, kind, text string) {
	fmt.Fprintf(r.Out, "%-8s %-24s %s\n", status, kind, text)
}

func (r *Runner) tags(component string) map[string]string {
	return defaultTags(component, r.Version, r.Now(), r.Cfg.Tags)
}

func isPlaceholder(id string) bool { return strings.HasPrefix(id, placeholderStart) }

// --- 1. identity, 2. network ---

func (r *Runner) identity(ctx context.Context) error {
	out, err := r.C.STS.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return fmt.Errorf("aws credentials: %w", err)
	}
	r.account = aws.ToString(out.Account)
	arn := aws.ToString(out.Arn)
	if parts := strings.SplitN(arn, ":", 3); len(parts) == 3 && parts[1] != "" {
		r.partition = parts[1]
	} else {
		r.partition = "aws"
	}
	fmt.Fprintf(r.Out, "account  %s  region %s  caller %s\n", r.account, r.Region, arn)
	return nil
}

func (r *Runner) checkNetwork(ctx context.Context) error {
	vpcs, err := r.C.EC2.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{VpcIds: []string{r.Cfg.VpcID}})
	if err != nil {
		return fmt.Errorf("vpc %s: %w", r.Cfg.VpcID, err)
	}
	if len(vpcs.Vpcs) != 1 {
		return fmt.Errorf("vpc %s not found in %s", r.Cfg.VpcID, r.Region)
	}
	subs, err := r.C.EC2.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{SubnetIds: r.Cfg.Subnets})
	if err != nil {
		return fmt.Errorf("subnets: %w", err)
	}
	azs := map[string]bool{}
	found := map[string]bool{}
	for _, s := range subs.Subnets {
		id := aws.ToString(s.SubnetId)
		found[id] = true
		if v := aws.ToString(s.VpcId); v != r.Cfg.VpcID {
			return fmt.Errorf("subnet %s is in %s, not in %s", id, v, r.Cfg.VpcID)
		}
		azs[aws.ToString(s.AvailabilityZone)] = true
	}
	for _, id := range r.Cfg.Subnets {
		if !found[id] {
			return fmt.Errorf("subnet %s not found in %s", id, r.Region)
		}
	}
	zones := sortedKeys(azs)
	r.line("found", "network", fmt.Sprintf("%s, %d subnet(s) in %s", r.Cfg.VpcID, len(r.Cfg.Subnets), strings.Join(zones, ", ")))
	if len(zones) < 2 {
		fmt.Fprintln(r.Out, "note     subnets are in one availability zone; use two or more for availability")
	}
	return nil
}

// --- 3. bucket ---

func (r *Runner) ensureBucket(ctx context.Context, bucket string) error {
	_, err := r.ensure("artifacts bucket", bucket, "private S3 bucket, SSE-S3, versioning",
		func() (lookup, error) { return r.findBucket(ctx, bucket) },
		func() (string, error) {
			in := &s3.CreateBucketInput{Bucket: &bucket}
			if r.Region != "us-east-1" { // us-east-1 rejects a LocationConstraint
				in.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
					LocationConstraint: s3types.BucketLocationConstraint(r.Region),
				}
			}
			if _, err := r.C.S3.CreateBucket(ctx, in); err != nil {
				return "", err
			}
			if _, err := r.C.S3.PutPublicAccessBlock(ctx, &s3.PutPublicAccessBlockInput{
				Bucket: &bucket,
				PublicAccessBlockConfiguration: &s3types.PublicAccessBlockConfiguration{
					BlockPublicAcls:       aws.Bool(true),
					IgnorePublicAcls:      aws.Bool(true),
					BlockPublicPolicy:     aws.Bool(true),
					RestrictPublicBuckets: aws.Bool(true),
				},
			}); err != nil {
				return "", fmt.Errorf("block public access: %w", err)
			}
			if _, err := r.C.S3.PutBucketEncryption(ctx, &s3.PutBucketEncryptionInput{
				Bucket: &bucket,
				ServerSideEncryptionConfiguration: &s3types.ServerSideEncryptionConfiguration{
					Rules: []s3types.ServerSideEncryptionRule{{
						ApplyServerSideEncryptionByDefault: &s3types.ServerSideEncryptionByDefault{
							SSEAlgorithm: s3types.ServerSideEncryptionAes256,
						},
						BucketKeyEnabled: aws.Bool(true),
					}},
				},
			}); err != nil {
				return "", fmt.Errorf("encryption: %w", err)
			}
			if _, err := r.C.S3.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
				Bucket:                  &bucket,
				VersioningConfiguration: &s3types.VersioningConfiguration{Status: s3types.BucketVersioningStatusEnabled},
			}); err != nil {
				return "", fmt.Errorf("versioning: %w", err)
			}
			var set []s3types.Tag
			t := r.tags(ComponentBucket)
			for _, k := range sortedKeys(t) {
				set = append(set, s3types.Tag{Key: aws.String(k), Value: aws.String(t[k])})
			}
			if _, err := r.C.S3.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
				Bucket: &bucket, Tagging: &s3types.Tagging{TagSet: set},
			}); err != nil {
				return "", fmt.Errorf("tags: %w", err)
			}
			return bucket, nil
		})
	return err
}

// --- 4. log group ---

func (r *Runner) ensureLogGroup(ctx context.Context) error {
	name := r.Cfg.LogGroup
	_, err := r.ensure("log group", name, fmt.Sprintf("CloudWatch log group, %d days retention", LogRetentionDays),
		func() (lookup, error) { return r.findLogGroup(ctx, name) },
		func() (string, error) {
			if _, err := r.C.Logs.CreateLogGroup(ctx, &cloudwatchlogs.CreateLogGroupInput{
				LogGroupName: &name, Tags: r.tags(ComponentLogGroup),
			}); err != nil {
				return "", err
			}
			if _, err := r.C.Logs.PutRetentionPolicy(ctx, &cloudwatchlogs.PutRetentionPolicyInput{
				LogGroupName: &name, RetentionInDays: aws.Int32(LogRetentionDays),
			}); err != nil {
				return "", fmt.Errorf("retention: %w", err)
			}
			return name, nil
		})
	return err
}

// --- 5–7. roles ---

type roleSpec struct {
	kind, name, component, about string
	trust                        string
	inline                       map[string]string // policy name -> document
	managed                      []string          // policy ARNs
}

// ensureRole finds or creates a role and returns its ARN. When attaching a
// policy fails, the new role is deleted again, so a re-run does not find a
// role without permissions.
func (r *Runner) ensureRole(ctx context.Context, rs roleSpec) (string, error) {
	return r.ensure(rs.kind, rs.name, "IAM role: "+rs.about,
		func() (lookup, error) { return r.findRole(ctx, rs.name) },
		func() (string, error) {
			var tags []iamtypes.Tag
			t := r.tags(rs.component)
			for _, k := range sortedKeys(t) {
				tags = append(tags, iamtypes.Tag{Key: aws.String(k), Value: aws.String(t[k])})
			}
			out, err := r.C.IAM.CreateRole(ctx, &iam.CreateRoleInput{
				RoleName:                 &rs.name,
				AssumeRolePolicyDocument: &rs.trust,
				Description:              aws.String("Sluice: " + rs.about),
				Tags:                     tags,
			})
			if err != nil {
				return "", err
			}
			var attached []string
			var put []string
			fail := func(err error) (string, error) {
				r.rollbackRole(ctx, rs.name, put, attached)
				return "", err
			}
			for _, pn := range sortedKeys(rs.inline) {
				doc := rs.inline[pn]
				if _, err := r.C.IAM.PutRolePolicy(ctx, &iam.PutRolePolicyInput{
					RoleName: &rs.name, PolicyName: aws.String(pn), PolicyDocument: &doc,
				}); err != nil {
					return fail(fmt.Errorf("policy %s: %w", pn, err))
				}
				put = append(put, pn)
			}
			for _, arn := range rs.managed {
				if _, err := r.C.IAM.AttachRolePolicy(ctx, &iam.AttachRolePolicyInput{
					RoleName: &rs.name, PolicyArn: aws.String(arn),
				}); err != nil {
					return fail(fmt.Errorf("attach %s: %w", arn, err))
				}
				attached = append(attached, arn)
			}
			return aws.ToString(out.Role.Arn), nil
		})
}

func (r *Runner) rollbackRole(ctx context.Context, name string, inline, attached []string) {
	for _, pn := range inline {
		r.C.IAM.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{RoleName: &name, PolicyName: aws.String(pn)})
	}
	for _, arn := range attached {
		r.C.IAM.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{RoleName: &name, PolicyArn: aws.String(arn)})
	}
	if _, err := r.C.IAM.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: &name}); err != nil {
		fmt.Fprintf(r.Out, "warning  could not delete the incomplete role %s: %v; delete it before re-running\n", name, err)
	}
}

func (r *Runner) trustLambda(sourceAccount bool) string {
	stmt := map[string]any{
		"Effect":    "Allow",
		"Principal": map[string]string{"Service": "lambda.amazonaws.com"},
		"Action":    "sts:AssumeRole",
	}
	if sourceAccount {
		stmt["Condition"] = map[string]any{"StringEquals": map[string]string{"aws:SourceAccount": r.account}}
	}
	return policyDoc(stmt)
}

// buildPolicy: read the artifact; write build logs.
func (r *Runner) buildPolicy(bucket string) string {
	return policyDoc(
		map[string]any{
			"Sid": "ReadCodeArtifact", "Effect": "Allow", "Action": "s3:GetObject",
			"Resource": fmt.Sprintf("arn:%s:s3:::%s/*", r.partition, bucket),
		},
		map[string]any{
			"Sid": "WriteBuildLogs", "Effect": "Allow",
			"Action":   []string{"logs:CreateLogGroup", "logs:CreateLogStream", "logs:PutLogEvents"},
			"Resource": fmt.Sprintf("arn:%s:logs:%s:%s:*", r.partition, r.Region, r.account),
		},
	)
}

// execPolicy: the MicroVM may only write its own logs.
func (r *Runner) execPolicy() string {
	base := fmt.Sprintf("arn:%s:logs:%s:%s:log-group:", r.partition, r.Region, r.account)
	resources := []string{base + "/aws/lambda-microvms/*"}
	if !strings.HasPrefix(r.Cfg.LogGroup, "/aws/lambda-microvms/") {
		resources = append(resources, base+r.Cfg.LogGroup, base+r.Cfg.LogGroup+":*")
	}
	return policyDoc(map[string]any{
		"Sid": "RuntimeLogs", "Effect": "Allow",
		"Action":   []string{"logs:CreateLogGroup", "logs:CreateLogStream", "logs:PutLogEvents"},
		"Resource": resources,
	})
}

func policyDoc(statements ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": statements})
	return string(b)
}

// --- 8. security group ---

func (r *Runner) ensureSecurityGroup(ctx context.Context) (string, error) {
	name := r.Cfg.SecurityGroup
	return r.ensure("security group", name, "security group in "+r.Cfg.VpcID+", no inbound rules, all outbound",
		func() (lookup, error) { return r.findSecurityGroup(ctx) },
		func() (string, error) {
			t := r.tags(ComponentSecurityGroup)
			t[TagName] = name
			var tags []ec2types.Tag
			for _, k := range sortedKeys(t) {
				tags = append(tags, ec2types.Tag{Key: aws.String(k), Value: aws.String(t[k])})
			}
			// A new group allows all outbound traffic and no inbound traffic.
			out, err := r.C.EC2.CreateSecurityGroup(ctx, &ec2.CreateSecurityGroupInput{
				GroupName:   &name,
				Description: aws.String("Sluice MicroVM network connector"),
				VpcId:       &r.Cfg.VpcID,
				TagSpecifications: []ec2types.TagSpecification{{
					ResourceType: ec2types.ResourceTypeSecurityGroup,
					Tags:         tags,
				}},
			})
			if err != nil {
				return "", err
			}
			return aws.ToString(out.GroupId), nil
		})
}

// --- 9. network connector ---

func (r *Runner) ensureConnector(ctx context.Context, sgID, operatorRole string) (string, error) {
	name := r.Cfg.Connector
	return r.ensure("network connector", name, "connector for MicroVM egress into "+r.Cfg.VpcID+" ("+strings.Join(r.Cfg.Subnets, ", ")+")",
		func() (lookup, error) {
			arn, err := r.findConnector(ctx, name)
			if err != nil || arn == "" {
				return lookup{}, err
			}
			out, err := r.waitConnector(ctx, arn)
			if err != nil {
				return lookup{}, err
			}
			r.compareConnector(out.Configuration, sgID)
			// lambda-core has no API to read a connector's tags.
			return lookup{exists: true, id: arn}, nil
		},
		func() (string, error) {
			in := &lambdacore.CreateNetworkConnectorInput{
				Name: &name,
				Configuration: &lctypes.NetworkConnectorConfigurationMemberVpcEgressConfiguration{
					Value: lctypes.NetworkConnectorVpcEgressConfiguration{
						SubnetIds:                      r.Cfg.Subnets,
						SecurityGroupIds:               []string{sgID},
						NetworkProtocol:                lctypes.NetworkProtocolIPv4,
						AssociatedComputeResourceTypes: []lctypes.ComputeResourceType{lctypes.ComputeResourceTypeMicroVm},
					},
				},
				OperatorRole: &operatorRole,
				Tags:         r.tags(ComponentConnector),
				ClientToken:  aws.String(clientToken()),
			}
			var out *lambdacore.CreateNetworkConnectorOutput
			err := r.retryNewRole(ctx, "network connector", func() error {
				var err error
				out, err = r.C.Connectors.CreateNetworkConnector(ctx, in)
				return err
			})
			if err != nil {
				return "", err
			}
			arn := aws.ToString(out.Arn)
			fmt.Fprintln(r.Out, "waiting  network connector: AWS creates its network interfaces, usually about 5 minutes")
			if _, err := r.waitConnector(ctx, arn); err != nil {
				return "", err
			}
			return arn, nil
		})
}

func (r *Runner) findConnector(ctx context.Context, name string) (string, error) {
	in := &lambdacore.ListNetworkConnectorsInput{}
	for {
		out, err := r.C.Connectors.ListNetworkConnectors(ctx, in)
		if err != nil {
			return "", err
		}
		for _, c := range out.NetworkConnectors {
			if aws.ToString(c.Name) == name {
				return aws.ToString(c.Arn), nil
			}
		}
		if out.NextMarker == nil {
			return "", nil
		}
		in.Marker = out.NextMarker
	}
}

// waitConnector waits while the connector is PENDING and fails unless it
// becomes ACTIVE.
func (r *Runner) waitConnector(ctx context.Context, arn string) (*lambdacore.GetNetworkConnectorOutput, error) {
	deadline := time.Now().Add(r.ConnectorWait)
	start := time.Now()
	lastNote := time.Now()
	for {
		out, err := r.C.Connectors.GetNetworkConnector(ctx, &lambdacore.GetNetworkConnectorInput{Identifier: &arn})
		if err != nil {
			return nil, err
		}
		switch out.State {
		case lctypes.NetworkConnectorStateActive:
			return out, nil
		case lctypes.NetworkConnectorStatePending:
		default:
			return nil, fmt.Errorf("connector is %s: %s", out.State, aws.ToString(out.StateReason))
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("connector still %s after %s", out.State, r.ConnectorWait)
		}
		if time.Since(lastNote) >= time.Minute {
			fmt.Fprintf(r.Out, "waiting  network connector %s (%s)\n", out.State, time.Since(start).Round(time.Second))
			lastNote = time.Now()
		}
		if err := sleep(ctx, r.Poll); err != nil {
			return nil, err
		}
	}
}

// compareConnector warns when a found connector uses other subnets or
// another security group than the config; it is used as it is.
func (r *Runner) compareConnector(cfg lctypes.NetworkConnectorConfiguration, sgID string) {
	v, ok := cfg.(*lctypes.NetworkConnectorConfigurationMemberVpcEgressConfiguration)
	if !ok {
		return
	}
	if !sameSet(v.Value.SubnetIds, r.Cfg.Subnets) {
		fmt.Fprintf(r.Out, "warning  network connector uses subnets %s, config lists %s; used as is\n",
			strings.Join(v.Value.SubnetIds, ", "), strings.Join(r.Cfg.Subnets, ", "))
	}
	if !isPlaceholder(sgID) && !sameSet(v.Value.SecurityGroupIds, []string{sgID}) {
		fmt.Fprintf(r.Out, "warning  network connector uses security groups %s, not %s; used as is\n",
			strings.Join(v.Value.SecurityGroupIds, ", "), sgID)
	}
}

// --- 10. image ---

func (r *Runner) ensureImage(ctx context.Context, bucket, buildRole string) (string, string, error) {
	name := r.Cfg.Image
	var version string
	var found *lambdamicrovms.GetMicrovmImageOutput

	arn, err := r.ensure("image", name, "MicroVM image built from the agent artifact (takes minutes)",
		func() (lookup, error) {
			arn, err := r.findImage(ctx, name)
			if err != nil || arn == "" {
				return lookup{}, err
			}
			out, err := r.C.Images.GetMicrovmImage(ctx, &lambdamicrovms.GetMicrovmImageInput{ImageIdentifier: &arn})
			if err != nil {
				return lookup{}, err
			}
			found = out
			return lookup{exists: true, id: arn, tags: out.Tags, tagsKnown: true}, nil
		},
		func() (string, error) {
			uri, desc, err := r.uploadArtifact(ctx, bucket, name)
			if err != nil {
				return "", err
			}
			in := &lambdamicrovms.CreateMicrovmImageInput{
				Name:              &name,
				Description:       &desc,
				CodeArtifact:      &mvtypes.CodeArtifactMemberUri{Value: uri},
				BaseImageArn:      aws.String(r.baseImageArn()),
				BuildRoleArn:      &buildRole,
				Hooks:             agentHooks(),
				CpuConfigurations: []mvtypes.CpuConfiguration{{Architecture: mvtypes.ArchitectureArm64}},
				Logging:           &mvtypes.LoggingMemberCloudWatch{Value: mvtypes.CloudWatchLogging{LogGroup: &r.Cfg.LogGroup}},
				Tags:              r.tags(ComponentImage),
				ClientToken:       aws.String(clientToken()),
			}
			var out *lambdamicrovms.CreateMicrovmImageOutput
			if err := r.retryNewRole(ctx, "image", func() error {
				var err error
				out, err = r.C.Images.CreateMicrovmImage(ctx, in)
				return err
			}); err != nil {
				return "", err
			}
			arn := aws.ToString(out.ImageArn)
			fmt.Fprintf(r.Out, "building image %s (artifact %s)\n", name, uri)
			version, err = r.waitImage(ctx, arn, imageVersions{}, true)
			if err != nil {
				return "", err
			}
			return arn, nil
		})
	if err != nil || r.DryRun && found == nil {
		return arn, version, err
	}
	if version != "" { // created now
		r.line("ready", "image", fmt.Sprintf("%s version %s", name, version))
		return arn, version, nil
	}

	// Found: use its latest active version, or publish a new one on request.
	before := imageVersions{
		active: aws.ToString(found.LatestActiveImageVersion),
		failed: aws.ToString(found.LatestFailedImageVersion),
	}
	if building(found.State) {
		fmt.Fprintf(r.Out, "waiting  image %s is %s\n", name, found.State)
		v, err := r.waitImage(ctx, arn, before, false)
		if err != nil {
			return "", "", err
		}
		before.active = v
	}
	if r.RebuildImage {
		if r.DryRun {
			r.line("plan", "image", name+": would publish a new version (-rebuild-image)")
			return arn, before.active, nil
		}
		ok, err := r.Prompt.Confirm(fmt.Sprintf("%-8s %-24s %s: publish a new version from the agent artifact?", "update", "image", name))
		if err != nil {
			return "", "", err
		}
		if !ok {
			r.line("skipped", "image", name+": keeps version "+before.active)
		} else {
			v, err := r.rebuildImage(ctx, arn, bucket, buildRole, before)
			if err != nil {
				return "", "", err
			}
			r.line("ready", "image", fmt.Sprintf("%s version %s", name, v))
			return arn, v, nil
		}
	}
	if before.active == "" {
		return "", "", fmt.Errorf("image %s has no active version (state %s); run with -rebuild-image", name, found.State)
	}
	r.line("using", "image", fmt.Sprintf("%s version %s", name, before.active))
	return arn, before.active, nil
}

func (r *Runner) rebuildImage(ctx context.Context, arn, bucket, buildRole string, before imageVersions) (string, error) {
	uri, desc, err := r.uploadArtifact(ctx, bucket, r.Cfg.Image)
	if err != nil {
		return "", err
	}
	in := &lambdamicrovms.UpdateMicrovmImageInput{
		ImageIdentifier:   &arn,
		Description:       &desc,
		CodeArtifact:      &mvtypes.CodeArtifactMemberUri{Value: uri},
		BaseImageArn:      aws.String(r.baseImageArn()),
		BuildRoleArn:      &buildRole,
		Hooks:             agentHooks(),
		CpuConfigurations: []mvtypes.CpuConfiguration{{Architecture: mvtypes.ArchitectureArm64}},
		Logging:           &mvtypes.LoggingMemberCloudWatch{Value: mvtypes.CloudWatchLogging{LogGroup: &r.Cfg.LogGroup}},
		ClientToken:       aws.String(clientToken()),
	}
	if _, err := r.C.Images.UpdateMicrovmImage(ctx, in); err != nil {
		return "", fmt.Errorf("update image: %w", err)
	}
	fmt.Fprintf(r.Out, "building image %s new version (artifact %s)\n", r.Cfg.Image, uri)
	return r.waitImage(ctx, arn, before, true)
}

func (r *Runner) findImage(ctx context.Context, name string) (string, error) {
	in := &lambdamicrovms.ListMicrovmImagesInput{NameFilter: &name}
	for {
		out, err := r.C.Images.ListMicrovmImages(ctx, in)
		if err != nil {
			return "", err
		}
		for _, img := range out.Items {
			if aws.ToString(img.Name) == name && img.State != mvtypes.MicrovmImageStateDeleted {
				return aws.ToString(img.ImageArn), nil
			}
		}
		if out.NextToken == nil {
			return "", nil
		}
		in.NextToken = out.NextToken
	}
}

// uploadArtifact puts the agent artifact under a timestamped key, so each
// image version can be traced to the exact sources.
func (r *Runner) uploadArtifact(ctx context.Context, bucket, image string) (uri, desc string, err error) {
	data, src, err := r.Artifact()
	if err != nil {
		return "", "", err
	}
	stamp := r.Now().UTC().Format("20060102-150405")
	key := fmt.Sprintf("%s/%s/%s", image, stamp, artifactFileName)
	if _, err := r.C.S3.PutObject(ctx, &s3.PutObjectInput{
		Bucket:              &bucket,
		Key:                 &key,
		Body:                bytes.NewReader(data),
		ExpectedBucketOwner: &r.account,
	}); err != nil {
		return "", "", fmt.Errorf("upload artifact: %w", err)
	}
	return fmt.Sprintf("s3://%s/%s", bucket, key),
		fmt.Sprintf("sluice-agent %s, %s, %s", r.Version, src, stamp), nil
}

type imageVersions struct{ active, failed string }

func building(s mvtypes.MicrovmImageState) bool {
	return s == mvtypes.MicrovmImageStateCreating || s == mvtypes.MicrovmImageStateUpdating
}

// waitImage polls until the build ends. With requireNew, it waits for an
// active version other than before.active (a build that has just started may
// not show as building at once); a new failed version is an error.
func (r *Runner) waitImage(ctx context.Context, arn string, before imageVersions, requireNew bool) (string, error) {
	deadline := time.Now().Add(r.ImageWait)
	start := time.Now()
	lastNote := time.Now()
	for {
		out, err := r.C.Images.GetMicrovmImage(ctx, &lambdamicrovms.GetMicrovmImageInput{ImageIdentifier: &arn})
		if err != nil {
			return "", err
		}
		active := aws.ToString(out.LatestActiveImageVersion)
		failed := aws.ToString(out.LatestFailedImageVersion)
		if !building(out.State) {
			if failed != "" && failed != before.failed {
				return "", fmt.Errorf("image build failed (version %s, state %s); see: aws logs tail %s --since 1h",
					failed, out.State, r.Cfg.LogGroup)
			}
			if active != "" && (!requireNew || active != before.active) {
				return active, nil
			}
			if !requireNew {
				return "", fmt.Errorf("image has no active version (state %s)", out.State)
			}
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("image build not finished after %s (state %s)", r.ImageWait, out.State)
		}
		if time.Since(lastNote) >= time.Minute {
			fmt.Fprintf(r.Out, "waiting  image build %s (%s)\n", out.State, time.Since(start).Round(time.Second))
			lastNote = time.Now()
		}
		if err := sleep(ctx, r.Poll); err != nil {
			return "", err
		}
	}
}

func (r *Runner) baseImageArn() string {
	return fmt.Sprintf("arn:%s:lambda:%s:aws:microvm-image:%s", r.partition, r.Region, baseImage)
}

// agentHooks are the hook settings of the image: the agent answers the
// image ready/validate checks and receives the session policy on run.
func agentHooks() *mvtypes.Hooks {
	return &mvtypes.Hooks{
		Port: aws.Int32(agentPort),
		MicrovmImageHooks: &mvtypes.MicrovmImageHooks{
			Ready:                    mvtypes.HookStateEnabled,
			ReadyTimeoutInSeconds:    aws.Int32(60),
			Validate:                 mvtypes.HookStateEnabled,
			ValidateTimeoutInSeconds: aws.Int32(60),
		},
		MicrovmHooks: &mvtypes.MicrovmHooks{
			Run:                 mvtypes.HookStateEnabled,
			RunTimeoutInSeconds: aws.Int32(30),
		},
	}
}

// --- helpers ---

// retryNewRole retries f while the error looks like a new IAM role that is
// not usable yet (IAM changes take seconds to reach other services).
func (r *Runner) retryNewRole(ctx context.Context, what string, f func() error) error {
	deadline := time.Now().Add(r.IAMWait)
	noted := false
	for {
		err := f()
		if err == nil || !roleNotReady(err) || time.Now().After(deadline) {
			return err
		}
		if !noted {
			fmt.Fprintf(r.Out, "waiting  %s: the new IAM role is not usable yet, retrying up to %s\n", what, r.IAMWait)
			noted = true
		}
		if err := sleep(ctx, r.Poll); err != nil {
			return err
		}
	}
}

func roleNotReady(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "assume") ||
		(strings.Contains(s, "role") && (strings.Contains(s, "not authorized") || strings.Contains(s, "does not exist") || strings.Contains(s, "invalid")))
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func httpStatus(err error) int {
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}

func apiCode(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

func clientToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, x := range a {
		seen[x]++
	}
	for _, x := range b {
		if seen[x] == 0 {
			return false
		}
		seen[x]--
	}
	return true
}
