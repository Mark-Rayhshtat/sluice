package setup

import (
	"encoding/json"
	"strings"
	"testing"
)

func policyFor(t *testing.T, kind string, tg PolicyTarget) document {
	t.Helper()
	out, err := IAMPolicy(kind, tg)
	if err != nil {
		t.Fatal(err)
	}
	var d document
	if err := json.Unmarshal(out, &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	return d
}

func target() PolicyTarget {
	return PolicyTarget{Region: "us-east-1", Account: testAccount, Cfg: testConfig()}
}

// actions maps each action to the last statement that grants it.
func actions(d document) map[string]statement {
	m := map[string]statement{}
	for _, s := range d.Statement {
		for _, a := range s.Action {
			m[a] = s
		}
	}
	return m
}

func TestUserPolicyOnlyRunsSessions(t *testing.T) {
	acts := actions(policyFor(t, PolicyUser, target()))
	for _, a := range []string{"lambda:RunMicrovm", "lambda:CreateMicrovmAuthToken", "lambda:TerminateMicrovm", "iam:PassRole"} {
		if _, ok := acts[a]; !ok {
			t.Errorf("user policy lacks %s", a)
		}
	}
	for a := range acts {
		if (strings.Contains(a, "Create") && a != "lambda:CreateMicrovmAuthToken") || strings.Contains(a, "Delete") {
			t.Errorf("user policy allows %s", a)
		}
	}
	image := "arn:aws:lambda:us-east-1:" + testAccount + ":microvm-image:" + DefaultImage
	if r := acts["lambda:RunMicrovm"].Resource; len(r) != 1 || r[0] != image {
		t.Errorf("RunMicrovm resource %v, want %s", r, image)
	}
	pass := acts["iam:PassRole"]
	if pass.Resource[0] != "arn:aws:iam::"+testAccount+":role/"+DefaultExecutionRole ||
		pass.Condition["StringEquals"]["iam:PassedToService"] != "lambda.amazonaws.com" {
		t.Errorf("PassRole %+v", pass)
	}
}

func TestAdminPolicyLimitsDeletesAndAttach(t *testing.T) {
	d := policyFor(t, PolicyAdmin, target())
	acts := actions(d)
	for _, a := range []string{"ec2:DeleteSecurityGroup", "lambda:DeleteNetworkConnector"} {
		if acts[a].Condition["StringEquals"]["aws:ResourceTag/managed-by"] != "sluice" {
			t.Errorf("%s is not limited to managed-by=sluice: %+v", a, acts[a])
		}
	}
	attach := acts["iam:AttachRolePolicy"]
	if attach.Condition["ArnEquals"]["iam:PolicyARN"] != "arn:aws:iam::aws:policy/AWSLambdaNetworkConnectorOperatorPolicy" {
		t.Errorf("AttachRolePolicy not limited to the operator policy: %+v", attach)
	}
	if r := acts["s3:CreateBucket"].Resource[0]; r != "arn:aws:s3:::"+DefaultBucket(testAccount, "us-east-1") {
		t.Errorf("bucket resource %s", r)
	}
	if r := acts["ec2:CreateSecurityGroup"].Resource[0]; r != "arn:aws:ec2:us-east-1:"+testAccount+":vpc/vpc-1" {
		t.Errorf("vpc resource %s", r)
	}
	sids := map[string]bool{}
	for _, s := range d.Statement {
		if sids[s.Sid] {
			t.Errorf("duplicate Sid %s", s.Sid)
		}
		sids[s.Sid] = true
	}
}

func TestPolicyNamesAndPartition(t *testing.T) {
	tg := target()
	tg.Region = "cn-north-1"
	tg.Cfg.Bucket = "my-bucket"
	tg.Cfg.Image = "team-a-agent"
	out, err := IAMPolicy(PolicyAdmin, tg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"arn:aws-cn:s3:::my-bucket", "arn:aws-cn:lambda:cn-north-1:" + testAccount + ":microvm-image:team-a-agent"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(s, "arn:aws:") {
		t.Error("partition aws used for a cn region")
	}
}

func TestPolicyErrors(t *testing.T) {
	if _, err := IAMPolicy("root", target()); err == nil {
		t.Error("unknown kind accepted")
	}
	tg := target()
	tg.Account = ""
	if _, err := IAMPolicy(PolicyUser, tg); err == nil {
		t.Error("missing account accepted")
	}
}
