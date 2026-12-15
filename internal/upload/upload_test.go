package upload

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sealjay/mcp-whatsapp/internal/security"
)

const testHost = "files.example.com"

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestManager(t *testing.T, maxBytes, quota int64) (*Manager, *clock, string) {
	t.Helper()
	root := t.TempDir()
	clk := &clock{now: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	m, err := New(Config{
		MediaRoot: root, Origin: "https://" + testHost, Host: testHost,
		MaxBytes: maxBytes, QuotaBytes: quota, TTL: 24 * time.Hour,
		Now: clk.Now, Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, clk, root
}

func tokenOf(t *testing.T, l Link) string {
	t.Helper()
	i := strings.Index(l.UploadURL, "/u/")
	if i < 0 {
		t.Fatalf("no /u/ in %q", l.UploadURL)
	}
	return l.UploadURL[i+3:]
}

func put(m *Manager, host, method, target string, body []byte, contentLength int64) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.Host = host
	req.ContentLength = contentLength
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	return rec
}

func putLink(m *Manager, l Link, body []byte) *httptest.ResponseRecorder {
	return put(m, testHost, http.MethodPut, "/u/"+strings.SplitN(l.UploadURL, "/u/", 2)[1], body, int64(len(body)))
}

func dump(rec *httptest.ResponseRecorder) string {
	h := rec.Header().Clone()
	h.Del("Date")
	var b strings.Builder
	_ = h.Write(&b)
	return fmt.Sprintf("%d\n%s\n%s", rec.Code, b.String(), rec.Body.String())
}

func TestValidateFilename(t *testing.T) {
	for _, ok := range []string{"ata.pdf", "Ata 12-2026 assinada.pdf", "planilha.xlsx", "vídeo.mp4", "a.b.docx"} {
		if err := ValidateFilename(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "../ata.pdf", "a/b.pdf", `a\b.pdf`, "..", ".", ".bashrc", ".pdf", "semextensao", "fim.", "x.partial", "tab\t.pdf", "nul\x00.pdf", strings.Repeat("a", 300) + ".pdf", "\xff.pdf", " .pdf"} {
		if err := ValidateFilename(bad); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
}

func TestCreateLink(t *testing.T) {
	m, _, root := newTestManager(t, 1000, 1500)
	l, err := m.CreateLink("ata.pdf", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.UploadURL, "https://"+testHost+"/u/") || !validToken(tokenOf(t, l)) {
		t.Errorf("upload_url = %q", l.UploadURL)
	}
	if l.MaxBytes != 1000 || !validID(l.UploadID) || l.Filename != "ata.pdf" {
		t.Errorf("link = %+v", l)
	}
	if want := filepath.Join(m.Dir(), l.UploadID, "ata.pdf"); l.MediaPath != want {
		t.Errorf("media_path = %q, want %q", l.MediaPath, want)
	}
	if !strings.HasPrefix(l.MediaPath, mustResolve(t, root)+string(filepath.Separator)) {
		t.Errorf("media_path %q is not under the media root", l.MediaPath)
	}
	if !strings.Contains(l.Command, "curl --fail-with-body -T ") || !strings.Contains(l.Command, "'"+l.UploadURL+"'") {
		t.Errorf("command = %q", l.Command)
	}
	if got := l.ExpiresAt.Sub(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)); got != LinkTTL {
		t.Errorf("expires in %v, want %v", got, LinkTTL)
	}

	if _, err := m.CreateLink("../ata.pdf", 0); err == nil {
		t.Error("../ accepted")
	}
	if _, err := m.CreateLink("big.mp4", 1001); err == nil || !strings.Contains(err.Error(), "per-file limit") {
		t.Errorf("over limit: %v", err)
	}
	if _, err := m.CreateLink("x.pdf", -1); err == nil {
		t.Error("negative size accepted")
	}
}

func TestCreateLink_QuotaAndPending(t *testing.T) {
	m, _, _ := newTestManager(t, 1000, 1500)
	l, _ := m.CreateLink("a.pdf", 0)
	if rec := putLink(m, l, bytes.Repeat([]byte("a"), 1000)); rec.Code != http.StatusCreated {
		t.Fatal(dump(rec))
	}
	if _, err := m.CreateLink("b.pdf", 600); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Errorf("over free quota: %v", err)
	}
	l2, err := m.CreateLink("b.pdf", 500)
	if err != nil || l2.MaxBytes != 500 {
		t.Fatalf("fits: %v %+v", err, l2)
	}
	if rec := putLink(m, l2, bytes.Repeat([]byte("b"), 500)); rec.Code != http.StatusCreated {
		t.Fatal(dump(rec))
	}
	if _, err := m.CreateLink("c.pdf", 0); err == nil || !strings.Contains(err.Error(), "full") {
		t.Errorf("full quota: %v", err)
	}

	m2, clk, _ := newTestManager(t, 1000, 1500)
	for i := range MaxPendingLinks {
		if _, err := m2.CreateLink(fmt.Sprintf("f%d.pdf", i), 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m2.CreateLink("one-more.pdf", 0); err == nil {
		t.Error("33rd pending link accepted")
	}
	clk.Add(LinkTTL)
	if _, err := m2.CreateLink("after.pdf", 0); err != nil {
		t.Errorf("expired links still counted: %v", err)
	}
}

func TestUpload_Success(t *testing.T) {
	m, _, root := newTestManager(t, 1<<20, 4<<20)
	l, _ := m.CreateLink("ata.pdf", 0)
	body := bytes.Repeat([]byte("%PDF-1.7 assinatura "), 5000)
	rec := putLink(m, l, body)
	if rec.Code != http.StatusCreated {
		t.Fatal(dump(rec))
	}
	var res Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	if res.SHA256 != hex.EncodeToString(sum[:]) || res.Size != int64(len(body)) || res.UploadID != l.UploadID || res.MediaPath != l.MediaPath {
		t.Errorf("result = %+v", res)
	}
	got, err := os.ReadFile(res.MediaPath)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("stored file differs: %v", err)
	}
	if st, _ := os.Stat(res.MediaPath); st.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v", st.Mode().Perm())
	}
	for _, d := range []string{m.Dir(), filepath.Dir(res.MediaPath)} {
		if st, _ := os.Stat(d); st.Mode().Perm() != 0o700 {
			t.Errorf("%s mode %v", d, st.Mode().Perm())
		}
	}
	if _, err := os.Stat(res.MediaPath + partialSuffix); !os.IsNotExist(err) {
		t.Error(".partial left behind")
	}
	// send_file validates media paths with this function.
	if safe, err := security.ValidateMediaPath(res.MediaPath, root); err != nil || safe != res.MediaPath {
		t.Errorf("ValidateMediaPath(%q) = %q, %v", res.MediaPath, safe, err)
	}
	list, err := m.List()
	if err != nil || len(list.Uploads) != 1 || list.Uploads[0].SHA256 != res.SHA256 || list.UsedBytes != int64(len(body)) || list.QuotaBytes != 4<<20 {
		t.Errorf("list = %+v, %v", list, err)
	}
	if id, ok := m.Owns(res.MediaPath); !ok || id != l.UploadID {
		t.Errorf("Owns = %q %v", id, ok)
	}
}

func TestUpload_NotFoundResponsesAreIdentical(t *testing.T) {
	m, clk, _ := newTestManager(t, 1<<20, 4<<20)
	used, _ := m.CreateLink("a.pdf", 0)
	if rec := putLink(m, used, []byte("x")); rec.Code != http.StatusCreated {
		t.Fatal(dump(rec))
	}
	expired, _ := m.CreateLink("b.pdf", 0)
	clk.Add(LinkTTL + time.Second)
	live, _ := m.CreateLink("c.pdf", 0)
	unknown := strings.Repeat("A", len(tokenOf(t, live)))

	ref := dump(put(m, testHost, http.MethodPut, "/u/"+unknown, []byte("x"), 1))
	if !strings.HasPrefix(ref, "404") {
		t.Fatalf("unknown token: %s", ref)
	}
	cases := map[string]*httptest.ResponseRecorder{
		"reused":       putLink(m, used, []byte("x")),
		"expired":      putLink(m, expired, []byte("x")),
		"malformed":    put(m, testHost, http.MethodPut, "/u/abc", []byte("x"), 1),
		"wrong host":   put(m, "evil.example.com", http.MethodPut, "/u/"+tokenOf(t, live), []byte("x"), 1),
		"host+port":    put(m, testHost+":8768", http.MethodPut, "/u/"+tokenOf(t, live), []byte("x"), 1),
		"GET":          put(m, testHost, http.MethodGet, "/u/"+tokenOf(t, live), nil, 0),
		"POST":         put(m, testHost, http.MethodPost, "/u/"+tokenOf(t, live), []byte("x"), 1),
		"root":         put(m, testHost, http.MethodPut, "/", []byte("x"), 1),
		"mcp":          put(m, testHost, http.MethodPut, "/mcp", []byte("x"), 1),
		"trailing":     put(m, testHost, http.MethodPut, "/u/"+tokenOf(t, live)+"/x", []byte("x"), 1),
		"id not token": put(m, testHost, http.MethodPut, "/u/"+live.UploadID, []byte("x"), 1),
	}
	for name, rec := range cases {
		if got := dump(rec); got != ref {
			t.Errorf("%s differs:\n%s\nwant\n%s", name, got, ref)
		}
	}
	// None of the probes spent the live link.
	if rec := putLink(m, live, []byte("ok")); rec.Code != http.StatusCreated {
		t.Errorf("live link after probes: %s", dump(rec))
	}
}

func TestUpload_ContentLengthOverLimitKeepsLink(t *testing.T) {
	m, _, _ := newTestManager(t, 100, 1000)
	l, _ := m.CreateLink("a.pdf", 0)
	rec := put(m, testHost, http.MethodPut, "/u/"+tokenOf(t, l), bytes.Repeat([]byte("x"), 101), 101)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "stays valid") {
		t.Fatal(dump(rec))
	}
	if rec := putLink(m, l, bytes.Repeat([]byte("x"), 100)); rec.Code != http.StatusCreated {
		t.Errorf("same link after 413: %s", dump(rec))
	}
}

func TestUpload_BodyOverLimitWithoutLength(t *testing.T) {
	m, _, _ := newTestManager(t, 100, 1000)
	l, _ := m.CreateLink("a.pdf", 0)
	rec := put(m, testHost, http.MethodPut, "/u/"+tokenOf(t, l), bytes.Repeat([]byte("x"), 500), -1)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatal(dump(rec))
	}
	assertNoUploads(t, m)
	if rec := putLink(m, l, []byte("x")); rec.Code != http.StatusNotFound {
		t.Errorf("link not spent after a started upload: %d", rec.Code)
	}
}

