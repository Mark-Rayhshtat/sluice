package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const before = `# Sluice config
allow:
  - host: "*.eks.example"   # EKS API
    port: 443

session:
  region: eu-west-1          # old region
  image: old-image
  image_version: "1.0"
  network_connectors:
    - old-connector
  max_duration: 45m          # keep me

init:
  network:
    vpc_id: vpc-1
    subnets: [subnet-a]
`

var vals = SessionValues{
	Region:            "us-east-1",
	Image:             "arn:aws:lambda:us-east-1:111122223333:microvm-image:sluice-agent",
	ImageVersion:      "14.0",
	ExecutionRole:     "arn:aws:iam::111122223333:role/role-sluice-lambdavm-exec",
	NetworkConnectors: []string{"arn:aws:lambda:us-east-1:111122223333:network-connector:nc-1"},
}

func TestUpdateSessionKeepsTheRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.yaml")
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSession(path, vals); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	text := string(got)

	for _, want := range []string{
		"# Sluice config", "# EKS API", "# keep me", "max_duration: 45m", // comments and other keys kept
		`image_version: "14.0"`, // quoted, so it stays a string
		"vpc_id: vpc-1",         // other sections kept
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "old-connector") || strings.Contains(text, "old-image") || strings.Contains(text, "eu-west-1") {
		t.Errorf("old values left:\n%s", text)
	}

	var parsed struct {
		Session struct {
			Region            string   `yaml:"region"`
			Image             string   `yaml:"image"`
			ImageVersion      string   `yaml:"image_version"`
			ExecutionRole     string   `yaml:"execution_role"`
			NetworkConnectors []string `yaml:"network_connectors"`
			Profile           string   `yaml:"profile"`
		} `yaml:"session"`
	}
	if err := yaml.Unmarshal(got, &parsed); err != nil {
		t.Fatal(err)
	}
	s := parsed.Session
	if s.Region != vals.Region || s.Image != vals.Image || s.ImageVersion != "14.0" || s.ExecutionRole != vals.ExecutionRole ||
		len(s.NetworkConnectors) != 1 || s.NetworkConnectors[0] != vals.NetworkConnectors[0] || s.Profile != "" {
		t.Errorf("session = %+v", s)
	}

	bak, err := os.ReadFile(path + ".bak")
	if err != nil || string(bak) != before {
		t.Errorf("backup = %q, %v", bak, err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600 kept", info.Mode().Perm())
	}
}

func TestUpdateSessionUnchangedLeavesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.yaml")
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := UpdateSession(path, vals); err != nil || !changed {
		t.Fatalf("first run: changed %v, err %v", changed, err)
	}
	os.Remove(path + ".bak")
	first, _ := os.ReadFile(path)

	changed, err := UpdateSession(path, vals)
	if err != nil || changed {
		t.Fatalf("second run: changed %v, err %v", changed, err)
	}
	if _, err := os.Stat(path + ".bak"); err == nil {
		t.Error("backup written although nothing changed")
	}
	if second, _ := os.ReadFile(path); string(second) != string(first) {
		t.Errorf("file rewritten:\n%s", second)
	}

	// One value differs: the file is written again.
	v := vals
	v.ImageVersion = "99.0"
	if changed, err := UpdateSession(path, v); err != nil || !changed {
		t.Fatalf("new version: changed %v, err %v", changed, err)
	}
}

func TestUpdateSessionAddsSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.yaml")
	os.WriteFile(path, []byte("allow: []\ninit:\n  network: {vpc_id: vpc-1, subnets: [subnet-a]}\n"), 0o644)
	v := vals
	v.Profile = "admin"
	if _, err := UpdateSession(path, v); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), "session:") || !strings.Contains(string(got), "profile: admin") {
		t.Errorf("no session section:\n%s", got)
	}
}

func TestUpdateSessionRejectsBadShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.yaml")
	os.WriteFile(path, []byte("session: [1, 2]\n"), 0o644)
	if _, err := UpdateSession(path, vals); err == nil {
		t.Fatal("want an error for a non-mapping session")
	}
	if _, err := os.Stat(path + ".bak"); err == nil {
		t.Error("backup written although nothing was changed")
	}
}
