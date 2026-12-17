package main

import (
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"sluice/cli/socks5"
)

// pipeConnector allows exactly one destination and hands out one pipe end.
type pipeConnector struct {
	allowed string
	up      net.Conn
}

func (p *pipeConnector) Connect(host string, port int) (net.Conn, error) {
	if net.JoinHostPort(host, strconv.Itoa(port)) != p.allowed {
		return nil, socks5.ErrNotAllowed
	}
	return p.up, nil
}

func TestParseForward(t *testing.T) {
	f, err := parseForward("127.0.0.1:25432=rds.example:5432")
	if err != nil || f.listen != "127.0.0.1:25432" || f.host != "rds.example" || f.port != 5432 {
		t.Fatalf("valid spec: %+v, %v", f, err)
	}
	for _, bad := range []string{
		"127.0.0.1:25432",                // no target
		"0.0.0.0:25432=rds.example:5432", // not loopback
		"127.0.0.1:x=rds.example:5432",   // bad listen port
		"127.0.0.1:1=rds.example",        // target without port
	} {
		if _, err := parseForward(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestForwardAllowedRelays(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	upClient, upServer := net.Pipe()
	defer upServer.Close()
	go func() { // echo upstream
		buf := make([]byte, 4)
		if _, err := io.ReadFull(upServer, buf); err == nil {
			_, _ = upServer.Write(buf)
		}
	}()
	c := &pipeConnector{allowed: "db.example:5432", up: upClient}
	go func() { _ = serveForward(ln, c, "db.example", 5432, func(string, ...any) {}) }()

	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
		t.Fatalf("relay = %q, %v", got, err)
	}
}

func TestForwardRefusedClosesClient(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	c := &pipeConnector{allowed: "db.example:5432"}
	go func() { _ = serveForward(ln, c, "other.example", 5432, func(string, ...any) {}) }()

	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := conn.Read(make([]byte, 1))
	if n != 0 || err == nil {
		t.Fatalf("refused forward: read %d bytes, err %v; want closed connection", n, err)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("refused forward left the connection open (timeout)")
	}
}
