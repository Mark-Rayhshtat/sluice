// Package socks5 implements the server side of SOCKS5 (RFC 1928) for the
// CONNECT command with no authentication. It is deliberately small: the only
// client is the local machine, and every connection is decided by a Connector.
package socks5

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"time"
)

// ErrNotAllowed is returned by a Connector when the policy refuses a target.
var ErrNotAllowed = errors.New("destination not allowed by sluice.yaml")

// Connector opens the upstream connection for a CONNECT request.
type Connector interface {
	Connect(host string, port int) (net.Conn, error)
}

// Server accepts SOCKS5 clients on a listener.
type Server struct {
	Connector Connector
	Logf      func(format string, args ...any)
	// HandshakeTimeout bounds the greeting and request. Zero means 10s.
	HandshakeTimeout time.Duration
}

// Reply codes from RFC 1928.
const (
	repSucceeded        = 0x00
	repGeneralFailure   = 0x01
	repNotAllowed       = 0x02
	repCmdNotSupported  = 0x07
	repAddrNotSupported = 0x08
)

// Serve accepts connections until the listener is closed.
func (s *Server) Serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.ServeConn(c)
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// ServeConn serves one client connection and closes it. Serve calls it for
// every accepted connection; a listener that serves several protocols calls
// it directly.
func (s *Server) ServeConn(c net.Conn) {
	defer c.Close()
	timeout := s.HandshakeTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	_ = c.SetDeadline(time.Now().Add(timeout))

	host, port, err := s.handshake(c)
	if err != nil {
		s.logf("socks5: handshake from %s failed: %v", c.RemoteAddr(), err)
		return
	}
	_ = c.SetDeadline(time.Time{})

	up, err := s.Connector.Connect(host, port)
	if err != nil {
		rep := repGeneralFailure
		switch {
		case errors.Is(err, ErrNotAllowed):
			rep = repNotAllowed
		}
		_ = writeReply(c, rep)
		s.logf("socks5: CONNECT %s:%d failed: %v", host, port, err)
		return
	}
	defer up.Close()

	if err := writeReply(c, repSucceeded); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, c); closeWrite(up); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); closeWrite(c); done <- struct{}{} }()
	<-done
	<-done
}

// handshake runs the greeting and reads the CONNECT request. It writes an
// error reply itself for requests it cannot serve, and returns an error for
// protocol violations.
func (s *Server) handshake(c net.Conn) (string, int, error) {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil {
		return "", 0, err
	}
	if hdr[0] != 5 {
		return "", 0, fmt.Errorf("version %d not supported", hdr[0])
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return "", 0, err
	}
	noAuth := false
	for _, m := range methods {
		if m == 0x00 {
			noAuth = true
		}
	}
	if !noAuth {
		_, _ = c.Write([]byte{5, 0xff})
		return "", 0, errors.New("no acceptable auth method")
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return "", 0, err
	}

	req := make([]byte, 4)
	if _, err := io.ReadFull(c, req); err != nil {
		return "", 0, err
	}
	if req[0] != 5 {
		return "", 0, fmt.Errorf("request version %d", req[0])
	}
	if req[1] != 0x01 {
		_ = writeReply(c, repCmdNotSupported)
		return "", 0, fmt.Errorf("command %d not supported", req[1])
	}

	var host string
	switch req[3] {
	case 0x01: // IPv4
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	case 0x04: // IPv6
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	case 0x03: // domain name
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return "", 0, err
		}
		b := make([]byte, l[0])
		if _, err := io.ReadFull(c, b); err != nil {
			return "", 0, err
		}
		host = string(b)
	default:
		_ = writeReply(c, repAddrNotSupported)
		return "", 0, fmt.Errorf("address type %d not supported", req[3])
	}

	pb := make([]byte, 2)
	if _, err := io.ReadFull(c, pb); err != nil {
		return "", 0, err
	}
	port := int(pb[0])<<8 | int(pb[1])
	if host == "" {
		return "", 0, errors.New("empty host")
	}
	return host, port, nil
}

func writeReply(c net.Conn, rep int) error {
	_, err := c.Write([]byte{5, byte(rep), 0, 1, 0, 0, 0, 0, 0, 0})
	return err
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}