func TestUpload_ShortBodyAndEmpty(t *testing.T) {
	m, _, _ := newTestManager(t, 100, 1000)
	l, _ := m.CreateLink("a.pdf", 0)
	if rec := put(m, testHost, http.MethodPut, "/u/"+tokenOf(t, l), nil, 0); rec.Code != http.StatusBadRequest {
		t.Errorf("empty: %s", dump(rec))
	}
	rec := put(m, testHost, http.MethodPut, "/u/"+tokenOf(t, l), []byte("abc"), 10)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("short body: %s", dump(rec))
	}
	assertNoUploads(t, m)
}

func TestUpload_QuotaAtUploadTime(t *testing.T) {
	m, _, _ := newTestManager(t, 100, 150)
	a, _ := m.CreateLink("a.pdf", 0)
	b, _ := m.CreateLink("b.pdf", 0)
	if rec := putLink(m, a, bytes.Repeat([]byte("a"), 100)); rec.Code != http.StatusCreated {
		t.Fatal(dump(rec))
	}
	if rec := putLink(m, b, bytes.Repeat([]byte("b"), 60)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("over free quota: %s", dump(rec))
	}
	if rec := putLink(m, b, bytes.Repeat([]byte("b"), 50)); rec.Code != http.StatusCreated {
		t.Errorf("fits: %s", dump(rec))
	}
}

