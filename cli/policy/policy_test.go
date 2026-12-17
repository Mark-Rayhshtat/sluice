package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

func mustParse(t *testing.T, y string) *Policy {
	t.Helper()
	p, err := Parse([]byte(y))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return p
}

func fakeResolver(m map[string][]string) func(context.Context, string) ([]net.IP, error) {
	return func(_ context.Context, host string) ([]net.IP, error) {
		v, ok := m[host]
		if !ok {
			return nil, errors.New("no such host")
		}
		var out []net.IP
		for _, s := range v {
			out = append(out, net.ParseIP(s))
		}
		return out, nil
	}
}

func TestHostRuleExactAndPort(t *testing.T) {
	p := mustParse(t, `
allow:
  - host: api.example.com
    port: 443
`)
	p.Resolve = fakeResolver(nil)
	ctx := context.Background()
	if d := p.Check(ctx, "api.example.com", 443); !d.Allowed {
		t.Errorf("exact host, right port: want allowed, got %q", d.Reason)
	}
	if d := p.Check(ctx, "API.example.com.", 443); !d.Allowed {
		t.Errorf("case and trailing dot: want allowed, got %q", d.Reason)
	}
	if d := p.Check(ctx, "api.example.com", 80); d.Allowed {
		t.Errorf("wrong port: want refused")
	}
	if d := p.Check(ctx, "other.example.com", 443); d.Allowed {
		t.Errorf("other host: want refused")
	}
}

func TestWildcardHost(t *testing.T) {
	p := mustParse(t, `
allow:
  - host: "*.eks.amazonaws.com"
`)
	p.Resolve = fakeResolver(nil)
	ctx := context.Background()
	if d := p.Check(ctx, "abc.gr7.us-east-1.eks.amazonaws.com", 443); !d.Allowed {
		t.Errorf("subdomain: want allowed, got %q", d.Reason)
	}
	if d := p.Check(ctx, "eks.amazonaws.com", 443); d.Allowed {
		t.Errorf("apex of wildcard: want refused")
	}
	if d := p.Check(ctx, "evil-eks.amazonaws.com.attacker.net", 443); d.Allowed {
		t.Errorf("suffix trick: want refused")
	}
}

func TestCIDRIPLiteral(t *testing.T) {
	p := mustParse(t, `
allow:
  - cidr: 10.20.0.0/16
    port: 443
`)
	ctx := context.Background()
	if d := p.Check(ctx, "10.20.3.4", 443); !d.Allowed {
		t.Errorf("inside cidr: want allowed, got %q", d.Reason)
	}
	if d := p.Check(ctx, "10.21.0.1", 443); d.Allowed {
		t.Errorf("outside cidr: want refused")
	}
	if d := p.Check(ctx, "10.20.3.4", 80); d.Allowed {
		t.Errorf("wrong port: want refused")
	}
}

func TestNameResolvingIntoCIDR(t *testing.T) {
	p := mustParse(t, `
allow:
  - cidr: 10.20.0.0/16
`)
	p.Resolve = fakeResolver(map[string][]string{
		"inside.internal": {"10.20.1.1", "10.20.1.2"},
		"mixed.internal":  {"10.20.1.1", "8.8.8.8"},
		"public.example":  {"93.184.216.34"},
	})
	ctx := context.Background()
	if d := p.Check(ctx, "inside.internal", 443); !d.Allowed {
		t.Errorf("all addresses inside: want allowed, got %q", d.Reason)
	}
	if d := p.Check(ctx, "mixed.internal", 443); d.Allowed {
		t.Errorf("one address outside: want refused (every address must match)")
	}
	if d := p.Check(ctx, "public.example", 443); d.Allowed {
		t.Errorf("public address: want refused")
	}
}

func TestUnresolvableNameRefused(t *testing.T) {
	p := mustParse(t, `
allow:
  - cidr: 10.0.0.0/8
`)
	p.Resolve = fakeResolver(nil)
	if d := p.Check(context.Background(), "missing.internal", 443); d.Allowed {
		t.Errorf("unresolvable name: want refused")
	}
}

