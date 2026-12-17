package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/lambdacore"
	"github.com/aws/aws-sdk-go-v2/service/lambdamicrovms"
	mvtypes "github.com/aws/aws-sdk-go-v2/service/lambdamicrovms/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// --- destroy calls of the fakes (their fields are in steps_test.go) ---

func (f *fakeEC2) DeleteSecurityGroup(_ context.Context, in *ec2.DeleteSecurityGroupInput, _ ...func(*ec2.Options)) (*ec2.DeleteSecurityGroupOutput, error) {
	if len(f.sgDeleteErrs) > 0 {
		err := f.sgDeleteErrs[0]
		f.sgDeleteErrs = f.sgDeleteErrs[1:]
		return nil, err
	}
	f.sgDeleted = append(f.sgDeleted, aws.ToString(in.GroupId))
	return &ec2.DeleteSecurityGroupOutput{}, nil
}

func (f *fakeS3) ListObjectVersions(context.Context, *s3.ListObjectVersionsInput, ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error) {
	return &s3.ListObjectVersionsOutput{Versions: f.versions, DeleteMarkers: f.markers, IsTruncated: aws.Bool(false)}, nil
}

func (f *fakeS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	f.deletedObjs += len(in.Delete.Objects)
	return &s3.DeleteObjectsOutput{}, nil
}

func (f *fakeS3) DeleteBucket(context.Context, *s3.DeleteBucketInput, ...func(*s3.Options)) (*s3.DeleteBucketOutput, error) {
	if f.deletedObjs != len(f.versions)+len(f.markers) {
		return nil, errors.New("BucketNotEmpty")
	}
	f.bucketDeleted = true
	return &s3.DeleteBucketOutput{}, nil
}

func (f *fakeIAM) ListRolePolicies(context.Context, *iam.ListRolePoliciesInput, ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error) {
	return &iam.ListRolePoliciesOutput{PolicyNames: []string{"inline"}}, nil
}

func (f *fakeIAM) ListAttachedRolePolicies(context.Context, *iam.ListAttachedRolePoliciesInput, ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error) {
	return &iam.ListAttachedRolePoliciesOutput{AttachedPolicies: []iamtypes.AttachedPolicy{{PolicyArn: aws.String("arn:aws:iam::aws:policy/X")}}}, nil
}

func (f *fakeLogs) DeleteLogGroup(context.Context, *cloudwatchlogs.DeleteLogGroupInput, ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.DeleteLogGroupOutput, error) {
	f.deleted = true
	return &cloudwatchlogs.DeleteLogGroupOutput{}, nil
}

func (f *fakeConn) DeleteNetworkConnector(context.Context, *lambdacore.DeleteNetworkConnectorInput, ...func(*lambdacore.Options)) (*lambdacore.DeleteNetworkConnectorOutput, error) {
	f.deleted = true
	return &lambdacore.DeleteNetworkConnectorOutput{}, nil
}

func (f *fakeImages) DeleteMicrovmImage(context.Context, *lambdamicrovms.DeleteMicrovmImageInput, ...func(*lambdamicrovms.Options)) (*lambdamicrovms.DeleteMicrovmImageOutput, error) {
	if f.deleteErr != nil {
		err := f.deleteErr
		f.deleteErr = nil
		return nil, err
	}
	f.deleted = true
	return &lambdamicrovms.DeleteMicrovmImageOutput{}, nil
}

func (f *fakeImages) DeleteMicrovmImageVersion(_ context.Context, in *lambdamicrovms.DeleteMicrovmImageVersionInput, _ ...func(*lambdamicrovms.Options)) (*lambdamicrovms.DeleteMicrovmImageVersionOutput, error) {
	f.versionsDeleted = append(f.versionsDeleted, aws.ToString(in.ImageVersion))
	return &lambdamicrovms.DeleteMicrovmImageVersionOutput{}, nil
}

func (f *fakeImages) ListMicrovmImageVersions(context.Context, *lambdamicrovms.ListMicrovmImageVersionsInput, ...func(*lambdamicrovms.Options)) (*lambdamicrovms.ListMicrovmImageVersionsOutput, error) {
	return &lambdamicrovms.ListMicrovmImageVersionsOutput{Items: []mvtypes.MicrovmImageVersionSummary{
		{ImageVersion: aws.String("1.0")}, {ImageVersion: aws.String("2.0")},
	}}, nil
}

func (f *fakeImages) ListMicrovms(context.Context, *lambdamicrovms.ListMicrovmsInput, ...func(*lambdamicrovms.Options)) (*lambdamicrovms.ListMicrovmsOutput, error) {
	return &lambdamicrovms.ListMicrovmsOutput{Items: f.microvms}, nil
}

