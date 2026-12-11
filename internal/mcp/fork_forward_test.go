package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sealjay/mcp-whatsapp/internal/client"
	"github.com/sealjay/mcp-whatsapp/internal/security"
)

// fakeForwarder stands in for *client.Client: it serves one cached file and
// records what the send path received.
type fakeForwarder struct {
	download   client.DownloadResult
	mediaRoot  string
	sent       *client.SendMediaOptions
	sentBytes  []byte
	sentExists bool
}

func (f *fakeForwarder) DownloadWithMediaRetry(_ context.Context, _, _, _ string) client.DownloadResult {
	return f.download
}

func (f *fakeForwarder) ValidateMediaPath(p string) (string, error) {
	return security.ValidateMediaPath(p, f.mediaRoot)
}

func (f *fakeForwarder) SendMediaWithOptions(_ context.Context, opts client.SendMediaOptions) client.SendResult {
	f.sent = &opts
	data, err := os.ReadFile(opts.MediaPath)
	f.sentExists = err == nil
	f.sentBytes = data
	return client.SendResult{Success: true, Message: "Message sent to " + opts.Recipient, ID: "NEWID"}
}

func TestFork_ForwardMediaRegistration(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name string
		s    *Server
		want bool
	}{
		{"upstream", NewServer(nil, nil, false), false},
		{"fork without upload", NewServer(nil, nil, false, WithFork(ForkConfig{MediaRoot: root})), false},
		{"fork with upload", NewServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: 512 << 10, MediaRoot: root})), true},
		{"no media root", NewServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: 512 << 10})), false},
		{"read-only", NewReadOnlyServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: 512 << 10, MediaRoot: root})), false},
		{"forward_media disabled", NewServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: 512 << 10, MediaRoot: root, DisabledTools: []string{"forward_media"}})), false},
		{"send_file disabled", NewServer(nil, nil, false, WithFork(ForkConfig{MaxUploadBytes: 512 << 10, MediaRoot: root, DisabledTools: []string{"send_file"}})), false},
	}
	for _, c := range cases {
		if got := c.s.MCP().GetTool("forward_media") != nil; got != c.want {
			t.Errorf("%s: forward_media registered = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFork_ForwardMediaIsAKnownMutationTool(t *testing.T) {
	if !KnownTool("forward_media") {
		t.Fatal("WHATSAPP_MCP_DISABLED_TOOLS must accept forward_media")
	}
	s, _ := uploadServer(t, 512<<10)
	a := s.MCP().GetTool("forward_media").Tool.Annotations
	if a.ReadOnlyHint == nil || *a.ReadOnlyHint {
		t.Error("forward_media sends a message: readOnlyHint must be false")
	}
	if a.DestructiveHint == nil || *a.DestructiveHint {
		t.Error("forward_media is reversible like send_file: destructiveHint must be false")
	}
	for _, key := range []string{"chat_jid", "message_id", "recipient", "caption"} {
		if _, ok := s.MCP().GetTool("forward_media").Tool.InputSchema.Properties[key]; !ok {
			t.Errorf("forward_media schema lacks %q", key)
		}
	}
}

func TestFork_ForwardMediaValidation(t *testing.T) {
	s, _ := uploadServer(t, 512<<10)
	// The client is nil: any call that got past validation would panic.
	for _, args := range []map[string]any{
		{"message_id": "ABC", "recipient": "5585911112222"},
		{"chat_jid": "5585911112222", "recipient": "5585911112222"},
		{"chat_jid": "5585911112222", "message_id": "ABC"},
		{"chat_jid": "  ", "message_id": "ABC", "recipient": "5585911112222"},
	} {
		res := callTool(t, s, "forward_media", args)
		if !res.IsError || !strings.Contains(resultText(res), "required") {
			t.Errorf("%v: want a required-argument error, got %q", args, resultText(res))
		}
	}
}

func TestFork_ForwardMediaBlockedChats(t *testing.T) {
	s := NewServer(nil, nil, false, WithFork(ForkConfig{
		MaxUploadBytes: 512 << 10, MediaRoot: t.TempDir(), BlockedChats: []string{"5585988887777"},
	}))
	for _, args := range []map[string]any{
		{"chat_jid": "558588887777@s.whatsapp.net", "message_id": "ABC", "recipient": "5585911112222"},
		{"chat_jid": "5585911112222@s.whatsapp.net", "message_id": "ABC", "recipient": "5585988887777"},
	} {
		res := callTool(t, s, "forward_media", args)
		if !res.IsError || !strings.Contains(resultText(res), "blocked") {
			t.Errorf("%v: want a blocked-chat error, got %q", args, resultText(res))
		}
	}
}

func TestForwardMedia_SendsTheCachedFileUnderItsOwnNameAndCleansUp(t *testing.T) {
	root := t.TempDir()
	pdf := []byte("%PDF-1.4 pretend proposal")
	cached := writeMedia(t, "Proposta GStore.pdf", pdf)
	f := &fakeForwarder{
		download:  client.DownloadResult{Success: true, MediaType: "document", Filename: "Proposta GStore.pdf", Path: cached},
		mediaRoot: root,
	}
	r, err := forwardMedia(context.Background(), f, root, forwardArgs{
		ChatJID: "557599990000@s.whatsapp.net", MessageID: "SRC1", Recipient: "5575988880000", Caption: "segue",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Success || r.ID != "NEWID" {
		t.Fatalf("unexpected result %+v", r)
	}
	if f.sent == nil {
		t.Fatal("the send path was not called")
	}
	if got := filepath.Base(f.sent.MediaPath); got != "Proposta GStore.pdf" {
		t.Errorf("sent file name = %q, want the original name", got)
	}
	if !strings.HasPrefix(f.sent.MediaPath, root+string(os.PathSeparator)) {
		t.Errorf("staged copy %q is not under the media root %q", f.sent.MediaPath, root)
	}
	if !f.sentExists || string(f.sentBytes) != string(pdf) {
		t.Error("the send path did not receive the cached bytes")
	}
	if f.sent.Recipient != "5575988880000" || f.sent.Caption != "segue" || f.sent.ViewOnce {
		t.Errorf("send options = %+v", *f.sent)
	}
	if _, err := os.Stat(filepath.Dir(f.sent.MediaPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("staging directory was not removed: %v", err)
	}
	if _, err := os.Stat(cached); err != nil {
		t.Errorf("the cached original must stay: %v", err)
	}
}

func TestForwardMedia_ImageWithoutFileNameKeepsItsExtension(t *testing.T) {
	root := t.TempDir()
	cached := writeMedia(t, "image_ab12.jpg", []byte("\xff\xd8\xff pretend jpeg"))
	f := &fakeForwarder{download: client.DownloadResult{Success: true, MediaType: "image", Path: cached}, mediaRoot: root}
	if _, err := forwardMedia(context.Background(), f, root, forwardArgs{ChatJID: "x@s.whatsapp.net", MessageID: "M", Recipient: "5575988880000"}); err != nil {
		t.Fatal(err)
	}
	if got := filepath.Base(f.sent.MediaPath); got != "image_ab12.jpg" {
		t.Errorf("sent file name = %q", got)
	}
}

func TestForwardMedia_DownloadFailureSendsNothing(t *testing.T) {
	root := t.TempDir()
	f := &fakeForwarder{download: client.DownloadResult{Success: false, Message: "message not found"}, mediaRoot: root}
	_, err := forwardMedia(context.Background(), f, root, forwardArgs{ChatJID: "x@s.whatsapp.net", MessageID: "M", Recipient: "5575988880000"})
	if err == nil || !strings.Contains(err.Error(), "message not found") {
		t.Fatalf("want the download reason, got %v", err)
	}
	if f.sent != nil {
		t.Fatal("nothing may be sent when the download fails")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("media root should stay empty, has %d entries", len(entries))
	}
}
