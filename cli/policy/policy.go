// Package policy loads the allow list from sluice.yaml and decides whether a
// destination may be tunnelled. A rule is either a host name (exact or
// "*.suffix" wildcard) or a CIDR range, optionally limited to one port.
package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Rule is one entry of the allow list.
type Rule struct {
	Host string     // exact name or "*.suffix"; empty for CIDR rules
	CIDR *net.IPNet // nil for host rules
	Port int        // 0 means any port
}

// Policy is the parsed allow list.
type Policy struct {
	Rules []Rule
	// Forwards are the local TCP forwards declared under "forward:".
	Forwards []Forward
	// Unlisted says what happens to a destination that no rule allows:
	// UnlistedDirect (the default) connects it straight from this computer,
	// UnlistedDeny refuses it. Unlisted traffic never enters the tunnel.
	Unlisted string
	// Resolve looks up a host name. It is a field so tests can replace it.
	Resolve func(ctx context.Context, host string) ([]net.IP, error)
}

// Values of Policy.Unlisted and of the "unlisted:" key.
const (
	UnlistedDirect = "direct"
	UnlistedDeny   = "deny"
)

type fileRule struct {
	Host string `yaml:"host"`
	CIDR string `yaml:"cidr"`
	Port int    `yaml:"port"`
}

type fileConfig struct {
	// A pointer tells "allow" missing (an error) from "allow: []" (deny all).
	Allow *[]fileRule `yaml:"allow"`
	// Forward is optional. Each entry is a loopback listener that tunnels to
	// one target through the same allow rules as SOCKS.
	Forward []fileForward `yaml:"forward"`
	// Unlisted is "direct" (default) or "deny".
	Unlisted string `yaml:"unlisted"`
}

// Forward is a local TCP listener (Listen, always loopback) that tunnels each
// connection to Host:Port through the allow list.
type Forward struct {
	Listen string
	Host   string
	Port   int
}

type fileForward struct {
	Listen string `yaml:"listen"`
	Target string `yaml:"target"`
}

// Load reads sluice.yaml from path.
func Load(path string) (*Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse builds a Policy from YAML bytes. The "allow" key is required so that
// an empty or mistyped file cannot be mistaken for a policy. "allow: []" is
// valid and denies everything.
func Parse(data []byte) (*Policy, error) {
	var cfg fileConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse sluice.yaml: %w", err)
	}
	if cfg.Allow == nil {
		return nil, errors.New(`sluice.yaml has no "allow" key; write "allow: []" to deny all, or list the destinations`)
	}
	p := &Policy{Resolve: defaultResolve, Unlisted: UnlistedDirect}
	switch cfg.Unlisted {
	case "", UnlistedDirect:
	case UnlistedDeny:
		p.Unlisted = UnlistedDeny
	default:
		return nil, fmt.Errorf(`unlisted: %q; use "direct" (connect from this computer) or "deny"`, cfg.Unlisted)
	}
	for i, fr := range *cfg.Allow {
		r, err := fr.toRule()
		if err != nil {
			return nil, fmt.Errorf("allow[%d]: %w", i, err)
		}
		p.Rules = append(p.Rules, r)
	}
	for i, ff := range cfg.Forward {
		f, err := ff.toForward()
		if err != nil {
			return nil, fmt.Errorf("forward[%d]: %w", i, err)
		}
		p.Forwards = append(p.Forwards, f)
	}
	return p, nil
}

func (ff fileForward) toForward() (Forward, error) {
	lh, lp, err := net.SplitHostPort(ff.Listen)
	if err != nil {
		return Forward{}, fmt.Errorf("listen %q: %w", ff.Listen, err)
	}
	if ip := net.ParseIP(lh); lh != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return Forward{}, fmt.Errorf("listen %q: address must be loopback", ff.Listen)
	}
	if n, err := strconv.Atoi(lp); err != nil || n < 1 || n > 65535 {
		return Forward{}, fmt.Errorf("listen %q: port must be 1-65535", ff.Listen)
	}
	th, tp, err := net.SplitHostPort(ff.Target)
	if err != nil {
		return Forward{}, fmt.Errorf("target %q: %w", ff.Target, err)
	}
	port, err := strconv.Atoi(tp)
	if err != nil || port < 1 || port > 65535 || th == "" {
		return Forward{}, fmt.Errorf("target %q: want host:port with port 1-65535", ff.Target)
	}
	return Forward{
		Listen: ff.Listen,
		Host:   strings.ToLower(strings.TrimSuffix(th, ".")),
		Port:   port,
	}, nil
}

