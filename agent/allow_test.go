package main

import (
	"context"
	"errors"
	"net"
	"testing"
)

func stubLookup(t *testing.T, m map[string][]string) {
	t.Helper()
	old := lookupIP
	t.Cleanup(func() { lookupIP = old })
	lookupIP = func(_ context.Context, host string) ([]net.IP, error) {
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

func TestCIDRIPLiteral(t *testing.T) {
	al := mustAllow(t, "10.20.0.0/16:443")
	ctx := context.Background()
	if dial, ok, _ := al.dialAddr(ctx, "10.20.3.4:443"); !ok || dial != "10.20.3.4:443" {
		t.Errorf("inside range: ok=%v dial=%q", ok, dial)
	}
	if _, ok, _ := al.dialAddr(ctx, "10.21.0.1:443"); ok {
		t.Error("outside range allowed")
	}
	if _, ok, _ := al.dialAddr(ctx, "10.20.3.4:80"); ok {
		t.Error("wrong port allowed")
	}
}

func TestCIDRNameDialsCheckedIP(t *testing.T) {
	stubLookup(t, map[string][]string{
		"inside.internal": {"10.20.1.1", "10.20.1.2"},
		"mixed.internal":  {"10.20.1.1", "8.8.8.8"},
	})
	al := mustAllow(t, "10.20.0.0/16:443")
	ctx := context.Background()

	dial, ok, _ := al.dialAddr(ctx, "inside.internal:443")
	if !ok {
		t.Fatal("all addresses inside: refused")
	}
	if dial != "10.20.1.1:443" {
		t.Errorf("dial = %q, want the checked IP 10.20.1.1:443", dial)
	}
	if _, ok, _ := al.dialAddr(ctx, "mixed.internal:443"); ok {
		t.Error("one address outside: allowed")
	}
}

func TestNameWithoutRuleNotResolved(t *testing.T) {
	stubLookup(t, map[string][]string{"x.example": {"10.20.1.1"}})
	al := mustAllow(t, "api.example:443")
	if _, ok, reason := al.dialAddr(context.Background(), "x.example:443"); ok {
		t.Errorf("name not in list allowed (%s)", reason)
	}
}

func TestNameRuleDialsNameAsBefore(t *testing.T) {
	al := mustAllow(t, "api.example:443")
	dial, ok, _ := al.dialAddr(context.Background(), "api.example:443")
	if !ok || dial != "api.example:443" {
		t.Errorf("name rule: ok=%v dial=%q", ok, dial)
	}
}

func TestWildcardAndAnyPort(t *testing.T) {
	al, err := parseEntries([]string{"*.eks.example:443", "api.example:0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, ok, _ := al.dialAddr(ctx, "abc.eks.example:443"); !ok {
		t.Error("wildcard subdomain refused")
	}
	if _, ok, _ := al.dialAddr(ctx, "eks.example:443"); ok {
		t.Error("wildcard matched its apex")
	}
	if _, ok, _ := al.dialAddr(ctx, "abc.eks.example:80"); ok {
		t.Error("wildcard matched another port")
	}
	if _, ok, _ := al.dialAddr(ctx, "api.example:8443"); !ok {
		t.Error("any-port name refused on port 8443")
	}
}

func TestEntryNamesAreCaseInsensitive(t *testing.T) {
	al, _ := parseEntries([]string{"API.Example:443"})
	if _, ok, _ := al.dialAddr(context.Background(), "api.example:443"); !ok {
		t.Error("mixed-case entry not matched")
	}
}
