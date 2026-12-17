package setup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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
)

// DestroyResult names the resources destroy deleted, so the caller can drop
// the "session:" keys that pointed at them. Empty fields were not deleted.
type DestroyResult struct {
	ImageArn         string
	ExecutionRoleArn string
	ConnectorArn     string
	Deleted          int
	Kept             int // found but not tagged managed-by=sluice
}

// Destroy deletes the resources of the init config in reverse order. Only
// resources tagged managed-by=sluice are deleted; others are reported as kept.
// It refuses while any MicroVM still runs from the image, because the
// resources are shared by every user of the account and region.
func (r *Runner) Destroy(ctx context.Context) (DestroyResult, error) {
	r.defaults()
	var res DestroyResult
	if err := r.identity(ctx); err != nil {
		return res, err
	}
	bucket := r.Cfg.Bucket
	if bucket == "" {
		bucket = DefaultBucket(r.account, r.Region)
	}

	imageArn, err := r.findImage(ctx, r.Cfg.Image)
	if err != nil {
		return res, fmt.Errorf("image %s: %w", r.Cfg.Image, err)
	}
	if imageArn != "" {
		if err := r.refuseActiveMicrovms(ctx, imageArn); err != nil {
			if !r.DryRun {
				return res, err
			}
			fmt.Fprintf(r.Out, "warning  %v\n", err)
		}
	}

	// 1. image
	deleted, err := r.remove(&res, "image", r.Cfg.Image,
		func() (lookup, error) {
			if imageArn == "" {
				return lookup{}, nil
			}
			out, err := r.C.Images.GetMicrovmImage(ctx, &lambdamicrovms.GetMicrovmImageInput{ImageIdentifier: &imageArn})
			if err != nil {
				return lookup{}, err
			}
			return lookup{exists: true, id: imageArn, tags: out.Tags, tagsKnown: true}, nil
		},
		func() error { return r.deleteImage(ctx, imageArn) })
	if err != nil {
		return res, err
	}
	if deleted {
		res.ImageArn = imageArn
	}

	// The security group is looked up first: it decides whether the
	// connector, whose tags cannot be read, belongs to sluice.
	sg, err := r.findSecurityGroup(ctx)
	if err != nil {
		return res, fmt.Errorf("security group %s: %w", r.Cfg.SecurityGroup, err)
	}

	// 2. network connector
	var connArn string
	deleted, err = r.remove(&res, "network connector", r.Cfg.Connector,
		func() (lookup, error) {
			arn, err := r.findConnector(ctx, r.Cfg.Connector)
			if err != nil || arn == "" {
				return lookup{}, err
			}
			connArn = arn
			out, err := r.C.Connectors.GetNetworkConnector(ctx, &lambdacore.GetNetworkConnectorInput{Identifier: &arn})
			if err != nil {
				return lookup{}, err
			}
			l := lookup{exists: true, id: arn, tagsKnown: true, tags: map[string]string{},
				unmanagedNote: "cannot read its tags and it does not use the sluice security group"}
			if v, ok := out.Configuration.(*lctypes.NetworkConnectorConfigurationMemberVpcEgressConfiguration); ok &&
				sg.exists && managed(sg.tags) && contains(v.Value.SecurityGroupIds, sg.id) {
				l.tags[TagManagedBy] = ManagedByValue
			}
			return l, nil
		},
		func() error { return r.deleteConnector(ctx, connArn) })
	if err != nil {
		return res, err
	}
	if deleted {
		res.ConnectorArn = connArn
	}

	// 3. security group
	if _, err := r.remove(&res, "security group", r.Cfg.SecurityGroup,
		func() (lookup, error) { return sg, nil },
		func() error { return r.deleteSecurityGroup(ctx, sg.id) }); err != nil {
		return res, err
	}

	// 4. roles
	for _, role := range []struct{ kind, name string }{
		{"connector operator role", r.Cfg.OperatorRole},
		{"execution role", r.Cfg.ExecutionRole},
		{"build role", r.Cfg.BuildRole},
	} {
		var arn string
		deleted, err := r.remove(&res, role.kind, role.name,
			func() (lookup, error) {
				l, err := r.findRole(ctx, role.name)
				arn = l.id
				return l, err
			},
			func() error { return r.deleteRole(ctx, role.name) })
		if err != nil {
			return res, err
		}
		if deleted && role.name == r.Cfg.ExecutionRole {
			res.ExecutionRoleArn = arn
		}
	}

	// 5. log group
	if _, err := r.remove(&res, "log group", r.Cfg.LogGroup,
		func() (lookup, error) { return r.findLogGroup(ctx, r.Cfg.LogGroup) },
		func() error {
			_, err := r.C.Logs.DeleteLogGroup(ctx, &cloudwatchlogs.DeleteLogGroupInput{LogGroupName: &r.Cfg.LogGroup})
			return err
		}); err != nil {
		return res, err
	}

	// 6. bucket
	if _, err := r.remove(&res, "artifacts bucket", bucket,
		func() (lookup, error) { return r.findBucket(ctx, bucket) },
		func() error { return r.deleteBucket(ctx, bucket) }); err != nil {
		return res, err
	}
	return res, nil
}