// destroyWorld has every resource, tagged by sluice, a bucket with objects
// and one terminated MicroVM (which must not block destroy).
func destroyWorld(answers string) *world {
	w := newWorld(answers)
	w.existingEverything()
	w.s3.versions = []s3types.ObjectVersion{{Key: aws.String("a"), VersionId: aws.String("1")}, {Key: aws.String("a"), VersionId: aws.String("2")}}
	w.s3.markers = []s3types.DeleteMarkerEntry{{Key: aws.String("b"), VersionId: aws.String("3")}}
	w.conn.deletingPolls = 2
	w.imgs.microvms = []mvtypes.MicrovmItem{{MicrovmId: aws.String("old"), State: mvtypes.MicrovmStateTerminated}}
	return w
}

// statusKinds returns the resource kind of every output line with status.
func statusKinds(out, status string) []string {
	var kinds []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, status+" ") && len(l) >= 33 {
			kinds = append(kinds, strings.TrimSpace(l[9:33]))
		}
	}
	return kinds
}

func TestDestroyDeletesInReverseOrder(t *testing.T) {
	w := destroyWorld("a\n")
	res, err := w.r.Destroy(context.Background())
	if err != nil {
		t.Fatalf("Destroy: %v\n%s", err, w.out)
	}
	want := "image|network connector|security group|connector operator role|execution role|build role|log group|artifacts bucket"
	if got := strings.Join(statusKinds(w.out.String(), "deleted"), "|"); got != want {
		t.Errorf("deleted order = %s\n%s", got, w.out)
	}
	if res.Deleted != 8 || res.Kept != 0 || res.ImageArn != w.imgs.existing || res.ConnectorArn != w.conn.existing ||
		res.ExecutionRoleArn != "arn:aws:iam::"+testAccount+":role/"+DefaultExecutionRole {
		t.Errorf("result = %+v", res)
	}
	if !w.imgs.deleted || !w.conn.deleted || len(w.ec2.sgDeleted) != 1 || w.ec2.sgDeleted[0] != "sg-1" ||
		len(w.iam.deleted) != 3 || !w.logs.deleted || !w.s3.bucketDeleted || w.s3.deletedObjs != 3 {
		t.Errorf("not everything deleted: roles %v, bucket %v, objects %d", w.iam.deleted, w.s3.bucketDeleted, w.s3.deletedObjs)
	}
}

func TestDestroyKeepsResourcesNotCreatedBySluice(t *testing.T) {
	w := destroyWorld("a\n")
	w.s3.tags = nil
	w.iam.roles[DefaultBuildRole] = iamtypes.Role{Arn: aws.String("arn:aws:iam::" + testAccount + ":role/" + DefaultBuildRole)}
	res, err := w.r.Destroy(context.Background())
	if err != nil {
		t.Fatalf("Destroy: %v\n%s", err, w.out)
	}
	if got := strings.Join(statusKinds(w.out.String(), "kept"), "|"); got != "build role|artifacts bucket" {
		t.Errorf("kept = %s\n%s", got, w.out)
	}
	if res.Kept != 2 || res.Deleted != 6 || w.s3.bucketDeleted || contains(w.iam.deleted, DefaultBuildRole) {
		t.Errorf("result %+v, bucket deleted %v, roles deleted %v", res, w.s3.bucketDeleted, w.iam.deleted)
	}
}

func TestDestroyKeepsConnectorWithoutTheSluiceGroup(t *testing.T) {
	w := destroyWorld("a\n")
	w.conn.sgIDs = []string{"sg-someone-else"}
	_, err := w.r.Destroy(context.Background())
	if w.conn.deleted || !strings.Contains(w.out.String(), "does not use the sluice security group") {
		t.Errorf("connector deleted %v, err %v:\n%s", w.conn.deleted, err, w.out)
	}
}

func TestDestroyRefusesWhileMicrovmsRun(t *testing.T) {
	w := destroyWorld("a\n")
	w.imgs.microvms = append(w.imgs.microvms, mvtypes.MicrovmItem{MicrovmId: aws.String("microvm-1"), State: mvtypes.MicrovmStateSuspended})
	_, err := w.r.Destroy(context.Background())
	if err == nil || !strings.Contains(err.Error(), "microvm-1") {
		t.Fatalf("err = %v", err)
	}
	if w.imgs.deleted || w.conn.deleted || len(w.iam.deleted) != 0 {
		t.Error("deleted something while a MicroVM is alive")
	}
}

