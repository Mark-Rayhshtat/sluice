package session

import (
	"strings"
	"testing"
	"time"
)

func TestConfigDefaults(t *testing.T) {
	c, err := ParseConfig([]byte(`
allow: []
session:
  region: us-east-1
  image: sluice-agent
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.AgentPort != 8080 || c.MaxDuration != 30*time.Minute || c.IdleSuspend != 5*time.Minute || c.SuspendedTimeout != 10*time.Minute {
		t.Errorf("defaults = %+v", c)
	}
}

func TestConfigAllFields(t *testing.T) {
	c, err := ParseConfig([]byte(`
session:
  region: us-east-1
  profile: lab
  image: arn:aws:lambda:us-east-1:111122223333:microvm-image:sluice-agent
  image_version: "14.0"
  execution_role: arn:aws:iam::111122223333:role/exec
  network_connectors: [nc-1, nc-2]
  agent_port: 9090
  max_duration: 2h
  idle_suspend: 1m
  suspended_timeout: 90s
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Profile != "lab" || c.ImageVersion != "14.0" || c.ExecutionRole == "" || len(c.NetworkConnectors) != 2 ||
		c.AgentPort != 9090 || c.MaxDuration != 2*time.Hour || c.IdleSuspend != time.Minute || c.SuspendedTimeout != 90*time.Second {
		t.Errorf("config = %+v", c)
	}
}

func TestConfigErrors(t *testing.T) {
	cases := []struct{ name, yaml, want string }{
		{"no section", "allow: []\n", `no "session" section`},
		{"no region", "session:\n  image: x\n", "region is required"},
		{"no image", "session:\n  region: us-east-1\n", "image is required"},
		{"bad duration", "session:\n  region: r\n  image: x\n  max_duration: soon\n", "max_duration"},
		{"over 8h", "session:\n  region: r\n  image: x\n  max_duration: 9h\n", "between 1m and 8h"},
		{"under 1m", "session:\n  region: r\n  image: x\n  max_duration: 30s\n", "between 1m and 8h"},
		{"bad port", "session:\n  region: r\n  image: x\n  agent_port: 70000\n", "agent_port"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseConfig([]byte(c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want it to mention %q", err, c.want)
			}
		})
	}
}