func (fr fileRule) toRule() (Rule, error) {
	if fr.Port < 0 || fr.Port > 65535 {
		return Rule{}, fmt.Errorf("port %d out of range", fr.Port)
	}
	hasHost, hasCIDR := fr.Host != "", fr.CIDR != ""
	if hasHost == hasCIDR {
		return Rule{}, errors.New("set exactly one of host or cidr")
	}
	r := Rule{Port: fr.Port}
	if hasCIDR {
		_, n, err := net.ParseCIDR(fr.CIDR)
		if err != nil {
			return Rule{}, fmt.Errorf("cidr %q: %w", fr.CIDR, err)
		}
		r.CIDR = n
		return r, nil
	}
	h := strings.ToLower(strings.TrimSuffix(fr.Host, "."))
	if strings.Contains(h, "*") && !strings.HasPrefix(h, "*.") {
		return Rule{}, fmt.Errorf("host %q: wildcard only allowed as *.suffix", fr.Host)
	}
	r.Host = h
	return r, nil
}

func defaultResolve(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

func (r Rule) portOK(port int) bool { return r.Port == 0 || r.Port == port }

func (r Rule) hostMatches(host string) bool {
	if strings.HasPrefix(r.Host, "*.") {
		return strings.HasSuffix(host, r.Host[1:]) && host != r.Host[2:]
	}
	return host == r.Host
}

// Decision is the result of Check.
type Decision struct {
	Allowed bool
	Reason  string
	// IPs are the addresses the decision was based on (empty for name-only matches).
	IPs []net.IP
	// Partial is set when a name resolved to addresses of which some are in
	// a CIDR rule and some are not. Such a target is refused, never sent
	// direct: which path it took would depend on the address picked.
	Partial bool
}

// Check decides whether host:port may be tunnelled.
//
// A name rule that matches allows the target without DNS. Otherwise the name
// is resolved, and every resolved address must fall inside a CIDR rule with a
// matching port. Requiring every address (not just one) means the decision
// does not depend on which address the client or agent later picks.
func (p *Policy) Check(ctx context.Context, host string, port int) Decision {
	host = strings.ToLower(strings.TrimSuffix(host, "."))

	if ip := net.ParseIP(host); ip != nil {
		if p.ipAllowed(ip, port) {
			return Decision{Allowed: true, Reason: "cidr rule", IPs: []net.IP{ip}}
		}
		return Decision{Reason: "ip not in any cidr rule"}
	}

	for _, r := range p.Rules {
		if r.CIDR == nil && r.portOK(port) && r.hostMatches(host) {
			return Decision{Allowed: true, Reason: "host rule"}
		}
	}

	if !p.hasCIDR() {
		// Only CIDR rules need the addresses; skip the lookup.
		return Decision{Reason: "no rule matches"}
	}
	if p.Resolve == nil {
		return Decision{Reason: "no resolver"}
	}
	ips, err := p.Resolve(ctx, host)
	if err != nil || len(ips) == 0 {
		return Decision{Reason: "name did not resolve"}
	}
	in, out := 0, net.IP(nil)
	for _, ip := range ips {
		if p.ipAllowed(ip, port) {
			in++
		} else if out == nil {
			out = ip
		}
	}
	if out != nil {
		return Decision{Reason: fmt.Sprintf("resolved %s is not in any cidr rule", out), IPs: ips, Partial: in > 0}
	}
	return Decision{Allowed: true, Reason: "all resolved addresses in cidr rules", IPs: ips}
}

func (p *Policy) hasCIDR() bool {
	for _, r := range p.Rules {
		if r.CIDR != nil {
			return true
		}
	}
	return false
}

func (p *Policy) ipAllowed(ip net.IP, port int) bool {
	for _, r := range p.Rules {
		if r.CIDR != nil && r.portOK(port) && r.CIDR.Contains(ip) {
			return true
		}
	}
	return false
}

// Describe returns a short human-readable form of the rules, for startup logs.
func (p *Policy) Describe() string {
	parts := make([]string, 0, len(p.Rules))
	for _, r := range p.Rules {
		var s string
		if r.CIDR != nil {
			s = r.CIDR.String()
		} else {
			s = r.Host
		}
		if r.Port != 0 {
			s += ":" + strconv.Itoa(r.Port)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

// MaxPayloadBytes is the limit on --run-hook-payload.
const MaxPayloadBytes = 4096

// SessionPayload returns the JSON for run-microvm --run-hook-payload. The agent
// reads it in its /run hook and enforces the same rules. Port 0 (any port) is
// written as :0.
func (p *Policy) SessionPayload() (string, error) {
	entries := make([]string, 0, len(p.Rules))
	for _, r := range p.Rules {
		if r.CIDR != nil {
			entries = append(entries, r.CIDR.String()+":"+strconv.Itoa(r.Port))
			continue
		}
		entries = append(entries, r.Host+":"+strconv.Itoa(r.Port))
	}
	out, err := json.Marshal(struct {
		Allow []string `json:"allow"`
	}{Allow: entries})
	if err != nil {
		return "", err
	}
	if len(out) > MaxPayloadBytes {
		return "", fmt.Errorf("allow list is %d bytes, the run hook payload limit is %d", len(out), MaxPayloadBytes)
	}
	return string(out), nil
}