// remove applies the destroy rule to one resource. It returns true when the
// resource was deleted. Answering no stops destroy, as in init: resources
// later in the order may still be in use by the one that was kept.
func (r *Runner) remove(res *DestroyResult, kind, name string, find func() (lookup, error), del func() error) (bool, error) {
	l, err := find()
	if err != nil {
		return false, fmt.Errorf("%s %s: %w", kind, name, err)
	}
	if !l.exists {
		r.line("absent", kind, name)
		return false, nil
	}
	if !l.tagsKnown || !managed(l.tags) {
		note := l.unmanagedNote
		if note == "" {
			note = "not tagged " + TagManagedBy + "=" + ManagedByValue
		}
		r.line("kept", kind, name+"  ("+note+")")
		res.Kept++
		return false, nil
	}
	if r.DryRun {
		r.line("found", kind, name+": would delete")
		return false, nil
	}
	ok, err := r.Prompt.Confirm(fmt.Sprintf("%-8s %-24s %s?", "delete", kind, name))
	if err != nil {
		return false, err
	}
	if !ok {
		r.line("skipped", kind, name)
		return false, fmt.Errorf("%s %s was not deleted; destroy stopped: %w", kind, name, ErrDeclined)
	}
	if err := del(); err != nil {
		return false, fmt.Errorf("delete %s %s: %w", kind, name, err)
	}
	r.line("deleted", kind, name)
	res.Deleted++
	return true, nil
}

// refuseActiveMicrovms fails when any MicroVM (of any user) that is not
// terminated still uses the image.
func (r *Runner) refuseActiveMicrovms(ctx context.Context, imageArn string) error {
	var active []string
	in := &lambdamicrovms.ListMicrovmsInput{ImageIdentifier: &imageArn}
	for {
		out, err := r.C.Images.ListMicrovms(ctx, in)
		if err != nil {
			return fmt.Errorf("list MicroVMs: %w", err)
		}
		for _, m := range out.Items {
			if m.State != mvtypes.MicrovmStateTerminated {
				active = append(active, fmt.Sprintf("%s (%s)", aws.ToString(m.MicrovmId), m.State))
			}
		}
		if out.NextToken == nil {
			break
		}
		in.NextToken = out.NextToken
	}
	if len(active) > 0 {
		return fmt.Errorf("%d MicroVM(s) still use image %s: %s; end them first (sluice down, or wait until they end)",
			len(active), r.Cfg.Image, strings.Join(active, ", "))
	}
	return nil
}

// --- lookups ---

func (r *Runner) findSecurityGroup(ctx context.Context) (lookup, error) {
	out, err := r.C.EC2.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{
		Filters: []ec2types.Filter{
			{Name: aws.String("vpc-id"), Values: []string{r.Cfg.VpcID}},
			{Name: aws.String("group-name"), Values: []string{r.Cfg.SecurityGroup}},
		},
	})
	if err != nil {
		return lookup{}, err
	}
	if len(out.SecurityGroups) == 0 {
		return lookup{}, nil
	}
	g := out.SecurityGroups[0]
	tags := map[string]string{}
	for _, t := range g.Tags {
		tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return lookup{exists: true, id: aws.ToString(g.GroupId), tags: tags, tagsKnown: true}, nil
}

