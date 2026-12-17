// Package httpproxy implements the server side of an HTTP proxy for local
// clients: CONNECT host:port (HTTPS and any other TCP) and plain HTTP
// requests in absolute form (GET http://host/path). Every upstream
// connection is opened by a Connector, which applies the allow list.
//
// Tools that cannot speak SOCKS5 (the AWS CLI among them) work with
// HTTPS_PROXY=http://127.0.0.1:1080.
package httpproxy

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrNotAllowed is returned by a Connector when the allow list refuses a
// target. The client gets 403 Forbidden.
var ErrNotAllowed = errors.New("destination not allowed by sluice.yaml")

// Connector opens the upstream connection for a request.
type Connector interface {
	Connect(host string, port int) (net.Conn, error)
}

// Server serves HTTP proxy clients.
type Server struct {
	Connector Connector
	Logf      func(format string, args ...any)
	// HeaderTimeout bounds reading the request head. Zero means 10s.
	HeaderTimeout time.Duration
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// ServeConn serves one client connection and closes it. A plain HTTP request
// is sent upstream with "Connection: close", so each connection carries one
// request; clients open a new connection for the next one.
func (s *Server) ServeConn(c net.Conn) {
	defer c.Close()
	timeout := s.HeaderTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	_ = c.SetDeadline(time.Now().Add(timeout))
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			s.logf("http proxy: bad request from %s: %v", c.RemoteAddr(), err)
			writeStatus(c, http.StatusBadRequest, "bad request")
		}
		return
	}
	_ = c.SetDeadline(time.Time{})

	if req.Method == http.MethodConnect {
		s.connect(c, br, req)
		return
	}
	s.forward(c, req)
}

// connect serves CONNECT host:port: after "200 Connection established" the
// connection carries raw bytes both ways.
func (s *Server) connect(c net.Conn, br *bufio.Reader, req *http.Request) {
	host, port, err := splitHostPort(req.RequestURI, 0)
	if err != nil {
		writeStatus(c, http.StatusBadRequest, err.Error())
		return
	}
	up, ok := s.dial(c, host, port)
	if !ok {
		return
	}
	defer up.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	// br may already hold bytes the client sent right after the request
	// head (a TLS ClientHello, for example), so read the client through it.
	pipe(c, br, up)
}

// forward serves a plain HTTP request in absolute form by sending it, in
// origin form, over a new upstream connection. The request body is read
// from the client as it is sent.
func (s *Server) forward(c net.Conn, req *http.Request) {
	if req.URL == nil || req.URL.Host == "" {
		writeStatus(c, http.StatusBadRequest, "not a proxy request: the URL has no host")
		return
	}
	if req.URL.Scheme != "http" {
		writeStatus(c, http.StatusBadRequest, "only http:// URLs are proxied this way; use CONNECT for https")
		return
	}
	host, port, err := splitHostPort(req.URL.Host, 80)
	if err != nil {
		writeStatus(c, http.StatusBadRequest, err.Error())
		return
	}
	up, ok := s.dial(c, host, port)
	if !ok {
		return
	}
	defer up.Close()

	// Proxy headers are for this hop only.
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authorization")
	req.Close = true // one request per connection
	req.RequestURI = ""
	if err := req.Write(up); err != nil {
		s.logf("http proxy: send to %s: %v", req.URL.Host, err)
		return
	}
	// The response goes back unchanged; the server closes after it because
	// the request said Connection: close.
	_, _ = io.Copy(c, up)
}

// dial opens the upstream connection and answers the client itself when that
// fails. It reports whether the caller may continue.
func (s *Server) dial(c net.Conn, host string, port int) (net.Conn, bool) {
	up, err := s.Connector.Connect(host, port)
	if err == nil {
		return up, true
	}
	if errors.Is(err, ErrNotAllowed) {
		writeStatus(c, http.StatusForbidden, err.Error())
	} else {
		writeStatus(c, http.StatusBadGateway, err.Error())
	}
	s.logf("http proxy: %s failed: %v", net.JoinHostPort(host, strconv.Itoa(port)), err)
	return nil, false
}

// splitHostPort parses "host:port", or a bare host when defPort is not 0.
// IPv6 literals come in brackets.
func splitHostPort(hostport string, defPort int) (string, int, error) {
	host, portStr, err := net.SplitHostPort(hostport)
	if err != nil {
		if defPort == 0 {
			return "", 0, fmt.Errorf("target %q: want host:port", hostport)
		}
		host = strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
		portStr = strconv.Itoa(defPort)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("target %q: bad port", hostport)
	}
	if host == "" {
		return "", 0, fmt.Errorf("target %q: empty host", hostport)
	}
	return host, port, nil
}

func writeStatus(c net.Conn, code int, msg string) {
	body := msg + "\n"
	fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		code, http.StatusText(code), len(body), body)
}

// pipe copies the client (read through r) to up, and up to the client, until
// both directions end.
func pipe(client net.Conn, r io.Reader, up net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, r); closeWrite(up); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, up); closeWrite(client); done <- struct{}{} }()
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}
