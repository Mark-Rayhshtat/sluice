package setup

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Policy kinds for IAMPolicy.
const (
	PolicyAdmin = "admin" // sluice init and sluice destroy
	PolicyUser  = "user"  // sluice up, down, status, and init that only finds
)

// PolicyTarget is what an IAM policy is written for: the account, region and
// partition, and the resource names from the "init:" section.
type PolicyTarget struct {
	Partition string // empty: derived from the region
	Region    string
	Account   string
	Cfg       Config
}

type statement struct {
	Sid       string                       `json:"Sid"`
	Effect    string                       `json:"Effect"`
	Action    []string                     `json:"Action"`
	Resource  []string                     `json:"Resource"`
	Condition map[string]map[string]string `json:"Condition,omitempty"`
}

type document struct {
	Version   string      `json:"Version"`
	Statement []statement `json:"Statement"`
}

// IAMPolicy returns the identity policy JSON for people who run sluice.
//
// admin covers sluice init (create) and sluice destroy. Deletes of the
// security group and the network connector are limited to resources tagged
// managed-by=sluice; the other resources are limited by name.
//
// user covers sluice up, down and status, plus the read-only lookups of
// sluice init, so a user can write the "session:" section of their own
// sluice.yaml without creating anything.
//
// Lambda authorizes every MicroVM action (run, get, terminate, auth token)
// against the image, not the MicroVM: there is no MicroVM resource type and a
// MicroVM cannot be tagged. So anyone with the user policy can open or end
// any session started from the same image. Use one image (and one set of
// resources) per group of people who may share sessions.
func IAMPolicy(kind string, t PolicyTarget) ([]byte, error) {
	if t.Region == "" || t.Account == "" {
		return nil, fmt.Errorf("region and account are required")
	}
	if t.Partition == "" {
		t.Partition = partitionOf(t.Region)
	}
	var st []statement
	switch kind {
	case PolicyAdmin:
		st = adminStatements(t)
	case PolicyUser:
		st = userStatements(t)
	default:
		return nil, fmt.Errorf("policy kind %q: want %q or %q", kind, PolicyAdmin, PolicyUser)
	}
	return json.MarshalIndent(document{Version: "2012-10-17", Statement: st}, "", "  ")
}

// partitionOf derives the partition from the region name.
func partitionOf(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "aws-cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "aws-us-gov"
	default:
		return "aws"
	}
}

// arns builds the ARNs both policies use.
type arns struct {
	t PolicyTarget
}

func (a arns) bucket() string {
	b := a.t.Cfg.Bucket
	if b == "" {
		b = DefaultBucket(a.t.Account, a.t.Region)
	}
	return "arn:" + a.t.Partition + ":s3:::" + b
}

func (a arns) role(name string) string {
	return "arn:" + a.t.Partition + ":iam::" + a.t.Account + ":role/" + name
}

func (a arns) regional(service, resource string) string {
	return "arn:" + a.t.Partition + ":" + service + ":" + a.t.Region + ":" + a.t.Account + ":" + resource
}

func (a arns) image() string      { return a.regional("lambda", "microvm-image:"+a.t.Cfg.Image) }
func (a arns) connectors() string { return a.regional("lambda", "network-connector:*") }

func (a arns) logGroup() []string {
	lg := a.regional("logs", "log-group:"+a.t.Cfg.LogGroup)
	return []string{lg, lg + ":*"}
}

var (
	passToLambda = map[string]map[string]string{"StringEquals": {"iam:PassedToService": "lambda.amazonaws.com"}}
	taggedSluice = map[string]map[string]string{"StringEquals": {"aws:ResourceTag/" + TagManagedBy: ManagedByValue}}
)

// lookupStatements are the read calls sluice init makes when it only finds
// resources. Both policies include them.
func lookupStatements(a arns) []statement {
	return []statement{
		{Sid: "SluiceLookupAccount", Effect: "Allow", Resource: []string{"*"}, Action: []string{
			"ec2:DescribeVpcs", "ec2:DescribeSubnets", "ec2:DescribeSecurityGroups",
			"logs:DescribeLogGroups",
			"lambda:ListNetworkConnectors", "lambda:ListMicrovmImages", "lambda:ListMicrovms",
		}},
		{Sid: "SluiceLookupBucket", Effect: "Allow", Resource: []string{a.bucket()},
			Action: []string{"s3:ListBucket", "s3:GetBucketTagging"}},
		{Sid: "SluiceLookupLogGroup", Effect: "Allow", Resource: a.logGroup(),
			Action: []string{"logs:ListTagsForResource"}},
		{Sid: "SluiceLookupRoles", Effect: "Allow",
			Resource: []string{a.role(a.t.Cfg.BuildRole), a.role(a.t.Cfg.ExecutionRole), a.role(a.t.Cfg.OperatorRole)},
			Action:   []string{"iam:GetRole"}},
		{Sid: "SluiceLookupConnector", Effect: "Allow", Resource: []string{a.connectors()},
			Action: []string{"lambda:GetNetworkConnector", "lambda:ListTags"}},
		{Sid: "SluiceLookupImage", Effect: "Allow", Resource: []string{a.image()},
			Action: []string{"lambda:GetMicrovmImage", "lambda:ListMicrovmImageVersions", "lambda:ListTags"}},
	}
}

