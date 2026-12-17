package main

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
)

// runPath is the /run lifecycle hook. Lambda calls it when a MicroVM starts,
// with the --run-hook-payload given to run-microvm. The payload carries the
// session allow list as JSON: {"allow": ["host:port", "*.suffix:port", "cidr:port"]}.
const runPath = "/aws/lambda-microvms/runtime/v1/run"

const maxRunBody = 16 * 1024

// policyStore holds the session policy. It is empty until /run loads it;
// an empty store denies every tunnel.
type policyStore struct {
	mu sync.Mutex
	al *allowList
}

func (s *policyStore) get() *allowList {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.al
}

// set loads the policy once. It returns false if a policy is already loaded.
func (s *policyStore) set(al *allowList) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.al != nil {
		return false
	}
	s.al = al
	return true
}

type runBody struct {
	MicrovmID      string `json:"microvmId"`
	RunHookPayload string `json:"runHookPayload"`
}

type sessionPolicy struct {
	Allow []string `json:"allow"`
}

// runHandler loads the session policy from the /run hook body.
//
// The endpoint is reachable with a MicroVM token, so a client could call this
// path too. Two checks limit that: the request must come from loopback and
// must not carry the proxy's X-Aws-Proxy-* headers, and the policy is loaded
// only once, so a second call cannot replace it.
func runHandler(store *policyStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !fromLocalHook(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxRunBody+1))
		if err != nil || len(raw) > maxRunBody {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var body runBody
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var sp sessionPolicy
		if err := json.Unmarshal([]byte(body.RunHookPayload), &sp); err != nil {
			http.Error(w, "bad run hook payload", http.StatusBadRequest)
			return
		}
		al, err := parseEntries(sp.Allow)
		if err != nil {
			http.Error(w, "bad allow list: "+err.Error(), http.StatusBadRequest)
			return
		}
		if !store.set(al) {
			http.Error(w, "policy already loaded", http.StatusConflict)
			return
		}
		log.Printf("session policy loaded: %d entries (microvm %s)", al.Len(), body.MicrovmID)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}
}

func fromLocalHook(r *http.Request) bool {
	for k := range r.Header {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Aws-Proxy-") {
			return false
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