// rawPut opens a real connection and sends headers plus part of the body.
func rawPut(t *testing.T, addr, token string, length int, first []byte) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "PUT /u/%s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n\r\n", token, testHost, length)
	_, _ = c.Write(first)
	return c
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func (m *Manager) inflightCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.inflight)
}

func TestUpload_CutConnectionLeavesNothing(t *testing.T) {
	m, _, _ := newTestManager(t, 1<<20, 4<<20)
	srv := httptest.NewServer(m)
	defer srv.Close()
	l, _ := m.CreateLink("video.mp4", 0)
	c := rawPut(t, srv.Listener.Addr().String(), tokenOf(t, l), 100000, bytes.Repeat([]byte("v"), 1000))
	waitFor(t, func() bool { return m.inflightCount() == 1 })
	entries, _ := os.ReadDir(m.Dir())
	if len(entries) != 1 {
		t.Fatalf("expected the in-progress directory, got %d entries", len(entries))
	}
	_ = c.Close()
	waitFor(t, func() bool { return m.inflightCount() == 0 })
	assertNoUploads(t, m)
}

func TestUpload_ThirdConcurrentRefused(t *testing.T) {
	m, _, _ := newTestManager(t, 1<<20, 4<<20)
	srv := httptest.NewServer(m)
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	var conns []net.Conn
	for i := range 2 {
		l, _ := m.CreateLink(fmt.Sprintf("f%d.pdf", i), 0)
		conns = append(conns, rawPut(t, addr, tokenOf(t, l), 1000, []byte("x")))
	}
	waitFor(t, func() bool { return m.inflightCount() == 2 })
	third, _ := m.CreateLink("third.pdf", 0)
	c := rawPut(t, addr, tokenOf(t, third), 1, []byte("x"))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("third upload: %d", resp.StatusCode)
	}
	_ = c.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	waitFor(t, func() bool { return m.inflightCount() == 0 })
	// The refused link was not spent.
	if rec := putLink(m, third, []byte("x")); rec.Code != http.StatusCreated {
		t.Errorf("third link after 503: %s", dump(rec))
	}
}

