package httpproxy

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeConnector hands out connections to a local upstream listener for the
// allowed target, ErrNotAllowed for "refused.example", and a dial error for
// anything else.
type fakeConnector struct {
	allowed  string
	upstream string // address of the local upstream
	got      chan string
}

func (f *fakeConnector) Connect(host string, port int) (net.Conn, error) {
	t := net.JoinHostPort(host, strconv.Itoa(port))
	if f.got != nil {
		f.got <- t
	}
	switch {
	case t == f.allowed:
		return net.Dial("tcp", f.upstream)
	case host == "refused.example":
		return nil, ErrNotAllowed
	default:
		return nil, errors.New("dial failed")
	}
}

// listen starts a test server on a loopback port and returns its address.
func listen(t *testing.T, serve func(net.Conn)) string {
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
			go serve(c)
		}
	}()
	return ln.Addr().String()
}

func echo(c net.Conn) {
	defer c.Close()
	_, _ = io.Copy(c, c)
}

func proxyFor(t *testing.T, fc *fakeConnector) string {
	s := &Server{Connector: fc, Logf: func(string, ...any) {}}
	return listen(t, s.ServeConn)
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	t.Cleanup(func() { c.Close() })
	return c
}

func TestConnectRelaysIncludingEarlyBytes(t *testing.T) {
	up := listen(t, echo)
	px := proxyFor(t, &fakeConnector{allowed: "db.example:5432", upstream: up})
	c := dial(t, px)
	// The client sends data right after the request head, before the 200,
	// as TLS clients may do.
	if _, err := io.WriteString(c, "CONNECT db.example:5432 HTTP/1.1\r\nHost: db.example:5432\r\n\r\nping"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT response %v, err %v", resp, err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "ping" {
		t.Fatalf("relay = %q, %v", got, err)
	}
}

func connectStatus(t *testing.T, px, target string) int {
	t.Helper()
	c := dial(t, px)
	if _, err := io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}

func TestConnectErrors(t *testing.T) {
	px := proxyFor(t, &fakeConnector{allowed: "db.example:5432", upstream: "127.0.0.1:1"})
	for target, want := range map[string]int{
		"refused.example:443": http.StatusForbidden,
		"broken.example:443":  http.StatusBadGateway,
		"no-port.example":     http.StatusBadRequest,
	} {
		if got := connectStatus(t, px, target); got != want {
			t.Errorf("CONNECT %s = %d, want %d", target, got, want)
		}
	}
}

func TestPlainHTTPIsForwardedInOriginForm(t *testing.T) {
	seen := make(chan *http.Request, 1)
	up := listen(t, func(c net.Conn) {
		defer c.Close()
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		seen <- req
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello")
	})
	got := make(chan string, 1)
	px := proxyFor(t, &fakeConnector{allowed: "web.example:80", upstream: up, got: got})
	c := dial(t, px)
	_, _ = io.WriteString(c, "GET http://web.example/path?q=1 HTTP/1.1\r\nHost: web.example\r\n"+
		"Proxy-Connection: keep-alive\r\nProxy-Authorization: Basic eDp5\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "hello" {
		t.Fatalf("response %d %q", resp.StatusCode, body)
	}
	if target := <-got; target != "web.example:80" {
		t.Errorf("connected to %s, want default port 80", target)
	}
	req := <-seen
	if req.RequestURI != "/path?q=1" {
		t.Errorf("upstream request URI %q, want origin form", req.RequestURI)
	}
	if req.Header.Get("Proxy-Connection") != "" || req.Header.Get("Proxy-Authorization") != "" {
		t.Errorf("proxy headers sent upstream: %v", req.Header)
	}
}

func TestAbsoluteHTTPSIsRefused(t *testing.T) {
	px := proxyFor(t, &fakeConnector{})
	c := dial(t, px)
	_, _ = io.WriteString(c, "GET https://web.example/ HTTP/1.1\r\nHost: web.example\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "CONNECT") {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
}

func TestSplitHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"a.example:443": "a.example 443",
		"a.example":     "a.example 80",
		"[::1]:8080":    "::1 8080",
		"[::1]":         "::1 80",
	} {
		h, p, err := splitHostPort(in, 80)
		if err != nil || h+" "+strconv.Itoa(p) != want {
			t.Errorf("%s -> %s %d %v, want %s", in, h, p, err, want)
		}
	}
	if _, _, err := splitHostPort("a.example:0", 80); err == nil {
		t.Error("port 0 accepted")
	}
}