func TestEmptyAllowListDeniesAll(t *testing.T) {
	p := mustParse(t, `allow: []`)
	p.Resolve = fakeResolver(nil)
	if d := p.Check(context.Background(), "anything.example", 443); d.Allowed {
		t.Errorf("empty list: want refused")
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"both host and cidr": "allow:\n  - host: a.example\n    cidr: 10.0.0.0/8\n",
		"neither":            "allow:\n  - port: 443\n",
		"bad cidr":           "allow:\n  - cidr: 10.0.0.0/99\n",
		"wildcard in middle": "allow:\n  - host: a.*.example\n",
		"port out of range":  "allow:\n  - host: a.example\n    port: 70000\n",
	}
	for name, y := range cases {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestSessionPayloadRoundTrip(t *testing.T) {
	p := mustParse(t, `
allow:
  - host: "*.eks.example"
    port: 443
  - cidr: 10.20.0.0/16
    port: 443
  - host: api.example
`)
	payload, err := p.SessionPayload()
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Allow []string `json:"allow"`
	}
	if err := json.Unmarshal([]byte(payload), &got); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	want := []string{"*.eks.example:443", "10.20.0.0/16:443", "api.example:0"}
	if len(got.Allow) != len(want) {
		t.Fatalf("allow = %v, want %v", got.Allow, want)
	}
	for i := range want {
		if got.Allow[i] != want[i] {
			t.Errorf("entry %d = %q, want %q", i, got.Allow[i], want[i])
		}
	}
}

func TestSessionPayloadSizeLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("allow:\n")
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&b, "  - host: host%03d.long-example-domain.example.com\n    port: 443\n", i)
	}
	p := mustParse(t, b.String())
	if _, err := p.SessionPayload(); err == nil {
		t.Fatal("oversized payload accepted")
	}
}

func TestMissingAllowKeyIsAnError(t *testing.T) {
	for _, y := range []string{"", "other: 1\n"} {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%q: want error for missing allow key", y)
		}
	}
	p, err := Parse([]byte("allow: []\n"))
	if err != nil {
		t.Fatalf("allow: [] rejected: %v", err)
	}
	p.Resolve = func(context.Context, string) ([]net.IP, error) { return nil, errors.New("no") }
	if d := p.Check(context.Background(), "anything.example", 443); d.Allowed {
		t.Error("allow: [] must deny all")
	}
}

func TestUnlistedDefaultsToDirect(t *testing.T) {
	if p := mustParse(t, "allow: []\n"); p.Unlisted != UnlistedDirect {
		t.Errorf("default unlisted = %q, want %q", p.Unlisted, UnlistedDirect)
	}
	if p := mustParse(t, "allow: []\nunlisted: deny\n"); p.Unlisted != UnlistedDeny {
		t.Errorf("unlisted = %q, want %q", p.Unlisted, UnlistedDeny)
	}
	if p := mustParse(t, "allow: []\nunlisted: direct\n"); p.Unlisted != UnlistedDirect {
		t.Errorf("unlisted = %q, want %q", p.Unlisted, UnlistedDirect)
	}
	if _, err := Parse([]byte("allow: []\nunlisted: tunnel\n")); err == nil || !strings.Contains(err.Error(), "unlisted") {
		t.Errorf("bad unlisted value: err = %v", err)
	}
}

func TestPartialCIDRMatchIsMarked(t *testing.T) {
	p := mustParse(t, "allow:\n  - cidr: 10.0.0.0/16\n")
	p.Resolve = fakeResolver(map[string][]string{
		"mixed.example":   {"10.0.1.5", "203.0.113.7"},
		"outside.example": {"203.0.113.7", "198.51.100.1"},
	})
	d := p.Check(context.Background(), "mixed.example", 443)
	if d.Allowed || !d.Partial {
		t.Errorf("mixed: %+v, want refused and partial", d)
	}
	d = p.Check(context.Background(), "outside.example", 443)
	if d.Allowed || d.Partial || len(d.IPs) != 2 {
		t.Errorf("outside: %+v, want refused, not partial, both IPs", d)
	}
}

func TestNoLookupWithoutCIDRRules(t *testing.T) {
	p := mustParse(t, "allow:\n  - host: \"*.internal.example\"\n")
	p.Resolve = func(context.Context, string) ([]net.IP, error) {
		t.Error("resolved a name although no cidr rule needs it")
		return nil, errors.New("no")
	}
	if d := p.Check(context.Background(), "registry.terraform.io", 443); d.Allowed || len(d.IPs) != 0 {
		t.Errorf("unlisted name: %+v", d)
	}
}