func (r *Runner) findRole(ctx context.Context, name string) (lookup, error) {
	out, err := r.C.IAM.GetRole(ctx, &iam.GetRoleInput{RoleName: &name})
	var nse *iamtypes.NoSuchEntityException
	if errors.As(err, &nse) {
		return lookup{}, nil
	}
	if err != nil {
		return lookup{}, err
	}
	tags := map[string]string{}
	for _, t := range out.Role.Tags {
		tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return lookup{exists: true, id: aws.ToString(out.Role.Arn), tags: tags, tagsKnown: true}, nil
}

func (r *Runner) findLogGroup(ctx context.Context, name string) (lookup, error) {
	in := &cloudwatchlogs.DescribeLogGroupsInput{LogGroupNamePrefix: &name}
	for {
		out, err := r.C.Logs.DescribeLogGroups(ctx, in)
		if err != nil {
			return lookup{}, err
		}
		for _, g := range out.LogGroups {
			if aws.ToString(g.LogGroupName) != name {
				continue
			}
			arn := strings.TrimSuffix(aws.ToString(g.Arn), ":*")
			t, err := r.C.Logs.ListTagsForResource(ctx, &cloudwatchlogs.ListTagsForResourceInput{ResourceArn: &arn})
			if err != nil {
				return lookup{}, fmt.Errorf("read tags: %w", err)
			}
			return lookup{exists: true, id: name, tags: t.Tags, tagsKnown: true}, nil
		}
		if out.NextToken == nil {
			return lookup{}, nil
		}
		in.NextToken = out.NextToken
	}
}

func (r *Runner) findBucket(ctx context.Context, bucket string) (lookup, error) {
	_, err := r.C.S3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucket, ExpectedBucketOwner: &r.account})
	if err != nil {
		switch httpStatus(err) {
		case 404:
			return lookup{}, nil
		case 403:
			return lookup{}, errors.New("exists but is not accessible (another account owns it, or no s3:ListBucket permission)")
		}
		return lookup{}, err
	}
	tags := map[string]string{}
	out, err := r.C.S3.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: &bucket, ExpectedBucketOwner: &r.account})
	if err != nil && apiCode(err) != "NoSuchTagSet" {
		return lookup{}, fmt.Errorf("read tags: %w", err)
	}
	if out != nil {
		for _, t := range out.TagSet {
			tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
		}
	}
	return lookup{exists: true, id: bucket, tags: tags, tagsKnown: true}, nil
}

// --- deletes ---

// deleteImage deletes the image and waits until it is gone. If the service
// wants the versions deleted first, they are deleted and the call repeated.
func (r *Runner) deleteImage(ctx context.Context, arn string) error {
	_, err := r.C.Images.DeleteMicrovmImage(ctx, &lambdamicrovms.DeleteMicrovmImageInput{ImageIdentifier: &arn})
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "version") {
		if verr := r.deleteImageVersions(ctx, arn); verr != nil {
			return fmt.Errorf("%v; deleting its versions: %w", err, verr)
		}
		_, err = r.C.Images.DeleteMicrovmImage(ctx, &lambdamicrovms.DeleteMicrovmImageInput{ImageIdentifier: &arn})
	}
	if err != nil {
		return err
	}
	return r.waitGone(ctx, "image", r.ImageWait, func() (bool, string, error) {
		out, err := r.C.Images.GetMicrovmImage(ctx, &lambdamicrovms.GetMicrovmImageInput{ImageIdentifier: &arn})
		var nf *mvtypes.ResourceNotFoundException
		if errors.As(err, &nf) {
			return true, "", nil
		}
		if err != nil {
			return false, "", err
		}
		switch out.State {
		case mvtypes.MicrovmImageStateDeleted:
			return true, "", nil
		case mvtypes.MicrovmImageStateDeleteFailed:
			return false, "", fmt.Errorf("image is %s", out.State)
		}
		return false, string(out.State), nil
	})
}

func (r *Runner) deleteImageVersions(ctx context.Context, arn string) error {
	in := &lambdamicrovms.ListMicrovmImageVersionsInput{ImageIdentifier: &arn}
	for {
		out, err := r.C.Images.ListMicrovmImageVersions(ctx, in)
		if err != nil {
			return err
		}
		for _, v := range out.Items {
			_, err := r.C.Images.DeleteMicrovmImageVersion(ctx, &lambdamicrovms.DeleteMicrovmImageVersionInput{
				ImageIdentifier: &arn, ImageVersion: v.ImageVersion,
			})
			var nf *mvtypes.ResourceNotFoundException
			if err != nil && !errors.As(err, &nf) {
				return fmt.Errorf("version %s: %w", aws.ToString(v.ImageVersion), err)
			}
		}
		if out.NextToken == nil {
			return nil
		}
		in.NextToken = out.NextToken
	}
}

// deleteConnector starts the deletion and waits until the connector is gone
// (its network interfaces are removed asynchronously).
func (r *Runner) deleteConnector(ctx context.Context, arn string) error {
	if _, err := r.C.Connectors.DeleteNetworkConnector(ctx, &lambdacore.DeleteNetworkConnectorInput{Identifier: &arn}); err != nil {
		return err
	}
	fmt.Fprintln(r.Out, "waiting  network connector: AWS removes its network interfaces, this can take several minutes")
	return r.waitGone(ctx, "network connector", r.ConnectorWait, func() (bool, string, error) {
		out, err := r.C.Connectors.GetNetworkConnector(ctx, &lambdacore.GetNetworkConnectorInput{Identifier: &arn})
		var nf *lctypes.ResourceNotFoundException
		if errors.As(err, &nf) {
			return true, "", nil
		}
		if err != nil {
			return false, "", err
		}
		if out.State == lctypes.NetworkConnectorStateDeleteFailed {
			return false, "", fmt.Errorf("connector is %s: %s", out.State, aws.ToString(out.StateReason))
		}
		return false, string(out.State), nil
	})
}

