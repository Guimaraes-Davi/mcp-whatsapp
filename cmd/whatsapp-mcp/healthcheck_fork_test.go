package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The compose healthcheck runs `healthcheck -live`: an unpaired daemon (whose
// /readyz is 503) must still report healthy, or Docker tooling would restart
// it in the middle of pairing.
func TestHealthcheckLiveProbesHealthz(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/readyz":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	if got := runHealthcheck([]string{"-addr", addr}); got != 1 {
		t.Fatalf("readiness while unpaired: got %d, want 1", got)
	}
	if got := runHealthcheck([]string{"-live", "-addr", addr}); got != 0 {
		t.Fatalf("liveness while unpaired: got %d, want 0", got)
	}
}
