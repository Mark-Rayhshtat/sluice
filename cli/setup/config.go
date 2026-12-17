// Package setup implements "sluice init": it finds or creates the AWS
// resources a session needs (shared by all users of an account and region)
// and writes the "session:" section of sluice.yaml.
package setup

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Default resource names. The bucket name also needs the account and region,
// see DefaultBucket.
const (
	DefaultBuildRole     = "role-sluice-lambdavm-build"
	DefaultExecutionRole = "role-sluice-lambdavm-exec"
	DefaultOperatorRole  = "role-sluice-lambdavm-connector"
	DefaultImage         = "sluice-agent"
	DefaultSecurityGroup = "sgr-sluice-agent"
	DefaultConnector     = "nc-sluice-agent"
	DefaultLogGroup      = "/aws/lambda-microvms/sluice-agent"

	// LogRetentionDays is the retention of the log group init creates.
	LogRetentionDays = 7
)

// DefaultBucket is the default artifacts bucket name.
func DefaultBucket(account, region string) string {
	return fmt.Sprintf("s3-sluice-artifacts-%s-%s", account, region)
}

// Config is the "init:" section of sluice.yaml with defaults applied.
// Bucket stays empty when not set: its default needs the account id, known
// only after the first AWS call.
type Config struct {
	Region  string // empty: region of the terminal's AWS configuration
	Profile string // empty: the terminal's AWS credentials

	VpcID   string
	Subnets []string

	Bucket        string
	BuildRole     string
	ExecutionRole string
	OperatorRole  string
	Image         string
	SecurityGroup string
	Connector     string
	LogGroup      string

	Tags map[string]string // extra tags, added to the default tags
}

type fileConfig struct {
	Init *fileInit `yaml:"init"`
}

type fileInit struct {
	Region  string `yaml:"region"`
	Profile string `yaml:"profile"`
	Network struct {
		VpcID   string   `yaml:"vpc_id"`
		Subnets []string `yaml:"subnets"`
	} `yaml:"network"`
	ArtifactsBucket       string            `yaml:"artifacts_bucket"`
	BuildRole             string            `yaml:"build_role"`
	ExecutionRole         string            `yaml:"execution_role"`
	ConnectorOperatorRole string            `yaml:"connector_operator_role"`
	Image                 string            `yaml:"image"`
	SecurityGroup         string            `yaml:"security_group"`
	NetworkConnector      string            `yaml:"network_connector"`
	LogGroup              string            `yaml:"log_group"`
	Tags                  map[string]string `yaml:"tags"`
}

// LoadConfig reads the "init:" section of the file at path.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	c, err := ParseConfig(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

var (
	roleName   = regexp.MustCompile(`^[\w+=,.@-]{1,64}$`)
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
)

// ParseConfig parses the "init:" section and applies the default names.
func ParseConfig(data []byte) (Config, error) {
	var fc fileConfig
	if err := yaml.Unmarshal(data, &fc); err != nil {
		return Config{}, err
	}
	if fc.Init == nil {
		return Config{}, errors.New(`no "init" section; "sluice init" needs at least init.network.vpc_id and init.network.subnets (see sluice.example.yaml)`)
	}
	fi := fc.Init

	c := Config{
		Region:        strings.TrimSpace(fi.Region),
		Profile:       strings.TrimSpace(fi.Profile),
		VpcID:         strings.TrimSpace(fi.Network.VpcID),
		Bucket:        strings.TrimSpace(fi.ArtifactsBucket),
		BuildRole:     orDefault(fi.BuildRole, DefaultBuildRole),
		ExecutionRole: orDefault(fi.ExecutionRole, DefaultExecutionRole),
		OperatorRole:  orDefault(fi.ConnectorOperatorRole, DefaultOperatorRole),
		Image:         orDefault(fi.Image, DefaultImage),
		SecurityGroup: orDefault(fi.SecurityGroup, DefaultSecurityGroup),
		Connector:     orDefault(fi.NetworkConnector, DefaultConnector),
		LogGroup:      orDefault(fi.LogGroup, DefaultLogGroup),
		Tags:          map[string]string{},
	}

	if c.VpcID == "" {
		return Config{}, errors.New("init.network.vpc_id is required")
	}
	if !strings.HasPrefix(c.VpcID, "vpc-") {
		return Config{}, fmt.Errorf("init.network.vpc_id %q: expected vpc-...", c.VpcID)
	}
	if len(fi.Network.Subnets) == 0 {
		return Config{}, errors.New("init.network.subnets is required (at least one subnet)")
	}
	seen := map[string]bool{}
	for _, s := range fi.Network.Subnets {
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "subnet-") {
			return Config{}, fmt.Errorf("init.network.subnets: %q: expected subnet-...", s)
		}
		if seen[s] {
			return Config{}, fmt.Errorf("init.network.subnets: %s is listed twice", s)
		}
		seen[s] = true
		c.Subnets = append(c.Subnets, s)
	}

	if c.Bucket != "" && !bucketName.MatchString(c.Bucket) {
		return Config{}, fmt.Errorf("init.artifacts_bucket %q is not a valid S3 bucket name", c.Bucket)
	}
	for _, r := range []struct{ key, name string }{
		{"init.build_role", c.BuildRole},
		{"init.execution_role", c.ExecutionRole},
		{"init.connector_operator_role", c.OperatorRole},
	} {
		if !roleName.MatchString(r.name) {
			return Config{}, fmt.Errorf("%s %q is not a valid IAM role name", r.key, r.name)
		}
	}
	if strings.HasPrefix(strings.ToLower(c.SecurityGroup), "sg-") {
		// AWS rejects security group names that start with "sg-".
		return Config{}, fmt.Errorf("init.security_group %q: names must not start with sg-", c.SecurityGroup)
	}
	if !strings.HasPrefix(c.LogGroup, "/") {
		// Not an AWS rule; a log group name without a leading slash is almost
		// always a typo for the /aws/lambda-microvms/... form.
		return Config{}, fmt.Errorf("init.log_group %q: expected a path such as %s", c.LogGroup, DefaultLogGroup)
	}

	for k, v := range fi.Tags {
		if reservedTag(k) {
			return Config{}, fmt.Errorf("init.tags: %q is set by sluice and cannot be overridden", k)
		}
		c.Tags[k] = v
	}
	return c, nil
}

func orDefault(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}