func userStatements(t PolicyTarget) []statement {
	a := arns{t}
	return append(lookupStatements(a),
		statement{Sid: "SluiceSession", Effect: "Allow", Resource: []string{a.image()}, Action: []string{
			"lambda:RunMicrovm", "lambda:GetMicrovm", "lambda:TerminateMicrovm", "lambda:CreateMicrovmAuthToken",
		}},
		// PassNetworkConnector has no resource type: it cannot be limited to
		// one connector.
		statement{Sid: "SluicePassConnector", Effect: "Allow", Resource: []string{"*"},
			Action: []string{"lambda:PassNetworkConnector"}},
		statement{Sid: "SluicePassExecutionRole", Effect: "Allow", Resource: []string{a.role(t.Cfg.ExecutionRole)},
			Action: []string{"iam:PassRole"}, Condition: passToLambda},
	)
}

func adminStatements(t PolicyTarget) []statement {
	a := arns{t}
	roles := []string{a.role(t.Cfg.BuildRole), a.role(t.Cfg.ExecutionRole), a.role(t.Cfg.OperatorRole)}
	sg := a.regional("ec2", "security-group/*")
	return append(lookupStatements(a),
		statement{Sid: "SluiceBucket", Effect: "Allow", Resource: []string{a.bucket()}, Action: []string{
			"s3:CreateBucket", "s3:PutBucketTagging", "s3:PutBucketPublicAccessBlock",
			"s3:PutEncryptionConfiguration", "s3:PutBucketVersioning", "s3:ListBucketVersions", "s3:DeleteBucket",
		}},
		statement{Sid: "SluiceBucketObjects", Effect: "Allow", Resource: []string{a.bucket() + "/*"}, Action: []string{
			"s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion",
		}},
		statement{Sid: "SluiceLogGroup", Effect: "Allow", Resource: a.logGroup(), Action: []string{
			"logs:CreateLogGroup", "logs:TagResource", "logs:PutRetentionPolicy", "logs:DeleteLogGroup",
		}},
		statement{Sid: "SluiceRoles", Effect: "Allow", Resource: roles, Action: []string{
			"iam:CreateRole", "iam:TagRole", "iam:PutRolePolicy", "iam:ListRolePolicies",
			"iam:ListAttachedRolePolicies", "iam:DeleteRolePolicy", "iam:DetachRolePolicy", "iam:DeleteRole",
		}},
		statement{Sid: "SluiceOperatorRolePolicy", Effect: "Allow", Resource: []string{a.role(t.Cfg.OperatorRole)},
			Action: []string{"iam:AttachRolePolicy"},
			Condition: map[string]map[string]string{"ArnEquals": {
				"iam:PolicyARN": "arn:" + t.Partition + ":iam::aws:policy/" + operatorPolicy,
			}}},
		// init passes the build role to the image and the operator role to
		// the connector.
		statement{Sid: "SluicePassRoles", Effect: "Allow",
			Resource: []string{a.role(t.Cfg.BuildRole), a.role(t.Cfg.OperatorRole)},
			Action:   []string{"iam:PassRole"}, Condition: passToLambda},
		statement{Sid: "SluiceSecurityGroupCreate", Effect: "Allow",
			Resource: []string{a.regional("ec2", "vpc/"+t.Cfg.VpcID), sg},
			Action:   []string{"ec2:CreateSecurityGroup"}},
		statement{Sid: "SluiceSecurityGroupTagOnCreate", Effect: "Allow", Resource: []string{sg},
			Action:    []string{"ec2:CreateTags"},
			Condition: map[string]map[string]string{"StringEquals": {"ec2:CreateAction": "CreateSecurityGroup"}}},
		statement{Sid: "SluiceSecurityGroupDelete", Effect: "Allow", Resource: []string{sg},
			Action: []string{"ec2:DeleteSecurityGroup"}, Condition: taggedSluice},
		statement{Sid: "SluiceConnectorCreate", Effect: "Allow", Resource: []string{a.connectors()},
			Action: []string{"lambda:CreateNetworkConnector", "lambda:TagResource"}},
		statement{Sid: "SluiceConnectorDelete", Effect: "Allow", Resource: []string{a.connectors()},
			Action: []string{"lambda:DeleteNetworkConnector"}, Condition: taggedSluice},
		statement{Sid: "SluiceImage", Effect: "Allow", Resource: []string{a.image()}, Action: []string{
			"lambda:UpdateMicrovmImage", "lambda:DeleteMicrovmImage", "lambda:DeleteMicrovmImageVersion",
			"lambda:TagResource",
		}},
		// CreateMicrovmImage has no resource type; PassNetworkConnector is
		// part of its authorization.
		statement{Sid: "SluiceImageCreate", Effect: "Allow", Resource: []string{"*"},
			Action: []string{"lambda:CreateMicrovmImage", "lambda:PassNetworkConnector"}},
	)
}