func TestDestroyDryRunDeletesNothing(t *testing.T) {
	w := destroyWorld("")
	w.r.DryRun = true
	w.imgs.microvms = append(w.imgs.microvms, mvtypes.MicrovmItem{MicrovmId: aws.String("microvm-1"), State: mvtypes.MicrovmStateRunning})
	if _, err := w.r.Destroy(context.Background()); err != nil {
		t.Fatalf("Destroy: %v\n%s", err, w.out)
	}
	if n := strings.Count(w.out.String(), "would delete"); n != 8 {
		t.Errorf("%d 'would delete' lines, want 8:\n%s", n, w.out)
	}
	if !strings.Contains(w.out.String(), "warning  1 MicroVM(s) still use image") {
		t.Errorf("no MicroVM warning:\n%s", w.out)
	}
	if w.imgs.deleted || w.conn.deleted || len(w.ec2.sgDeleted) != 0 || len(w.iam.deleted) != 0 || w.logs.deleted || w.s3.bucketDeleted {
		t.Error("dry run deleted something")
	}
}

func TestDestroyAnswerNoStops(t *testing.T) {
	w := destroyWorld("n\n")
	_, err := w.r.Destroy(context.Background())
	if !errors.Is(err, ErrDeclined) || w.imgs.deleted || w.conn.deleted {
		t.Fatalf("err %v, image deleted %v", err, w.imgs.deleted)
	}
}

func TestDestroyRetriesSecurityGroupInUse(t *testing.T) {
	w := destroyWorld("a\n")
	inUse := &smithy.GenericAPIError{Code: "DependencyViolation", Message: "in use"}
	w.ec2.sgDeleteErrs = []error{inUse, inUse}
	if _, err := w.r.Destroy(context.Background()); err != nil {
		t.Fatalf("Destroy: %v\n%s", err, w.out)
	}
	if len(w.ec2.sgDeleted) != 1 {
		t.Error("security group not deleted after retries")
	}
}

func TestDestroyDeletesImageVersionsWhenAsked(t *testing.T) {
	w := destroyWorld("a\n")
	w.imgs.deleteErr = errors.New("ConflictException: delete all image versions first")
	if _, err := w.r.Destroy(context.Background()); err != nil {
		t.Fatalf("Destroy: %v\n%s", err, w.out)
	}
	if !w.imgs.deleted || strings.Join(w.imgs.versionsDeleted, ",") != "1.0,2.0" {
		t.Errorf("image deleted %v, versions %v", w.imgs.deleted, w.imgs.versionsDeleted)
	}
}

func TestDestroyWithNothingThere(t *testing.T) {
	w := newWorld("")
	res, err := w.r.Destroy(context.Background())
	if err != nil {
		t.Fatalf("Destroy: %v\n%s", err, w.out)
	}
	if n := len(statusKinds(w.out.String(), "absent")); n != 8 || res.Deleted != 0 {
		t.Errorf("%d absent, result %+v:\n%s", n, res, w.out)
	}
}

func TestForgetSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.yaml")
	if err := os.WriteFile(path, []byte(`session:
  region: us-east-1   # keep
  image: arn:img
  image_version: "3.0"
  execution_role: arn:other-role
  network_connectors:
    - arn:nc-1
    - arn:nc-2
  max_duration: 30m
`), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := ForgetSession(path, DestroyResult{ImageArn: "arn:img", ExecutionRoleArn: "arn:role", ConnectorArn: "arn:nc-1"})
	if err != nil || !changed {
		t.Fatalf("changed %v, err %v", changed, err)
	}
	got, _ := os.ReadFile(path)
	text := string(got)
	for _, gone := range []string{"arn:img", "image_version", "arn:nc-1"} {
		if strings.Contains(text, gone) {
			t.Errorf("%q still there:\n%s", gone, text)
		}
	}
	for _, kept := range []string{"region: us-east-1", "# keep", "arn:other-role", "arn:nc-2", "max_duration: 30m"} {
		if !strings.Contains(text, kept) {
			t.Errorf("%q missing:\n%s", kept, text)
		}
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Error("no backup")
	}

	// Nothing matches: the file is not touched and no backup is written.
	os.Remove(path + ".bak")
	changed, err = ForgetSession(path, DestroyResult{ImageArn: "arn:unknown"})
	if err != nil || changed {
		t.Fatalf("changed %v, err %v", changed, err)
	}
	if _, err := os.Stat(path + ".bak"); err == nil {
		t.Error("backup written without a change")
	}
}
