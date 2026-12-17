package policy

import (
	"strings"
	"testing"
)

func TestForwardsFromConfig(t *testing.T) {
	p, err := Parse([]byte(`
allow:
  - host: "db.example.com"
    port: 5432
forward:
  - listen: 127.0.0.1:25432
    target: DB.example.com.:5432
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Forwards) != 1 {
		t.Fatalf("want 1 forward, got %d", len(p.Forwards))
	}
	f := p.Forwards[0]
	if f.Listen != "127.0.0.1:25432" || f.Host != "db.example.com" || f.Port != 5432 {
		t.Errorf("forward = %+v", f)
	}
}

func TestNoForwardKeyIsFine(t *testing.T) {
	p, err := Parse([]byte("allow: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Forwards) != 0 {
		t.Errorf("want no forwards, got %d", len(p.Forwards))
	}
}

func TestForwardRejectsBadConfig(t *testing.T) {
	cases := []struct{ name, yaml string }{
		{"non-loopback listen", "allow: []\nforward:\n  - listen: 0.0.0.0:25432\n    target: db.example.com:5432\n"},
		{"listen without port", "allow: []\nforward:\n  - listen: 127.0.0.1\n    target: db.example.com:5432\n"},
		{"target without port", "allow: []\nforward:\n  - listen: 127.0.0.1:25432\n    target: db.example.com\n"},
		{"target port 0", "allow: []\nforward:\n  - listen: 127.0.0.1:25432\n    target: db.example.com:0\n"},
		{"target without host", "allow: []\nforward:\n  - listen: 127.0.0.1:25432\n    target: ':5432'\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse([]byte(c.yaml)); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func TestPayloadIgnoresForwards(t *testing.T) {
	p, err := Parse([]byte(`
allow:
  - host: "db.example.com"
    port: 5432
forward:
  - listen: 127.0.0.1:25432
    target: db.example.com:5432
`))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := p.SessionPayload()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, "25432") || strings.Contains(payload, "127.0.0.1") {
		t.Errorf("local forward leaked into the session payload: %s", payload)
	}
}
