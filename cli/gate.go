package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"time"

	"sluice/cli/agent"
	"sluice/cli/httpproxy"
	"sluice/cli/policy"
	"sluice/cli/socks5"
)

// notAllowed is what gate returns for a refused target. errors.Is matches it
// with the sentinel of both protocol packages, so SOCKS5 answers "not
// allowed" and the HTTP proxy answers 403.
type notAllowed struct{}

func (notAllowed) Error() string { return socks5.ErrNotAllowed.Error() }

func (notAllowed) Is(target error) bool {
	return target == socks5.ErrNotAllowed || target == httpproxy.ErrNotAllowed
}

var errNotAllowed error = notAllowed{}

// gate is the Connector of the SOCKS5 and HTTP proxies and of the forwards.
// It checks each target against the allow list:
//   - allowed: a tunnel through the agent in the MicroVM;
//   - not allowed, policy unlisted: direct (and direct is true): a plain TCP
//     connection from this computer; it never enters the tunnel;
//   - otherwise: refused, and nothing leaves the laptop.
type gate struct {
	pol   *policy.Policy
	agent *agent.Client
	logf  func(string, ...any)
	// direct enables the direct path for unlisted targets. Forwards use a
	// gate without it: a forward exists to reach a target through the tunnel.
	direct bool
	// dial opens a direct connection; nil means net.Dialer with a 10s timeout.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// verbose logs every direct connection. Without it only failed direct
	// connections are logged: tools such as terraform open dozens of them.
	verbose bool
}

// newGate returns the gate for the proxies, with the direct path set from
// the policy. verbose also logs successful direct connections.
func newGate(pol *policy.Policy, a *agent.Client, verbose bool) *gate {
	return &gate{pol: pol, agent: a, logf: logPrintf, direct: pol.Unlisted != policy.UnlistedDeny, verbose: verbose}
}

// tunnelOnly returns a copy of g without the direct path, for forwards.
func (g *gate) tunnelOnly() *gate {
	c := *g
	c.direct = false
	return &c
}

func (g *gate) Connect(host string, port int) (net.Conn, error) {
	ctx := context.Background()
	d := g.pol.Check(ctx, host, port)
	target := net.JoinHostPort(host, strconv.Itoa(port))
	if !d.Allowed {
		if !g.direct || d.Partial {
			g.logf("refused %s: %s", target, d.Reason)
			return nil, errNotAllowed
		}
		return g.connectDirect(ctx, host, port, d)
	}
	g.logf("tunnel %s: %s", target, d.Reason)
	// When the decision was made on resolved addresses, send the checked IP
	// so the agent dials exactly what was checked here.
	dialHost := host
	if len(d.IPs) > 0 {
		dialHost = d.IPs[0].String()
	}
	conn, err := g.agent.Tunnel(ctx, dialHost, port)
	if err != nil {
		return nil, fmt.Errorf("tunnel %s: %w", target, err)
	}
	return conn, nil
}

// connectDirect connects an unlisted target from this computer. When the
// policy already resolved the name, the checked addresses are dialled (all
// of them were outside every CIDR rule), so a second lookup cannot pick a
// different address.
func (g *gate) connectDirect(ctx context.Context, host string, port int, d policy.Decision) (net.Conn, error) {
	target := net.JoinHostPort(host, strconv.Itoa(port))
	dial := g.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	addrs := []string{target}
	if len(d.IPs) > 0 {
		addrs = addrs[:0]
		for _, ip := range d.IPs {
			addrs = append(addrs, net.JoinHostPort(ip.String(), strconv.Itoa(port)))
		}
	}
	var lastErr error
	for _, a := range addrs {
		conn, err := dial(ctx, "tcp", a)
		if err == nil {
			if g.verbose {
				g.logf("direct %s (not in the allow list)", target)
			}
			return conn, nil
		}
		lastErr = err
	}
	g.logf("direct %s failed: %v", target, lastErr)
	return nil, fmt.Errorf("direct %s (not in the allow list): %w", target, lastErr)
}

func logPrintf(format string, args ...any) { log.Printf(format, args...) }
