package main

import (
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"sluice/cli/socks5"
)

// forwardSpec is one -forward flag: LISTEN=HOST:PORT. A local client connects
// to LISTEN (always a loopback address) and the CLI tunnels the connection to
// HOST:PORT through the same allow list as SOCKS. Tools that cannot use SOCKS,
// such as psql, use this form.
type forwardSpec struct {
	listen string
	host   string
	port   int
}

func parseForward(s string) (forwardSpec, error) {
	i := strings.Index(s, "=")
	if i < 0 {
		return forwardSpec{}, fmt.Errorf("-forward %q: want LISTEN=HOST:PORT", s)
	}
	listen, target := s[:i], s[i+1:]
	lh, lp, err := net.SplitHostPort(listen)
	if err != nil {
		return forwardSpec{}, fmt.Errorf("-forward %q: listen address: %w", s, err)
	}
	if ip := net.ParseIP(lh); lh != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return forwardSpec{}, fmt.Errorf("-forward %q: listen address must be loopback", s)
	}
	if _, err := strconv.Atoi(lp); err != nil {
		return forwardSpec{}, fmt.Errorf("-forward %q: listen port: %w", s, err)
	}
	th, tp, err := net.SplitHostPort(target)
	if err != nil {
		return forwardSpec{}, fmt.Errorf("-forward %q: target: %w", s, err)
	}
	port, err := strconv.Atoi(tp)
	if err != nil || port < 1 || port > 65535 {
		return forwardSpec{}, fmt.Errorf("-forward %q: target port", s)
	}
	return forwardSpec{listen: listen, host: th, port: port}, nil
}

// serveForward accepts local connections and tunnels each one to host:port
// using the connector (the same gate as SOCKS: policy first, then the agent).
func serveForward(ln net.Listener, c socks5.Connector, host string, port int, logf func(string, ...any)) error {
	for {
		client, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer client.Close()
			up, err := c.Connect(host, port)
			if err != nil {
				logf("forward %s -> %s:%d failed: %v", ln.Addr(), host, port, err)
				return
			}
			defer up.Close()
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(up, client); closeWrite(up); done <- struct{}{} }()
			go func() { _, _ = io.Copy(client, up); closeWrite(client); done <- struct{}{} }()
			<-done
			<-done
		}()
	}
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}
