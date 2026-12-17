package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"sluice/cli/httpproxy"
	"sluice/cli/policy"
	"sluice/cli/socks5"
)

// echoServer listens on loopback, echoes what it reads, and returns its port.
func echoServer(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// testGate has the given allow list and no agent: a test that reaches the
// tunnel path fails, so every test here exercises direct or refuse.
func testGate(t *testing.T, yaml string, resolve map[string][]string) *gate {
	t.Helper()
	pol, err := policy.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	pol.Resolve = func(_ context.Context, host string) ([]net.IP, error) {
		var ips []net.IP
		for _, s := range resolve[host] {
			ips = append(ips, net.ParseIP(s))
		}
		if len(ips) == 0 {
			return nil, errors.New("no such host")
		}
		return ips, nil
	}
	g := newGate(pol, nil, false)
	g.logf = func(string, ...any) {}
	return g
}

const cidrOnly = "allow:\n  - cidr: 10.0.0.0/16\n"

func TestGateUnlistedGoesDirectToCheckedAddress(t *testing.T) {
	port := echoServer(t)
	g := testGate(t, cidrOnly, map[string][]string{"local.example": {"127.0.0.1"}})
	var dialled []string
	g.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialled = append(dialled, addr)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	c, err := g.Connect("local.example", port)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if want := "127.0.0.1:" + strconv.Itoa(port); len(dialled) != 1 || dialled[0] != want {
		t.Errorf("dialled %v, want the checked address %s", dialled, want)
	}
}

func TestGateRefusals(t *testing.T) {
	cases := []struct {
		name, yaml, host string
		forward          bool
	}{
		{"unlisted: deny", cidrOnly + "unlisted: deny\n", "127.0.0.1", false},
		{"partly inside a cidr rule", cidrOnly, "mixed.example", false},
		{"forward never goes direct", cidrOnly, "127.0.0.1", true},
	}
	for _, tc := range cases {
		g := testGate(t, tc.yaml, map[string][]string{"mixed.example": {"10.0.0.5", "127.0.0.1"}})
		g.dial = func(context.Context, string, string) (net.Conn, error) {
			t.Errorf("%s: dialled directly", tc.name)
			return nil, errors.New("no")
		}
		if tc.forward {
			g = g.tunnelOnly()
		}
		_, err := g.Connect(tc.host, 443)
		if !errors.Is(err, socks5.ErrNotAllowed) || !errors.Is(err, httpproxy.ErrNotAllowed) {
			t.Errorf("%s: err = %v, want not allowed for both protocols", tc.name, err)
		}
	}
}

// mixedProxy serves serveMixed with g on a loopback port.
func mixedProxy(t *testing.T, g *gate) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() { _ = serveMixed(ln, g, func(string, ...any) {}) }()
	return ln.Addr().String()
}

func dialProxy(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	t.Cleanup(func() { c.Close() })
	return c
}

func expectEcho(t *testing.T, r io.Reader, w io.Writer) {
	t.Helper()
	if _, err := w.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(r, got); err != nil || string(got) != "ping" {
		t.Fatalf("echo = %q, %v", got, err)
	}
}

func TestOnePortServesSOCKS5AndHTTP(t *testing.T) {
	port := echoServer(t)
	px := mixedProxy(t, testGate(t, cidrOnly, nil))

	// SOCKS5: greeting, then CONNECT 127.0.0.1:port.
	c := dialProxy(t, px)
	_, _ = c.Write([]byte{5, 1, 0})
	greet := make([]byte, 2)
	if _, err := io.ReadFull(c, greet); err != nil || greet[1] != 0 {
		t.Fatalf("socks greeting %v, %v", greet, err)
	}
	_, _ = c.Write([]byte{5, 1, 0, 1, 127, 0, 0, 1, byte(port >> 8), byte(port)})
	reply := make([]byte, 10)
	if _, err := io.ReadFull(c, reply); err != nil || reply[1] != 0 {
		t.Fatalf("socks reply %v, %v", reply, err)
	}
	expectEcho(t, c, c)

	// HTTP CONNECT on the same port.
	h := dialProxy(t, px)
	target := "127.0.0.1:" + strconv.Itoa(port)
	_, _ = io.WriteString(h, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	br := bufio.NewReader(h)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v, %v", resp, err)
	}
	expectEcho(t, br, h)
}

func TestOnePortRefusesWith403(t *testing.T) {
	px := mixedProxy(t, testGate(t, cidrOnly+"unlisted: deny\n", nil))
	h := dialProxy(t, px)
	_, _ = io.WriteString(h, "CONNECT 127.0.0.1:9 HTTP/1.1\r\nHost: 127.0.0.1:9\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(h), nil)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("CONNECT refused: %v, %v; want 403", resp, err)
	}
}

func TestGateLogsDirectOnlyWhenVerbose(t *testing.T) {
	port := echoServer(t)
	for _, verbose := range []bool{false, true} {
		g := testGate(t, cidrOnly, nil)
		g.verbose = verbose
		var lines []string
		g.logf = func(f string, a ...any) { lines = append(lines, f) }
		c, err := g.Connect("127.0.0.1", port)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if logged := len(lines) > 0; logged != verbose {
			t.Errorf("verbose=%v: log lines %q", verbose, lines)
		}
	}
}
