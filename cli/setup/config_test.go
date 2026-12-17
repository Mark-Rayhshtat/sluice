package setup

import (
	"strings"
	"testing"
)

func TestParseConfigDefaults(t *testing.T) {
	c, err := ParseConfig([]byte(`
allow: []
init:
  network:
    vpc_id: vpc-1
    subnets: [subnet-a, subnet-b]
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Region != "" || c.Profile != "" || c.Bucket != "" {
		t.Errorf("region/profile/bucket should stay empty: %+v", c)
	}
	if c.BuildRole != DefaultBuildRole || c.ExecutionRole != DefaultExecutionRole || c.OperatorRole != DefaultOperatorRole ||
		c.Image != DefaultImage || c.SecurityGroup != DefaultSecurityGroup || c.Connector != DefaultConnector ||
		c.LogGroup != DefaultLogGroup {
		t.Errorf("defaults not applied: %+v", c)
	}
	if DefaultBucket("111122223333", "us-east-1") != "s3-sluice-artifacts-111122223333-us-east-1" {
		t.Error("bucket default")
	}
}

func TestParseConfigAllFields(t *testing.T) {
	c, err := ParseConfig([]byte(`
init:
  region: eu-west-1
  profile: admin
  network: {vpc_id: vpc-2, subnets: [subnet-x]}
  artifacts_bucket: my-bucket
  build_role: b
  execution_role: e
  connector_operator_role: o
  image: img
  security_group: grp
  network_connector: nc
  log_group: /custom/logs
  tags: {team: platform, cost-center: "42"}
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Region != "eu-west-1" || c.Profile != "admin" || c.VpcID != "vpc-2" || c.Subnets[0] != "subnet-x" ||
		c.Bucket != "my-bucket" || c.BuildRole != "b" || c.ExecutionRole != "e" || c.OperatorRole != "o" ||
		c.Image != "img" || c.SecurityGroup != "grp" || c.Connector != "nc" || c.LogGroup != "/custom/logs" ||
		c.Tags["team"] != "platform" || c.Tags["cost-center"] != "42" {
		t.Errorf("config = %+v", c)
	}
}

// The example in the repo must stay a valid init config.
func TestExampleConfigParses(t *testing.T) {
	c, err := LoadConfig("../sluice.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.VpcID == "" || len(c.Subnets) != 2 || c.Image != DefaultImage {
		t.Errorf("example init = %+v", c)
	}
}

func TestParseConfigErrors(t *testing.T) {
	net := "  network: {vpc_id: vpc-1, subnets: [subnet-a]}\n"
	for name, tc := range map[string]struct{ yaml, want string }{
		"no init section":     {"allow: []\n", `no "init" section`},
		"no vpc":              {"init:\n  network: {subnets: [subnet-a]}\n", "vpc_id is required"},
		"bad vpc":             {"init:\n  network: {vpc_id: 1, subnets: [subnet-a]}\n", "expected vpc-"},
		"no subnets":          {"init:\n  network: {vpc_id: vpc-1}\n", "subnets is required"},
		"bad subnet":          {"init:\n  network: {vpc_id: vpc-1, subnets: [a]}\n", "expected subnet-"},
		"duplicate subnet":    {"init:\n  network: {vpc_id: vpc-1, subnets: [subnet-a, subnet-a]}\n", "listed twice"},
		"bad bucket":          {"init:\n" + net + "  artifacts_bucket: Bad_Name\n", "not a valid S3 bucket name"},
		"bad role":            {"init:\n" + net + "  build_role: \"a b\"\n", "not a valid IAM role name"},
		"sg- prefix":          {"init:\n" + net + "  security_group: sg-mine\n", "must not start with sg-"},
		"log group no slash":  {"init:\n" + net + "  log_group: logs\n", "expected a path"},
		"reserved tag":        {"init:\n" + net + "  tags: {managed-by: me}\n", "cannot be overridden"},
		"reserved sluice tag": {"init:\n" + net + "  tags: {\"sluice:component\": x}\n", "cannot be overridden"},
		"aws tag":             {"init:\n" + net + "  tags: {\"aws:x\": y}\n", "cannot be overridden"},
	} {
		_, err := ParseConfig([]byte(tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