func TestDeleteAndList(t *testing.T) {
	m, _, root := newTestManager(t, 1<<20, 4<<20)
	outside := filepath.Join(root, "keep.pdf")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, name := range []string{"a.pdf", "b.xlsx"} {
		l, _ := m.CreateLink(name, 0)
		if rec := putLink(m, l, []byte(name)); rec.Code != http.StatusCreated {
			t.Fatal(dump(rec))
		}
		ids = append(ids, l.UploadID)
	}
	if _, err := m.Delete("0123456789abcdef0123456789abcdef"); err != ErrNotFound {
		t.Errorf("unknown id: %v", err)
	}
	for _, bad := range []string{"", "..", "../keep.pdf", "keep.pdf"} {
		if _, err := m.Delete(bad); err != ErrNotFound {
			t.Errorf("Delete(%q): %v", bad, err)
		}
	}
	if info, err := m.Delete(ids[0]); err != nil || info.Filename != "a.pdf" {
		t.Errorf("delete: %+v %v", info, err)
	}
	if _, err := m.Delete(ids[0]); err != ErrNotFound {
		t.Errorf("second delete: %v", err)
	}
	all, err := m.DeleteAll()
	if err != nil || len(all) != 1 || all[0].UploadID != ids[1] {
		t.Errorf("delete all: %+v %v", all, err)
	}
	assertNoUploads(t, m)
	if _, err := os.Stat(outside); err != nil {
		t.Error("a file outside .uploads was touched")
	}
	if _, err := os.Stat(m.Dir()); err != nil {
		t.Error(".uploads itself was removed")
	}
}

