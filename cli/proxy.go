package main

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"time"

	"sluice/cli/httpproxy"
	"sluice/cli/policy"
	"sluice/cli/socks5"
)

// proxy holds the local listeners: the proxy port (SOCKS5 and HTTP on the
// same port) and one per forward.
// They are bound before any AWS call, so a busy port fails at once and
// costs nothing.
type proxy struct {
	listen   string
	socks    net.Listener
	forwards []boundForward
}

type boundForward struct {
	spec forwardSpec
	ln   net.Listener
}

// checkListen validates the SOCKS listen address and warns when it is not
// loopback (other machines could then use the proxy).
func checkListen(listen string) error {
	host, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("-listen: %w", err)
	}
	if _, err := strconv.Atoi(portStr); err != nil {
		return fmt.Errorf("-listen port: %w", err)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		log.Printf("warning: listening on %s, not loopback; other machines can use this proxy", listen)
	}
	return nil
}

// mergeForwards returns the forwards from sluice.yaml followed by the
// -forward flags.
func mergeForwards(pol *policy.Policy, flagForwards []forwardSpec) []forwardSpec {
	all := make([]forwardSpec, 0, len(pol.Forwards)+len(flagForwards))
	for _, f := range pol.Forwards {
		all = append(all, forwardSpec{listen: f.Listen, host: f.Host, port: f.Port})
	}
	return append(all, flagForwards...)
}

// listenProxy binds every listener. If one fails, the ones already bound are
// closed.
func listenProxy(listen string, specs []forwardSpec) (*proxy, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	p := &proxy{listen: listen, socks: ln}
	for _, f := range specs {
		fln, err := net.Listen("tcp", f.listen)
		if err != nil {
			p.close()
			return nil, fmt.Errorf("forward %s: %w", f.listen, err)
		}
		p.forwards = append(p.forwards, boundForward{spec: f, ln: fln})
	}
	return p, nil
}

// logReady prints what the proxy serves.
func (p *proxy) logReady(pol *policy.Policy) {
	unlisted := "connected directly from this computer"
	if pol.Unlisted == policy.UnlistedDeny {
		unlisted = "refused"
	}
	log.Printf("listening on %s (SOCKS5 and HTTP proxy), allow list: %s; unlisted destinations are %s",
		p.listen, pol.Describe(), unlisted)
	for _, f := range p.forwards {
		log.Printf("forward %s -> %s:%d", f.spec.listen, f.spec.host, f.spec.port)
	}
}

// serve runs the forwards in the background and the proxy port in the
// foreground. Forwards always tunnel: they get the gate without the direct
// path. It returns nil once close has been called, or the accept error
// otherwise.
func (p *proxy) serve(g *gate) error {
	fg := g.tunnelOnly()
	for _, f := range p.forwards {
		go func(f boundForward) {
			if err := serveForward(f.ln, fg, f.spec.host, f.spec.port, logPrintf); err != nil && !errors.Is(err, net.ErrClosed) {
				log.Printf("forward %s stopped: %v", f.spec.listen, err)
			}
		}(f)
	}
	err := serveMixed(p.socks, g, logPrintf)
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// serveMixed accepts clients of both proxy protocols on one listener. The
// first byte decides: 5 is the SOCKS5 version, anything else is taken as an
// HTTP request line (CONNECT, GET, ...).
func serveMixed(ln net.Listener, c *gate, logf func(string, ...any)) error {
	socks := &socks5.Server{Connector: c, Logf: logf}
	web := &httpproxy.Server{Connector: c, Logf: logf}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			sc := &sniffConn{Conn: conn, r: bufio.NewReader(conn)}
			_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			first, err := sc.r.Peek(1)
			_ = conn.SetReadDeadline(time.Time{})
			if err != nil {
				conn.Close()
				return
			}
			if first[0] == 5 {
				socks.ServeConn(sc)
				return
			}
			web.ServeConn(sc)
		}()
	}
}

// sniffConn is a connection whose first bytes were peeked: reads go through
// the buffer that holds them.
type sniffConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *sniffConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// CloseWrite half-closes the underlying TCP connection, so the copy loops of
// both protocols can signal end of stream.
func (c *sniffConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}

// close stops accepting new connections. Connections already open keep
// running until either side closes them.
func (p *proxy) close() {
	p.socks.Close()
	for _, f := range p.forwards {
		f.ln.Close()
	}
}
