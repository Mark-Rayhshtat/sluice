// Package agent opens tunnels to the sluice-agent running in a Lambda MicroVM.
// One WebSocket is opened per CONNECT, as in variant B of the design.
package agent

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Client knows how to reach one MicroVM endpoint.
type Client struct {
	// BaseURL is the wss:// endpoint of the MicroVM, for example
	// wss://<endpoint>/ws (the path is set here, query is added per call).
	BaseURL string
	// Token is the X-aws-proxy-auth JWE from create-microvm-auth-token.
	// It is sent only as a WebSocket subprotocol, never in a URL or log line.
	// Set it before first use; replace it later only with SetToken.
	Token string
	// Port is the MicroVM port the agent listens on (8080 for sluice-agent).
	Port int
	// DialTimeout bounds the WebSocket handshake. Zero means 30s.
	DialTimeout time.Duration

	mu sync.RWMutex // guards Token after first use
}

// SetToken replaces the token for new tunnels. Open tunnels are not affected.
func (c *Client) SetToken(t string) {
	c.mu.Lock()
	c.Token = t
	c.mu.Unlock()
}

func (c *Client) token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Token
}

// Tunnel opens a WebSocket to the agent asking it to dial host:port, and
// returns the WebSocket as a net.Conn.
func (c *Client) Tunnel(ctx context.Context, host string, port int) (net.Conn, error) {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("agent url: %w", err)
	}
	q := u.Query()
	q.Set("target", net.JoinHostPort(host, fmt.Sprint(port)))
	u.RawQuery = q.Encode()

	timeout := c.DialTimeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ws, resp, err := websocket.Dial(dctx, u.String(), &websocket.DialOptions{
		Subprotocols: []string{
			"lambda-microvms",
			"lambda-microvms.authentication." + c.token(),
			fmt.Sprintf("lambda-microvms.port.%d", c.Port),
		},
	})
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("agent handshake: HTTP %d: %w", resp.StatusCode, err)
		}
		return nil, fmt.Errorf("agent handshake: %w", err)
	}
	// Tunnels carry arbitrary bytes; the default 32 KiB read limit is too small.
	ws.SetReadLimit(1 << 20)
	return websocket.NetConn(ctx, ws, websocket.MessageBinary), nil
}