func TestOwns(t *testing.T) {
	m, _, root := newTestManager(t, 1<<20, 4<<20)
	id := "0123456789abcdef0123456789abcdef"
	for p, want := range map[string]bool{
		filepath.Join(m.Dir(), id, "a.pdf"):                  true,
		filepath.Join(m.Dir(), id, "x", "a.pdf"):             false,
		filepath.Join(m.Dir(), id, ".meta.json"):             false,
		filepath.Join(m.Dir(), "notanid", "a.pdf"):           false,
		filepath.Join(m.Dir(), id):                           false,
		filepath.Join(root, "a.pdf"):                         false,
		filepath.Join(m.Dir(), "..", id, "a.pdf"):            false,
		filepath.Join(m.Dir(), id, "..", "..", "a"):          false,
		filepath.Join(m.Dir(), id, "a.pdf.partial"):          false,
		filepath.Join(m.Dir()+"x", id, "a.pdf"):              false,
		filepath.Join(m.Dir(), strings.ToUpper(id), "a.pdf"): false,
	} {
		if _, got := m.Owns(p); got != want {
			t.Errorf("Owns(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestSweep(t *testing.T) {
	m, clk, root := newTestManager(t, 1<<20, 4<<20)
	old, _ := m.CreateLink("old.pdf", 0)
	putLink(m, old, []byte("old"))
	clk.Add(23 * time.Hour)
	fresh, _ := m.CreateLink("fresh.pdf", 0)
	putLink(m, fresh, []byte("fresh"))
	// Leftovers of an interrupted upload and stray entries.
	partialID := "fedcba9876543210fedcba9876543210"
	_ = os.Mkdir(filepath.Join(m.Dir(), partialID), 0o700)
	_ = os.WriteFile(filepath.Join(m.Dir(), partialID, "x.pdf.partial"), []byte("half"), 0o600)
	_ = os.WriteFile(filepath.Join(m.Dir(), "stray.txt"), []byte("x"), 0o600)
	clk.Add(2 * time.Hour) // old is now 25 h old

	if err := m.Sweep(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(m.Dir())
	if len(entries) != 1 || entries[0].Name() != fresh.UploadID {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("after sweep: %v", names)
	}

	// A restart (New) runs the same cleanup before accepting uploads, and
	// keeps files that have not expired.
	_ = os.Mkdir(filepath.Join(m.Dir(), partialID), 0o700)
	_ = os.WriteFile(filepath.Join(m.Dir(), partialID, "x.pdf.partial"), []byte("half"), 0o600)
	var logs []string
	m2, err := New(Config{MediaRoot: root, Origin: "https://" + testHost, Host: testHost, MaxBytes: 1 << 20, QuotaBytes: 4 << 20, TTL: 24 * time.Hour, Now: clk.Now,
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := m2.List()
	if len(list.Uploads) != 1 || list.Uploads[0].Filename != "fresh.pdf" {
		t.Errorf("after restart: %+v", list.Uploads)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], partialID) || !strings.Contains(logs[0], "interrupted") || strings.Contains(logs[0], "x.pdf") {
		t.Errorf("log lines must carry id and reason, not the file name: %q", logs)
	}
	// Pending links do not survive a restart.
	if rec := putLink(m2, fresh, []byte("x")); rec.Code != http.StatusNotFound {
		t.Errorf("link after restart: %d", rec.Code)
	}
}

func TestLogsNeverCarryToken(t *testing.T) {
	var logs []string
	root := t.TempDir()
	m, err := New(Config{MediaRoot: root, Origin: "https://" + testHost, Host: testHost, MaxBytes: 100, QuotaBytes: 1000, TTL: time.Hour,
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }})
	if err != nil {
		t.Fatal(err)
	}
	l, _ := m.CreateLink("segredo.pdf", 0)
	putLink(m, l, []byte("x"))
	l2, _ := m.CreateLink("segredo2.pdf", 0)
	put(m, testHost, http.MethodPut, "/u/"+tokenOf(t, l2), bytes.Repeat([]byte("x"), 500), -1)
	joined := strings.Join(logs, "\n")
	for _, secret := range []string{tokenOf(t, l), tokenOf(t, l2), "segredo"} {
		if strings.Contains(joined, secret) {
			t.Errorf("log carries %q: %s", secret, joined)
		}
	}
	if got := RedactPath(`http: error on "PUT /u/` + tokenOf(t, l) + `"`); strings.Contains(got, tokenOf(t, l)) || !strings.Contains(got, "/u/[redacted]") {
		t.Errorf("RedactPath = %q", got)
	}
}

func TestServerLimits(t *testing.T) {
	m, _, _ := newTestManager(t, 100, 1000)
	srv := m.NewServer()
	if srv.ReadHeaderTimeout == 0 || srv.ReadHeaderTimeout > 30*time.Second || srv.MaxHeaderBytes == 0 || srv.MaxHeaderBytes > 64<<10 {
		t.Errorf("server limits: %v %d", srv.ReadHeaderTimeout, srv.MaxHeaderBytes)
	}
	if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Error("whole-request timeouts would cut large uploads; deadlineReader bounds the body instead")
	}
}

func assertNoUploads(t *testing.T, m *Manager) {
	t.Helper()
	entries, err := os.ReadDir(m.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("leftover entries in .uploads: %d", len(entries))
	}
}

func mustResolve(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