// deleteSecurityGroup retries while network interfaces of the deleted
// connector still hold the group.
func (r *Runner) deleteSecurityGroup(ctx context.Context, id string) error {
	noted := false
	return r.waitGone(ctx, "security group", r.ConnectorWait, func() (bool, string, error) {
		_, err := r.C.EC2.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{GroupId: &id})
		if err == nil {
			return true, "", nil
		}
		if apiCode(err) == "DependencyViolation" {
			if !noted {
				fmt.Fprintln(r.Out, "waiting  security group: still used by network interfaces, retrying")
				noted = true
			}
			return false, "in use", nil
		}
		return false, "", err
	})
}

// deleteRole removes the role's inline and attached policies, then the role.
func (r *Runner) deleteRole(ctx context.Context, name string) error {
	in := &iam.ListRolePoliciesInput{RoleName: &name}
	for {
		out, err := r.C.IAM.ListRolePolicies(ctx, in)
		if err != nil {
			return err
		}
		for _, pn := range out.PolicyNames {
			if _, err := r.C.IAM.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{RoleName: &name, PolicyName: aws.String(pn)}); err != nil {
				return fmt.Errorf("policy %s: %w", pn, err)
			}
		}
		if !out.IsTruncated {
			break
		}
		in.Marker = out.Marker
	}
	ain := &iam.ListAttachedRolePoliciesInput{RoleName: &name}
	for {
		out, err := r.C.IAM.ListAttachedRolePolicies(ctx, ain)
		if err != nil {
			return err
		}
		for _, p := range out.AttachedPolicies {
			if _, err := r.C.IAM.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{RoleName: &name, PolicyArn: p.PolicyArn}); err != nil {
				return fmt.Errorf("detach %s: %w", aws.ToString(p.PolicyArn), err)
			}
		}
		if !out.IsTruncated {
			break
		}
		ain.Marker = out.Marker
	}
	_, err := r.C.IAM.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: &name})
	return err
}

// deleteBucket deletes every object version and delete marker, then the
// bucket (a versioned bucket must be empty of all versions).
func (r *Runner) deleteBucket(ctx context.Context, bucket string) error {
	in := &s3.ListObjectVersionsInput{Bucket: &bucket, ExpectedBucketOwner: &r.account}
	for {
		out, err := r.C.S3.ListObjectVersions(ctx, in)
		if err != nil {
			return fmt.Errorf("list objects: %w", err)
		}
		var ids []s3types.ObjectIdentifier
		for _, v := range out.Versions {
			ids = append(ids, s3types.ObjectIdentifier{Key: v.Key, VersionId: v.VersionId})
		}
		for _, m := range out.DeleteMarkers {
			ids = append(ids, s3types.ObjectIdentifier{Key: m.Key, VersionId: m.VersionId})
		}
		for len(ids) > 0 {
			n := min(len(ids), 1000) // DeleteObjects limit
			del, err := r.C.S3.DeleteObjects(ctx, &s3.DeleteObjectsInput{
				Bucket: &bucket, ExpectedBucketOwner: &r.account,
				Delete: &s3types.Delete{Objects: ids[:n], Quiet: aws.Bool(true)},
			})
			if err != nil {
				return fmt.Errorf("delete objects: %w", err)
			}
			if len(del.Errors) > 0 {
				e := del.Errors[0]
				return fmt.Errorf("delete %s: %s", aws.ToString(e.Key), aws.ToString(e.Message))
			}
			ids = ids[n:]
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		in.KeyMarker, in.VersionIdMarker = out.NextKeyMarker, out.NextVersionIdMarker
	}
	_, err := r.C.S3.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: &bucket, ExpectedBucketOwner: &r.account})
	return err
}

// waitGone polls check until it reports done, fails, or limit passes.
func (r *Runner) waitGone(ctx context.Context, what string, limit time.Duration, check func() (done bool, state string, err error)) error {
	deadline := time.Now().Add(limit)
	start := time.Now()
	lastNote := time.Now()
	for {
		done, state, err := check()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not deleted after %s (%s)", what, limit, state)
		}
		if time.Since(lastNote) >= time.Minute {
			fmt.Fprintf(r.Out, "waiting  %s %s (%s)\n", what, state, time.Since(start).Round(time.Second))
			lastNote = time.Now()
		}
		if err := sleep(ctx, r.Poll); err != nil {
			return err
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
