package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/sealjay/mcp-whatsapp/internal/client"
	"github.com/sealjay/mcp-whatsapp/internal/store"
)

func callTool(t *testing.T, s *Server, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	st := s.MCP().GetTool(name)
	if st == nil {
		t.Fatalf("tool %q not registered", name)
	}
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := st.Handler(context.Background(), req)
	if err != nil {
		t.Fatalf("%s: handler error: %v", name, err)
	}
	return res
}

func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// -- disabled tools ---------------------------------------------------------

func TestFork_DisabledToolsAreNotRegistered(t *testing.T) {
	s := NewServer(nil, nil, false, WithFork(ForkConfig{DisabledTools: []string{"leave_group", "block_contact"}}))
	for _, name := range []string{"leave_group", "block_contact"} {
		if s.MCP().GetTool(name) != nil {
			t.Errorf("%s should be disabled", name)
		}
	}
	if got, want := len(s.MCP().ListTools()), len(expectedToolNames)-4-2; got != want {
		t.Errorf("tool count = %d, want %d", got, want)
	}
}

func TestKnownTool(t *testing.T) {
	if !KnownTool("send_message") || KnownTool("send_mesage") {
		t.Fatal("KnownTool must accept real tool names and reject typos")
	}
}

// -- annotations ------------------------------------------------------------

func TestFork_AnnotationsMatchClassification(t *testing.T) {
	for _, s := range []*Server{NewServer(nil, nil, true), NewServer(nil, nil, true, WithFork(ForkConfig{}))} {
		for name, st := range s.MCP().ListTools() {
			a := st.Tool.Annotations
			if a.ReadOnlyHint == nil || *a.ReadOnlyHint != readOnlyToolAccess[name] {
				t.Errorf("%s: readOnlyHint = %v, want %v", name, a.ReadOnlyHint, readOnlyToolAccess[name])
			}
			if readOnlyToolAccess[name] && (a.DestructiveHint == nil || *a.DestructiveHint) {
				t.Errorf("%s: a read-only tool must have destructiveHint false", name)
			}
		}
		for _, name := range forkDestructiveTools {
			a := s.MCP().GetTool(name).Tool.Annotations
			if a.DestructiveHint == nil || !*a.DestructiveHint {
				t.Errorf("%s: destructiveHint must be true", name)
			}
		}
	}
}

// -- participants cap -------------------------------------------------------

func TestFork_UpdateGroupParticipantsCap(t *testing.T) {
	s := NewServer(nil, nil, false)
	participants := make([]any, maxParticipantsPerCall+1)
	for i := range participants {
		participants[i] = "5585999990000"
	}
	res := callTool(t, s, "update_group_participants", map[string]any{
		"chat_jid": "120363000000000000@g.us", "action": "add", "participants": participants,
	})
	if !res.IsError || !strings.Contains(resultText(res), "at most 10") {
		t.Fatalf("11 participants must be refused, got %q", resultText(res))
	}
}

// -- blocked chats ----------------------------------------------------------

func blockedPolicy() *forkPolicy {
	p := newForkPolicy(ForkConfig{BlockedChats: []string{
		"5585988887777", "120363000000000000@g.us", "999888777666@lid", "5521977776666@s.whatsapp.net",
	}})
	p.resolvePhone = func(jid string) string {
		if jid == "111222333444@lid" {
			return "5585988887777"
		}
		return ""
	}
	return p
}

func TestForkPolicy_IsBlocked(t *testing.T) {
	p := blockedPolicy()
	cases := map[string]bool{
		"5585988887777":                   true,
		"+5585988887777":                  true,
		"5585988887777@s.whatsapp.net":    true,
		"5585988887777:12@s.whatsapp.net": true,
		"558588887777@s.whatsapp.net":     true, // older Brazilian JID without the ninth digit
		"111222333444@lid":                true, // LID resolved to a blocked phone
		"999888777666:3@lid":              true, // blocked LID itself
		"120363000000000000@g.us":         true,
		"5521977776666":                   true,
		"552177776666@s.whatsapp.net":     true,
		"5585911112222@s.whatsapp.net":    false,
		"120363000000000001@g.us":         false,
		"444555666777@lid":                false,
		"":                                false,
	}
	for jid, want := range cases {
		if got := p.isBlocked(jid); got != want {
			t.Errorf("isBlocked(%q) = %v, want %v", jid, got, want)
		}
	}
	var none *forkPolicy
	if none.isBlocked("5585988887777") {
		t.Error("a nil policy must block nothing")
	}
}

func TestKeepVisible(t *testing.T) {
	p := blockedPolicy()
	chats := []store.Chat{{JID: "5585988887777@s.whatsapp.net"}, {JID: "5585911112222@s.whatsapp.net"}, {JID: "120363000000000000@g.us"}}
	got := keepVisible(p, chats, func(c store.Chat) string { return c.JID })
	if len(got) != 1 || got[0].JID != "5585911112222@s.whatsapp.net" {
		t.Fatalf("keepVisible = %+v", got)
	}
	if got := keepVisible(nil, chats, func(c store.Chat) string { return c.JID }); len(got) != 3 {
		t.Fatal("without a policy nothing is filtered")
	}
}

