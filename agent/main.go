// sluice-agent: runs inside a Lambda MicroVM.
//
// M1 step 2, variant B: one WebSocket per TCP connection, no multiplexer.
//
//	/ws                  echo mode: every message is sent back unchanged.
//	                     Used to check the WebSocket path end to end.
//	/ws?target=HOST:PORT tunnel mode: the agent dials HOST:PORT over TCP and
//	                     copies bytes both ways. Only targets listed in
//	                     the session allow list are dialed. Until /run has
//	                     loaded a list, no target is dialed.
//
// The allow list comes per session, in the /run hook payload (hook.go). It is
// not part of the image, so changing the list does not need a new image.
// For CIDR entries the agent dials the IP it checked. See allow.go.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultPort = "8080"
	readyPath   = "/aws/lambda-microvms/runtime/v1/ready"
	validatePth = "/aws/lambda-microvms/runtime/v1/validate"
	version     = "0.1.0"

	dialTimeout = 10 * time.Second
)

func main() {
	port := os.Getenv("SLUICE_PORT")
	if port == "" {
		port = defaultPort
	}

	store := &policyStore{}
	log.Printf("waiting for session policy on %s", runPath)

	mux := http.NewServeMux()

	// Lifecycle hooks used by the MicroVM build (see image build hooks).
	mux.HandleFunc(readyPath, ok)
	mux.HandleFunc(validatePth, ok)

	mux.HandleFunc("/healthz", ok)
	mux.HandleFunc("/version", versionHandler)
	mux.HandleFunc(runPath, runHandler(store))
	mux.HandleFunc("/ws", wsHandler(store))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintln(w, "sluice-agent m1")
	})

	addr := ":" + port
	log.Printf("sluice-agent listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func ok(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	fmt.Fprintln(w, "ok")
}

func versionHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	fmt.Fprintln(w, version)
}

// wsHandler upgrades the request to a WebSocket and either echoes it or
// tunnels it to an allowlisted target.
func wsHandler(store *policyStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Accept writes the HTTP error itself if the upgrade fails.
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			log.Printf("websocket accept: %v", err)
			return
		}
		defer c.CloseNow()

		target := r.URL.Query().Get("target")
		if target == "" {
			echo(r.Context(), c)
			c.Close(websocket.StatusNormalClosure, "")
			return
		}

		al := store.get()
		if al == nil {
			log.Printf("refused target %q: no session policy loaded", target)
			c.Close(websocket.StatusPolicyViolation, "no session policy")
			return
		}
		dial, ok, reason := al.dialAddr(r.Context(), target)
		if !ok {
			log.Printf("refused target %q: %s", target, reason)
			c.Close(websocket.StatusPolicyViolation, "target not allowed")
			return
		}

		if err := tunnel(r.Context(), c, dial); err != nil {
			log.Printf("tunnel to %s (%s): %v", target, dial, err)
		}
		c.Close(websocket.StatusNormalClosure, "")
	}
}

// echo sends every message back to the client until the connection ends.
func echo(ctx context.Context, c *websocket.Conn) {
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		if err := c.Write(ctx, typ, data); err != nil {
			return
		}
	}
}

// tunnel copies bytes between the WebSocket and a TCP connection to target.
// When either side ends, both are closed.
func tunnel(ctx context.Context, c *websocket.Conn, target string) error {
	dialer := net.Dialer{Timeout: dialTimeout}
	tcp, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return err
	}
	defer tcp.Close()

	ws := websocket.NetConn(ctx, c, websocket.MessageBinary)
	defer ws.Close()

	done := make(chan error, 2)
	go func() {
		_, err := io.Copy(tcp, ws)
		done <- err
	}()
	go func() {
		_, err := io.Copy(ws, tcp)
		done <- err
	}()

	// The first finished direction ends the tunnel. The deferred Close calls
	// unblock the other copy, and its result goes to the buffered channel.
	return <-done
}
