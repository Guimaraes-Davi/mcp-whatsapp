package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sealjay/mcp-whatsapp/internal/client"
	"github.com/sealjay/mcp-whatsapp/internal/security"
	"github.com/sealjay/mcp-whatsapp/internal/upload"
)

var uploadTools = []string{"create_upload_link", "list_uploads", "delete_upload"}

func newUploadManager(t *testing.T, root string) *upload.Manager {
	t.Helper()
	m, err := upload.New(upload.Config{
		MediaRoot: root, Origin: "https://files.example.com", Host: "files.example.com",
		MaxBytes: 1 << 20, QuotaBytes: 4 << 20, TTL: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// uploadFile stores data through the real endpoint and returns its media_path.
func uploadFile(t *testing.T, m *upload.Manager, name string, data []byte) (mediaPath, id string) {
	t.Helper()
	l, err := m.CreateLink(name, 0)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, l.UploadURL[strings.Index(l.UploadURL, "/u/"):], bytes.NewReader(data))
	req.Host = "files.example.com"
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	return l.MediaPath, l.UploadID
}

// fakeSender stands in for *client.Client in send_file.
type fakeSender struct {
	mediaRoot string
	ok        bool
	sent      *client.SendMediaOptions
	sentBytes []byte
}

func (f *fakeSender) ValidateMediaPath(p string) (string, error) {
	return security.ValidateMediaPath(p, f.mediaRoot)
}

func (f *fakeSender) SendMediaWithOptions(_ context.Context, opts client.SendMediaOptions) client.SendResult {
	f.sent = &opts
	f.sentBytes, _ = os.ReadFile(opts.MediaPath)
	if !f.ok {
		return client.SendResult{Message: "Error uploading media: boom"}
	}
	return client.SendResult{Success: true, Message: "Message sent to " + opts.Recipient, ID: "NEWID"}
}

func TestFork_UploadToolsRegistration(t *testing.T) {
	root := t.TempDir()
	m := newUploadManager(t, root)
	cases := []struct {
		name string
		s    *Server
		want bool
	}{
		{"upstream", NewServer(nil, nil, false), false},
		{"fork without uploads", NewServer(nil, nil, false, WithFork(ForkConfig{MediaRoot: root})), false},
		{"fork with uploads", NewServer(nil, nil, false, WithFork(ForkConfig{MediaRoot: root, Uploads: m})), true},
		{"read-only", NewReadOnlyServer(nil, nil, false, WithFork(ForkConfig{MediaRoot: root, Uploads: m})), false},
	}
	for _, c := range cases {
		for _, name := range uploadTools {
			if got := c.s.MCP().GetTool(name) != nil; got != c.want {
				t.Errorf("%s: %s registered = %v, want %v", c.name, name, got, c.want)
			}
		}
		if c.want {
			props := c.s.MCP().GetTool("send_file").Tool.InputSchema.Properties
			for _, k := range []string{"as_document", "delete_after_send", "media_path"} {
				if _, ok := props[k]; !ok {
					t.Errorf("%s: send_file lacks %s", c.name, k)
				}
			}
			if _, ok := props["content_base64"]; ok {
				t.Errorf("%s: content_base64 must stay tied to WHATSAPP_MCP_MAX_UPLOAD_KB", c.name)
			}
		}
	}

	s := NewServer(nil, nil, false, WithFork(ForkConfig{MediaRoot: root, Uploads: m, DisabledTools: []string{"delete_upload"}}))
	if s.MCP().GetTool("delete_upload") != nil || s.MCP().GetTool("create_upload_link") == nil {
		t.Error("DISABLED_TOOLS must remove delete_upload alone")
	}
	for _, name := range uploadTools {
		if !KnownTool(name) {
			t.Errorf("KnownTool(%q) = false", name)
		}
	}
}

func TestFork_UploadToolAnnotations(t *testing.T) {
	root := t.TempDir()
	s := NewServer(nil, nil, false, WithFork(ForkConfig{MediaRoot: root, Uploads: newUploadManager(t, root)}))
	want := map[string][2]bool{ // readOnly, destructive
		"create_upload_link": {false, false},
		"list_uploads":       {true, false},
		"delete_upload":      {false, true},
	}
	for name, w := range want {
		a := s.MCP().GetTool(name).Tool.Annotations
		if a.ReadOnlyHint == nil || *a.ReadOnlyHint != w[0] || a.DestructiveHint == nil || *a.DestructiveHint != w[1] {
			t.Errorf("%s: readOnly=%v destructive=%v, want %v", name, a.ReadOnlyHint, a.DestructiveHint, w)
		}
	}
}

func TestFork_UploadToolCalls(t *testing.T) {
	root := t.TempDir()
	m := newUploadManager(t, root)
	s := NewServer(nil, nil, false, WithFork(ForkConfig{MediaRoot: root, Uploads: m, UploadTTLHours: 24}))

	if res := callTool(t, s, "create_upload_link", map[string]any{"filename": "../ata.pdf"}); !res.IsError {
		t.Error("../ accepted")
	}
	if res := callTool(t, s, "create_upload_link", map[string]any{"filename": "ata.pdf", "size_bytes": float64(2 << 20)}); !res.IsError {
		t.Error("over the limit accepted")
	}
	if res := callTool(t, s, "create_upload_link", map[string]any{"filename": "ata.pdf", "size_bytes": 1.5}); !res.IsError {
		t.Error("fractional size accepted")
	}
	res := callTool(t, s, "create_upload_link", map[string]any{"filename": "ata.pdf", "size_bytes": float64(1000)})
	var link upload.Link
	if res.IsError || json.Unmarshal([]byte(resultText(res)), &link) != nil || link.UploadID == "" || !strings.Contains(link.Command, link.UploadURL) {
		t.Fatalf("create: %s", resultText(res))
	}

	empty := callTool(t, s, "list_uploads", nil)
	if !strings.Contains(resultText(empty), `"uploads": []`) {
		t.Errorf("empty list: %s", resultText(empty))
	}
	_, id := uploadFile(t, m, "a.pdf", []byte("aaa"))
	uploadFile(t, m, "b.pdf", []byte("bbbb"))
	outside := filepath.Join(root, "keep.pdf")
	_ = os.WriteFile(outside, []byte("keep"), 0o600)

	var list upload.Listing
	if err := json.Unmarshal([]byte(resultText(callTool(t, s, "list_uploads", nil))), &list); err != nil || len(list.Uploads) != 2 || list.UsedBytes != 7 {
		t.Fatalf("list: %+v %v", list, err)
	}
	for _, args := range []map[string]any{{}, {"upload_id": id, "all": true}, {"upload_id": "0123456789abcdef0123456789abcdef"}, {"upload_id": "../keep.pdf"}} {
		if res := callTool(t, s, "delete_upload", args); !res.IsError {
			t.Errorf("delete_upload %v: accepted", args)
		}
	}
	if res := callTool(t, s, "delete_upload", map[string]any{"upload_id": id}); res.IsError || !strings.Contains(resultText(res), `"freed_bytes": 3`) {
		t.Errorf("delete one: %s", resultText(res))
	}
	if res := callTool(t, s, "delete_upload", map[string]any{"all": true}); res.IsError || !strings.Contains(resultText(res), `"freed_bytes": 4`) {
		t.Errorf("delete all: %s", resultText(res))
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("delete_upload touched a file outside .uploads")
	}
}

func TestSendFileFork_DeleteAfterSend(t *testing.T) {
	root := t.TempDir()
	m := newUploadManager(t, root)

	// Success: sent with the right bytes, then deleted.
	path, _ := uploadFile(t, m, "ata.pdf", []byte("%PDF assinado"))
	f := &fakeSender{mediaRoot: root, ok: true}
	r, err := sendFileFork(context.Background(), f, m, 0, root, sendFileForkArgs{Recipient: "5585999998888", MediaPath: path, DeleteAfterSend: true})
	if err != nil || !r.Success || r.UploadDeleted == nil || !*r.UploadDeleted || string(f.sentBytes) != "%PDF assinado" {
		t.Fatalf("success: %+v %v", r, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("file kept after a successful send")
	}

	// Failure: kept for another try.
	path, _ = uploadFile(t, m, "ata2.pdf", []byte("x"))
	f = &fakeSender{mediaRoot: root, ok: false}
	r, err = sendFileFork(context.Background(), f, m, 0, root, sendFileForkArgs{Recipient: "5585999998888", MediaPath: path, DeleteAfterSend: true})
	if err != nil || r.Success || r.UploadDeleted == nil || *r.UploadDeleted || !strings.Contains(r.UploadNote, "failed") {
		t.Fatalf("failure: %+v %v", r, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("file deleted after a failed send")
	}

	// Without the flag: kept, so it can be sent again; no extra fields.
	f = &fakeSender{mediaRoot: root, ok: true}
	r, _ = sendFileFork(context.Background(), f, m, 0, root, sendFileForkArgs{Recipient: "5585999998888", MediaPath: path})
	if r.UploadDeleted != nil {
		t.Error("UploadDeleted set without delete_after_send")
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("file deleted without delete_after_send")
	}
	b, _ := json.Marshal(r)
	if string(b) != `{"Success":true,"Message":"Message sent to 5585999998888","ID":"NEWID"}` {
		t.Errorf("result shape changed: %s", b)
	}

	// A file outside .uploads is never deleted.
	outside := filepath.Join(root, "keep.pdf")
	_ = os.WriteFile(outside, []byte("keep"), 0o600)
	r, _ = sendFileFork(context.Background(), f, m, 0, root, sendFileForkArgs{Recipient: "5585999998888", MediaPath: outside, DeleteAfterSend: true})
	if !r.Success || *r.UploadDeleted || !strings.Contains(r.UploadNote, "not a file from create_upload_link") {
		t.Errorf("outside: %+v", r)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("delete_after_send removed a file outside .uploads")
	}

	// Paths outside the media root are refused before sending.
	f = &fakeSender{mediaRoot: root, ok: true}
	if _, err := sendFileFork(context.Background(), f, m, 0, root, sendFileForkArgs{Recipient: "5585999998888", MediaPath: "/etc/passwd", DeleteAfterSend: true}); err == nil || f.sent != nil {
		t.Error("path outside the media root was sent")
	}
}

func TestSendFileFork_AsDocumentAndBase64(t *testing.T) {
	root := t.TempDir()
	m := newUploadManager(t, root)
	path, _ := uploadFile(t, m, "foto.jpg", []byte("jpeg"))
	f := &fakeSender{mediaRoot: root, ok: true}
	if _, err := sendFileFork(context.Background(), f, m, 0, root, sendFileForkArgs{Recipient: "5585999998888", MediaPath: path, AsDocument: true, Caption: "c"}); err != nil {
		t.Fatal(err)
	}
	if !f.sent.AsDocument || f.sent.Caption != "c" {
		t.Errorf("sent %+v", f.sent)
	}
	if _, err := sendFileFork(context.Background(), f, m, 0, root, sendFileForkArgs{Recipient: "5585999998888", MediaPath: path}); err != nil || f.sent.AsDocument {
		t.Errorf("as_document must default to false: %+v %v", f.sent, err)
	}

	// content_base64 still works as before and leaves nothing behind.
	f = &fakeSender{mediaRoot: root, ok: true}
	r, err := sendFileFork(context.Background(), f, m, 512<<10, root, sendFileForkArgs{
		Recipient: "5585999998888", ContentBase64: base64.StdEncoding.EncodeToString([]byte("planilha")), Filename: "p.xlsx", DeleteAfterSend: true,
	})
	if err != nil || !r.Success || string(f.sentBytes) != "planilha" || filepath.Base(f.sent.MediaPath) != "p.xlsx" || r.UploadDeleted != nil {
		t.Fatalf("base64: %+v %v", r, err)
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".fork-upload-") {
			t.Error("base64 staging left behind")
		}
	}
	for _, a := range []sendFileForkArgs{
		{MediaPath: path},
		{Recipient: "1", MediaPath: path, ContentBase64: "eA=="},
		{Recipient: "1"},
		{Recipient: "1", ContentBase64: "eA==", Filename: ".x"},
	} {
		if _, err := sendFileFork(context.Background(), f, m, 512<<10, root, a); err == nil {
			t.Errorf("accepted %+v", a)
		}
	}
}

func TestFork_SendFileWithoutUploadsKeepsBase64Schema(t *testing.T) {
	root := t.TempDir()
	s := NewServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: 512 << 10, MediaRoot: root}))
	props := s.MCP().GetTool("send_file").Tool.InputSchema.Properties
	for _, k := range []string{"content_base64", "filename"} {
		if _, ok := props[k]; !ok {
			t.Errorf("send_file lacks %s", k)
		}
	}
	for _, k := range []string{"as_document", "delete_after_send"} {
		if _, ok := props[k]; ok {
			t.Errorf("send_file has %s without upload links", k)
		}
	}
	if props := NewServer(nil, nil, false).MCP().GetTool("send_file").Tool.InputSchema.Properties; props["content_base64"] != nil || props["as_document"] != nil {
		t.Error("upstream send_file schema changed without the fork variables")
	}
}
