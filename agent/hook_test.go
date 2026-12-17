package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func runRequest(body, remote string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, runPath, strings.NewReader(body))
	req.RemoteAddr = remote
	return req
}

const goodRunBody = `{"microvmId":"microvm-test","runHookPayload":"{\"allow\":[\"api.example:443\",\"*.eks.example:443\",\"10.20.0.0/16:443\"]}"}`

func TestRunLoadsPolicyOnce(t *testing.T) {
	store := &policyStore{}
	h := runHandler(store)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, runRequest(goodRunBody, "127.0.0.1:5555"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first /run: status %d, body %q", rec.Code, rec.Body.String())
	}
	if store.get() == nil || store.get().Len() != 3 {
		t.Fatalf("policy not loaded with 3 entries")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, runRequest(goodRunBody, "127.0.0.1:5555"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("second /run: status %d, want 409", rec.Code)
	}
}

func TestRunRejectsRemoteAndProxyRequests(t *testing.T) {
	store := &policyStore{}
	h := runHandler(store)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, runRequest(goodRunBody, "203.0.113.9:4444"))
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-loopback: status %d, want 403", rec.Code)
	}

	req := runRequest(goodRunBody, "127.0.0.1:5555")
	req.Header.Set("X-Aws-Proxy-Auth", "token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("proxy header present: status %d, want 403", rec.Code)
	}

	if store.get() != nil {
		t.Fatal("a rejected request loaded a policy")
	}
}

func TestRunRejectsBadPayload(t *testing.T) {
	cases := map[string]string{
		"no payload":    `{"microvmId":"m"}`,
		"not json":      `{"microvmId":"m","runHookPayload":"nope"}`,
		"bad cidr":      `{"microvmId":"m","runHookPayload":"{\"allow\":[\"10.0.0.0/99:443\"]}"}`,
		"missing port":  `{"microvmId":"m","runHookPayload":"{\"allow\":[\"api.example\"]}"}`,
		"method is GET": "",
	}
	for name, body := range cases {
		store := &policyStore{}
		rec := httptest.NewRecorder()
		if name == "method is GET" {
			req := httptest.NewRequest(http.MethodGet, runPath, nil)
			req.RemoteAddr = "127.0.0.1:5555"
			runHandler(store).ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s: status %d, want 405", name, rec.Code)
			}
			continue
		}
		runHandler(store).ServeHTTP(rec, runRequest(body, "127.0.0.1:5555"))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
		if store.get() != nil {
			t.Errorf("%s: policy loaded from a bad request", name)
		}
	}
}

func TestTunnelRefusedBeforePolicyLoaded(t *testing.T) {
	target := startTCPEcho(t)
	srv := newWSServer(t, nil)
	c := dial(t, wsURL(srv, "?target="+target))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, err := c.Read(ctx)
	if err == nil {
		t.Fatal("tunnel opened before any policy was loaded")
	}
	if code := websocket.CloseStatus(err); code != websocket.StatusPolicyViolation {
		t.Fatalf("close status = %v, want StatusPolicyViolation (%v)", code, err)
	}
}