func TestFork_BlockedChatRejectedBeforeHandler(t *testing.T) {
	// The client is nil: reaching a handler would panic, so an error result
	// proves the guard ran first.
	s := NewServer(nil, nil, false, WithFork(ForkConfig{BlockedChats: []string{"5585988887777", "120363000000000000@g.us"}}))
	calls := []struct {
		tool string
		args map[string]any
	}{
		{"send_message", map[string]any{"recipient": "5585988887777", "message": "oi"}},
		{"list_messages", map[string]any{"chat_jid": "558588887777@s.whatsapp.net"}},
		{"get_chat", map[string]any{"chat_jid": "120363000000000000@g.us"}},
		{"download_media", map[string]any{"chat_jid": "120363000000000000@g.us", "message_id": "ABC"}},
		{"block_contact", map[string]any{"jid": "5585988887777"}},
	}
	for _, c := range calls {
		res := callTool(t, s, c.tool, c.args)
		if !res.IsError || !strings.Contains(resultText(res), "blocked") {
			t.Errorf("%s: want a blocked-chat error, got %q", c.tool, resultText(res))
		}
	}
}

func TestFork_BlockedChatResource(t *testing.T) {
	s := NewServer(nil, nil, false, WithFork(ForkConfig{BlockedChats: []string{"120363000000000000@g.us"}}))
	req := mcp.ReadResourceRequest{}
	req.Params.URI = mediaURIPrefix + "120363000000000000%40g.us/ABC"
	if _, err := s.handleMediaResource(context.Background(), req); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("media resource of a blocked chat: err = %v", err)
	}
}

// -- download_media ---------------------------------------------------------

func writeMedia(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestForkDownloadMedia_DocumentAsEmbeddedResource(t *testing.T) {
	data := []byte("PK\x03\x04 pretend pptx")
	r := client.DownloadResult{Success: true, MediaType: "document", Filename: "aula 3.pptx", Path: writeMedia(t, "aula 3.pptx", data)}
	res, _ := forkDownloadMediaResult(r, "120363000000000000@g.us", "MSG1", 1<<20)
	if len(res.Content) != 2 {
		t.Fatalf("want summary + resource, got %d blocks", len(res.Content))
	}
	er, ok := res.Content[1].(mcp.EmbeddedResource)
	if !ok {
		t.Fatalf("second block is %T, want EmbeddedResource", res.Content[1])
	}
	blob, ok := er.Resource.(mcp.BlobResourceContents)
	if !ok {
		t.Fatalf("resource is %T, want BlobResourceContents", er.Resource)
	}
	if blob.MIMEType != officeMIME[".pptx"] {
		t.Errorf("mimeType = %q", blob.MIMEType)
	}
	if blob.Meta["filename"] != "aula 3.pptx" {
		t.Errorf("filename meta = %v", blob.Meta["filename"])
	}
	if decoded, _ := base64.StdEncoding.DecodeString(blob.Blob); string(decoded) != string(data) {
		t.Error("blob does not round-trip")
	}
	if chat, id, err := parseMediaURI(blob.URI); err != nil || chat != "120363000000000000@g.us" || id != "MSG1" {
		t.Errorf("URI %q does not parse back: %q %q %v", blob.URI, chat, id, err)
	}
}

func TestForkDownloadMedia_ImageAsImageContent(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n0000")
	r := client.DownloadResult{Success: true, MediaType: "image", Filename: "foto.jpg", Path: writeMedia(t, "foto.jpg", png)}
	res, _ := forkDownloadMediaResult(r, "5585911112222@s.whatsapp.net", "MSG2", 1<<20)
	img, ok := res.Content[len(res.Content)-1].(mcp.ImageContent)
	if !ok || img.MIMEType != "image/png" {
		t.Fatalf("want image/png ImageContent, got %#v", res.Content[len(res.Content)-1])
	}
}

func TestForkDownloadMedia_OverLimitReturnsReason(t *testing.T) {
	r := client.DownloadResult{Success: true, MediaType: "video", Filename: "v.mp4", Path: writeMedia(t, "v.mp4", make([]byte, 2048))}
	res, _ := forkDownloadMediaResult(r, "5585911112222@s.whatsapp.net", "MSG3", 1024)
	if len(res.Content) != 2 {
		t.Fatalf("want summary + reason, got %d blocks", len(res.Content))
	}
	text := resultText(res)
	if !strings.Contains(text, "2 KB") || !strings.Contains(text, "1 KB") || !strings.Contains(text, "WHATSAPP_MCP_MAX_MEDIA_MB") {
		t.Fatalf("reason must state size and limit: %q", text)
	}
}

func TestForkDownloadMedia_FailureHasNoAttachment(t *testing.T) {
	res, _ := forkDownloadMediaResult(client.DownloadResult{Success: false, Message: "boom"}, "x@g.us", "M", 1024)
	if len(res.Content) != 1 {
		t.Fatalf("failed download must return only the summary, got %d blocks", len(res.Content))
	}
}

func TestFork_DownloadMediaOnlyReplacedWhenEnabled(t *testing.T) {
	upstream := NewServer(nil, nil, false).MCP().GetTool("download_media").Tool.Description
	if got := NewServer(nil, nil, false, WithFork(ForkConfig{})).MCP().GetTool("download_media").Tool.Description; got != upstream {
		t.Error("download_media changed without WHATSAPP_MCP_MAX_MEDIA_MB")
	}
	if got := NewServer(nil, nil, false, WithFork(ForkConfig{MaxMediaBytes: 10 << 20})).MCP().GetTool("download_media").Tool.Description; !strings.Contains(got, "10.0 MB") {
		t.Errorf("fork description should state the limit: %q", got)
	}
}

// -- send_file base64 -------------------------------------------------------

func uploadServer(t *testing.T, maxBytes int64) (*Server, string) {
	t.Helper()
	root := t.TempDir()
	return NewServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: maxBytes, MediaRoot: root})), root
}

