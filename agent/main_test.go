package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// newWSServer serves wsHandler on /ws with the given allowlist.
func newWSServer(t *testing.T, allow *allowList) *httptest.Server {
	t.Helper()
	store := &policyStore{}
	if allow != nil {
		store.set(allow)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", wsHandler(store))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func wsURL(srv *httptest.Server, query string) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws" + query
}

func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func mustAllow(t *testing.T, s string) *allowList {
	t.Helper()
	al, err := parseAllow(s)
	if err != nil {
		t.Fatalf("parseAllow(%q): %v", s, err)
	}
	return al
}

func TestParseAllow(t *testing.T) {
	al := mustAllow(t, " a:1 , ,b:2,")
	if al.Len() != 2 || !al.names["a:1"] || !al.names["b:2"] {
		t.Fatalf("names = %v, want {a:1, b:2}", al.names)
	}
	if n := mustAllow(t, "").Len(); n != 0 {
		t.Fatalf("empty allowlist has %d entries, want 0", n)
	}
	if _, err := parseAllow("10.0.0.0/8"); err == nil {
		t.Fatal("cidr without :port accepted")
	}
	if _, err := parseAllow("10.0.0.0/99:443"); err == nil {
		t.Fatal("bad cidr accepted")
	}
}

func TestEchoRoundTrip(t *testing.T) {
	srv := newWSServer(t, mustAllow(t, ""))
	c := dial(t, wsURL(srv, ""))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := c.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, got, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("echo = %q, want %q", got, "hello")
	}
}

// startTCPEcho starts a plain TCP echo server and returns its host:port.
func startTCPEcho(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestTunnelAllowedTarget(t *testing.T) {
	target := startTCPEcho(t)
	srv := newWSServer(t, mustAllow(t, target))
	c := dial(t, wsURL(srv, "?target="+target))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	payload := []byte("bytes through the tunnel")

	// NetConn is a byte stream over the WebSocket: write and read raw bytes.
	ws := websocket.NetConn(ctx, c, websocket.MessageBinary)
	if _, err := ws.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(ws, buf); err != nil {
		t.Fatalf("read via tunnel: %v", err)
	}
	if string(buf) != string(payload) {
		t.Fatalf("tunnel returned %q, want %q", buf, payload)
	}
}

func TestTunnelRefusedTarget(t *testing.T) {
	target := startTCPEcho(t)
	// The target is reachable, but it is not in the allowlist.
	srv := newWSServer(t, mustAllow(t, ""))
	c := dial(t, wsURL(srv, "?target="+target))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, _, err := c.Read(ctx)
	if err == nil {
		t.Fatal("read succeeded for a target outside the allowlist")
	}
	if code := websocket.CloseStatus(err); code != websocket.StatusPolicyViolation {
		t.Fatalf("close status = %v, want StatusPolicyViolation (%v)", code, err)
	}
}

func TestTunnelCIDRTarget(t *testing.T) {
	// The echo listener is on 127.0.0.1; a 127.0.0.0/8 rule covers it.
	target := startTCPEcho(t)
	_, port, _ := net.SplitHostPort(target)
	srv := newWSServer(t, mustAllow(t, "127.0.0.0/8:"+port))
	c := dial(t, wsURL(srv, "?target="+target))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws := websocket.NetConn(ctx, c, websocket.MessageBinary)
	if _, err := ws.Write([]byte("cidr")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(ws, buf); err != nil || string(buf) != "cidr" {
		t.Fatalf("read via CIDR tunnel: %q, %v", buf, err)
	}
}
