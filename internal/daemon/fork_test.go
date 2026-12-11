package daemon

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a log sink safe for concurrent writers.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// -- allowed hosts ------------------------------------------------------------

func startHostServer(t *testing.T, hosts []string) (string, string) {
	t.Helper()
	s, err := New(Config{Addr: "127.0.0.1:0", Driver: newFakePairDriver(true), AuthToken: "tok", AllowedHosts: hosts})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = s.Run(ctx) }()
	<-s.listenerOK
	_, port, _ := net.SplitHostPort(s.BoundAddr())
	return "http://" + s.BoundAddr(), port
}

func statusWithHost(t *testing.T, base, host, path, token string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, base+path, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestAllowedHosts_ProxyServiceNameNeedsToken(t *testing.T) {
	base, port := startHostServer(t, []string{"whatsapp"})
	if got := statusWithHost(t, base, "whatsapp:"+port, "/mcp", ""); got != http.StatusUnauthorized {
		t.Errorf("service name without token: %d, want 401", got)
	}
	// No MCP is mounted in this test server: 503 means the request passed
	// the Host check and the bearer check.
	if got := statusWithHost(t, base, "whatsapp:"+port, "/mcp", "tok"); got != http.StatusServiceUnavailable {
		t.Errorf("service name with token: %d, want 503 from the unmounted MCP", got)
	}
	if got := statusWithHost(t, base, "evil:"+port, "/mcp", "tok"); got != http.StatusForbidden {
		t.Errorf("unknown host: %d, want 403", got)
	}
	if got := statusWithHost(t, base, "whatsapp:1", "/mcp", "tok"); got != http.StatusForbidden {
		t.Errorf("allowed host on another port: %d, want 403", got)
	}
}

func TestAllowedHosts_OffByDefault(t *testing.T) {
	base, port := startHostServer(t, nil)
	if got := statusWithHost(t, base, "whatsapp:"+port, "/mcp", "tok"); got != http.StatusForbidden {
		t.Errorf("service name without WHATSAPP_MCP_ALLOWED_HOSTS: %d, want 403 (upstream)", got)
	}
}

func TestAllowedHosts_IgnoredWithoutToken(t *testing.T) {
	s, err := New(Config{Addr: "127.0.0.1:0", Driver: newFakePairDriver(true), AllowedHosts: []string{"whatsapp"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = s.Run(ctx) }()
	<-s.listenerOK
	_, port, _ := net.SplitHostPort(s.BoundAddr())
	if got := statusWithHost(t, "http://"+s.BoundAddr(), "whatsapp:"+port, "/mcp", ""); got != http.StatusForbidden {
		t.Errorf("extra hosts must need bearer authentication: %d, want 403", got)
	}
}

// -- pairing from the log -----------------------------------------------------

type fakeNamedDriver struct {
	*fakeCodeDriver
}

func (fakeNamedDriver) PairedJID() string { return "5585999998888:3@s.whatsapp.net" }

func startAutoPairServer(t *testing.T, phone string, inLog bool) (*Server, *fakeCodeDriver, *syncBuffer) {
	t.Helper()
	drv := &fakeCodeDriver{fakePairDriver: newFakePairDriver(false)}
	log := &syncBuffer{}
	s, err := New(Config{Addr: "127.0.0.1:0", Driver: fakeNamedDriver{drv}, PairPhone: phone, PairInLog: inLog, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	if s.auto != nil {
		s.auto.fastDelay = 10 * time.Millisecond
		t.Cleanup(s.auto.stop)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = s.Run(ctx) }()
	<-s.listenerOK
	return s, drv, log
}

func TestAutoPair_LogsPairingCodeOncePerSession(t *testing.T) {
	_, drv, log := startAutoPairServer(t, "5585999998888", false)
	waitFor(t, func() bool { return drv.starts.Load() == 1 }, "boot pairing session")
	drv.qrCh <- "qr-1"
	waitFor(t, func() bool { return strings.Contains(log.String(), ">>> CODIGO DE PAREAMENTO: ABCD-1234 (valido por") }, "pairing code in the log")
	drv.qrCh <- "qr-2" // the session's next QR must not ask for another code
	time.Sleep(50 * time.Millisecond)
	if n := drv.codeCalls.Load(); n != 1 {
		t.Fatalf("pairing-code requests in one session = %d, want 1", n)
	}
	if strings.Contains(log.String(), "5585999998888") {
		t.Fatalf("the log shows the full phone number: %q", log.String())
	}
	if strings.Contains(log.String(), "QR DE PAREAMENTO") {
		t.Fatal("with a phone number the QR must not be logged")
	}
}

func TestAutoPair_RenewsExpiredSessionAndCode(t *testing.T) {
	_, drv, log := startAutoPairServer(t, "5585999998888", false)
	waitFor(t, func() bool { return drv.starts.Load() == 1 }, "boot pairing session")
	drv.qrCh <- "qr-1"
	waitFor(t, func() bool { return drv.codeCalls.Load() == 1 }, "first code")
	drv.expCh <- struct{}{}
	waitFor(t, func() bool { return drv.starts.Load() == 2 }, "a new session after expiry, without /pair")
	drv.qrCh <- "qr-2"
	waitFor(t, func() bool { return strings.Count(log.String(), ">>> CODIGO DE PAREAMENTO") == 2 }, "a second code in the log")
}

func TestAutoPair_LogsPairedAccountMasked(t *testing.T) {
	_, drv, log := startAutoPairServer(t, "5585999998888", false)
	waitFor(t, func() bool { return drv.starts.Load() == 1 }, "boot pairing session")
	drv.pairCh <- struct{}{}
	waitFor(t, func() bool { return strings.Contains(log.String(), ">>> PAREADO COMO 55*******8888") }, "paired line")
}

func TestAutoPair_RelinksAfterLogout(t *testing.T) {
	_, drv, log := startAutoPairServer(t, "5585999998888", false)
	waitFor(t, func() bool { return drv.starts.Load() == 1 }, "boot pairing session")
	drv.pairCh <- struct{}{}
	waitFor(t, func() bool { return drv.connects.Load() == 1 }, "connect after pairing")
	drv.outCh <- struct{}{} // the phone unlinks this device
	waitFor(t, func() bool { return strings.Contains(log.String(), ">>> VINCULO DESFEITO") }, "logout line")
	waitFor(t, func() bool { return drv.starts.Load() == 2 }, "a new pairing session after logout")
	drv.qrCh <- "qr-again"
	waitFor(t, func() bool { return strings.Count(log.String(), ">>> CODIGO DE PAREAMENTO") == 1 }, "a code for the new session")
}

func TestAutoPair_QRInLogWithoutPhone(t *testing.T) {
	_, drv, log := startAutoPairServer(t, "", true)
	waitFor(t, func() bool { return drv.starts.Load() == 1 }, "boot pairing session")
	drv.qrCh <- "2@qr-payload"
	waitFor(t, func() bool { return strings.Contains(log.String(), ">>> QR DE PAREAMENTO") }, "QR header")
	if drv.codeCalls.Load() != 0 {
		t.Fatal("no pairing code may be requested without a phone number")
	}
	if lines := strings.Count(log.String(), "\n"); lines < 10 {
		t.Fatalf("expected a rendered QR block, got %d lines", lines)
	}
}

func TestAutoPair_SlowsDownAfterManyAttempts(t *testing.T) {
	log := &syncBuffer{}
	flow := newPairFlow(newFakePairDriver(false), NewPairCache())
	a := newAutoPair(flow, newFakePairDriver(false), "5585999998888", log)
	a.fastAttempts = 3
	var delays []time.Duration
	a.after = func(d time.Duration, _ func()) { delays = append(delays, d) }
	for i := 0; i < 4; i++ {
		a.expired(context.Background())
	}
	want := []time.Duration{autoPairFastDelay, autoPairFastDelay, autoPairSlowDelay, autoPairSlowDelay}
	for i := range want {
		if delays[i] != want[i] {
			t.Fatalf("delays = %v, want %v", delays, want)
		}
	}
	if !strings.Contains(log.String(), "proxima em 15m") {
		t.Errorf("slow renewals must be logged: %q", log.String())
	}
	a.paired()
	delays = nil
	a.expired(context.Background())
	if delays[0] != autoPairFastDelay {
		t.Errorf("pairing must reset the backoff, got %v", delays)
	}
}

func TestAutoPair_OffByDefault(t *testing.T) {
	s, drv, log := startAutoPairServer(t, "", false)
	if s.auto != nil {
		t.Fatal("pairing from the log must be opt-in")
	}
	waitFor(t, func() bool { return drv.starts.Load() == 1 }, "boot pairing session")
	drv.qrCh <- "qr-1"
	drv.expCh <- struct{}{}
	waitFor(t, func() bool { return s.Cache().Expired() }, "session expired")
	time.Sleep(50 * time.Millisecond)
	if drv.starts.Load() != 1 || log.String() != "" {
		t.Fatalf("upstream behaviour changed: starts=%d log=%q", drv.starts.Load(), log.String())
	}
}
