package socks5

import (
	"bufio"
	"io"
	"net"
	"testing"
	"time"
)

type fakeConnector struct {
	allowed  string // host that is allowed
	upstream net.Conn
}

func (f *fakeConnector) Connect(host string, port int) (net.Conn, error) {
	if host != f.allowed {
		return nil, ErrNotAllowed
	}
	return f.upstream, nil
}

// startServer runs the SOCKS server on a loopback listener and returns its address.
func startServer(t *testing.T, c Connector) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	srv := &Server{Connector: c, Logf: func(string, ...any) {}}
	go srv.Serve(ln)
	return ln.Addr().String()
}

// connectDomain performs the SOCKS5 greeting and a CONNECT to host:port,
// and returns the reply code.
func connectDomain(t *testing.T, conn net.Conn, host string, port int) byte {
	t.Helper()
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal(err)
	}
	sel := make([]byte, 2)
	if _, err := io.ReadFull(conn, sel); err != nil {
		t.Fatal(err)
	}
	if sel[1] != 0 {
		t.Fatalf("method %d, want 0", sel[1])
	}
	req := []byte{5, 1, 0, 3, byte(len(host))}
	req = append(req, host...)
	req = append(req, byte(port>>8), byte(port))
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	rep := make([]byte, 10)
	if _, err := io.ReadFull(conn, rep); err != nil {
		t.Fatal(err)
	}
	return rep[1]
}

func TestRefusedTargetGetsNotAllowedReply(t *testing.T) {
	addr := startServer(t, &fakeConnector{allowed: "ok.example"})
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if rep := connectDomain(t, conn, "bad.example", 443); rep != 0x02 {
		t.Errorf("reply = %#x, want 0x02 (not allowed)", rep)
	}
}

func TestAllowedTargetIsRelayed(t *testing.T) {
	up1, up2 := net.Pipe()
	defer up2.Close()
	go func() { // echo upstream
		buf := make([]byte, 4)
		if _, err := io.ReadFull(up2, buf); err == nil {
			up2.Write(buf)
		}
	}()

	addr := startServer(t, &fakeConnector{allowed: "ok.example", upstream: up1})
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if rep := connectDomain(t, conn, "ok.example", 443); rep != 0x00 {
		t.Fatalf("reply = %#x, want 0x00", rep)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(bufio.NewReader(conn), got); err != nil {
		t.Fatal(err)
	}
	if string(got) != "ping" {
		t.Errorf("echo = %q, want ping", got)
	}
}

func TestUnsupportedCommandRefused(t *testing.T) {
	addr := startServer(t, &fakeConnector{allowed: "ok.example"})
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte{5, 1, 0})
	io.ReadFull(conn, make([]byte, 2))
	// BIND (0x02) is not supported.
	conn.Write([]byte{5, 2, 0, 1, 127, 0, 0, 1, 0, 80})
	rep := make([]byte, 10)
	if _, err := io.ReadFull(conn, rep); err != nil {
		t.Fatal(err)
	}
	if rep[1] != 0x07 {
		t.Errorf("reply = %#x, want 0x07", rep[1])
	}
}