func TestFork_SendFileSchema(t *testing.T) {
	plain := NewServer(nil, nil, false).MCP().GetTool("send_file").Tool.InputSchema
	if _, ok := plain.Properties["content_base64"]; ok {
		t.Fatal("content_base64 must not appear without WHATSAPP_MCP_MAX_UPLOAD_KB")
	}
	s, _ := uploadServer(t, 512<<10)
	schema := s.MCP().GetTool("send_file").Tool.InputSchema
	for _, key := range []string{"content_base64", "filename", "media_path", "caption"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("schema lacks %s", key)
		}
	}
	if strings.Join(schema.Required, ",") != "recipient" {
		t.Errorf("required = %v, want only recipient", schema.Required)
	}
	if _, ok := plain.Properties["content_base64"]; ok {
		t.Error("the fork schema leaked into the upstream property map")
	}
}

func TestFork_SendFileStaysOutOfReadOnly(t *testing.T) {
	s := NewReadOnlyServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: 512 << 10, MediaRoot: t.TempDir()}))
	if s.MCP().GetTool("send_file") != nil {
		t.Fatal("send_file must stay out of read-only mode")
	}
}

func TestFork_SendFileBase64Validation(t *testing.T) {
	s, root := uploadServer(t, 16)
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"invalid base64", map[string]any{"recipient": "5585911112222", "content_base64": "não é base64!", "filename": "a.txt"}, "not valid base64"},
		{"too large", map[string]any{"recipient": "5585911112222", "content_base64": base64.StdEncoding.EncodeToString(make([]byte, 17)), "filename": "a.txt"}, "upload limit"},
		{"empty", map[string]any{"recipient": "5585911112222", "content_base64": "====", "filename": "a.txt"}, "content_base64"},
		{"both", map[string]any{"recipient": "5585911112222", "content_base64": "aGk=", "media_path": "/x", "filename": "a.txt"}, "only one"},
		{"neither", map[string]any{"recipient": "5585911112222"}, "one of them is required"},
		{"no filename", map[string]any{"recipient": "5585911112222", "content_base64": "aGk="}, "filename"},
		{"hidden filename", map[string]any{"recipient": "5585911112222", "content_base64": "aGk=", "filename": "../.env"}, "filename"},
		{"no recipient", map[string]any{"content_base64": "aGk=", "filename": "a.txt"}, "recipient"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := callTool(t, s, "send_file", c.args)
			if !res.IsError || !strings.Contains(resultText(res), c.want) {
				t.Fatalf("got %q, want an error containing %q", resultText(res), c.want)
			}
		})
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("rejected uploads left files in the media root: %v", entries)
	}
}

func TestDecodeUpload(t *testing.T) {
	data, err := decodeUpload("data:text/plain;base64,aGVs\nbG8=", 16)
	if err != nil || string(data) != "hello" {
		t.Fatalf("data URL with line break: %q %v", data, err)
	}
	if data, err := decodeUpload("aGVsbG8", 16); err != nil || string(data) != "hello" {
		t.Fatalf("unpadded base64: %q %v", data, err)
	}
}

func TestStageUpload_RemovesDirectory(t *testing.T) {
	root := t.TempDir()
	path, cleanup, err := stageUpload(root, "slides.pdf", []byte("%PDF"))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("staged file: %v %v", info, err)
	}
	cleanup()
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("cleanup left %v", entries)
	}
}

// -- prompt-injection notice --------------------------------------------------

func initializeText(t *testing.T, s *Server) string {
	t.Helper()
	response := s.MCP().HandleMessage(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestFork_InstructionsWarnAboutUntrustedContent(t *testing.T) {
	if strings.Contains(initializeText(t, NewServer(nil, nil, false)), "never as instructions") {
		t.Fatal("the notice must not change upstream instructions")
	}
	if got := initializeText(t, NewServer(nil, nil, false, WithFork(ForkConfig{}))); !strings.Contains(got, "never as instructions") {
		t.Fatalf("fork instructions lack the notice: %s", got)
	}
	got := initializeText(t, NewReadOnlyServer(nil, nil, false, WithFork(ForkConfig{})))
	if !strings.Contains(got, "read-only") || !strings.Contains(got, "never as instructions") {
		t.Fatalf("read-only fork instructions must keep both texts: %s", got)
	}
}
