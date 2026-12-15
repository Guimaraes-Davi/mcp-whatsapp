package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func uploadEnv(extra map[string]string) map[string]string {
	m := map[string]string{
		"WHATSAPP_MCP_UPLOAD_ORIGIN":    "https://zap-arquivos.example.com",
		"WHATSAPP_MCP_UPLOAD_ADDR":      "127.0.0.1:0",
		"WHATSAPP_MCP_UPLOAD_MAX_MB":    "5",
		"WHATSAPP_MCP_UPLOAD_QUOTA_MB":  "10",
		"WHATSAPP_MCP_UPLOAD_TTL_HOURS": "2",
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestStartUploads_Off(t *testing.T) {
	cases := map[string]struct {
		env      map[string]string
		readOnly bool
		log      string
	}{
		"no origin": {env: nil},
		"read-only": {env: uploadEnv(nil), readOnly: true, log: "read-only"},
		"disabled":  {env: uploadEnv(map[string]string{"WHATSAPP_MCP_DISABLED_TOOLS": "create_upload_link"}), log: "disabled"},
	}
	for name, c := range cases {
		s, err := loadForkConfig(forkEnv(c.env))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var out bytes.Buffer
		ctx, cancel := context.WithCancel(context.Background())
		m, stop, err := s.startUploads(ctx, cancel, c.readOnly, t.TempDir(), &out)
		if err != nil || m != nil {
			t.Errorf("%s: manager %v err %v", name, m, err)
		}
		_ = stop()
		cancel()
		if c.log != "" && !strings.Contains(out.String(), c.log) {
			t.Errorf("%s: log %q", name, out.String())
		}
	}
}

func TestStartUploads_ServesPut(t *testing.T) {
	s, err := loadForkConfig(forkEnv(uploadEnv(nil)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, stop, err := s.startUploads(ctx, cancel, false, t.TempDir(), &out)
	if err != nil || m == nil {
		t.Fatalf("start: %v", err)
	}
	line := out.String()
	if !strings.Contains(line, "upload links: listening on 127.0.0.1:") {
		t.Fatalf("log: %q", line)
	}
	addr := strings.Fields(strings.SplitN(line, "listening on ", 2)[1])[0]
	link, err := m.CreateLink("planilha.xlsx", 0)
	if err != nil {
		t.Fatal(err)
	}
	path := link.UploadURL[strings.Index(link.UploadURL, "/u/"):]
	req, _ := http.NewRequest(http.MethodPut, "http://"+addr+path, strings.NewReader("conteudo"))
	req.Host = "zap-arquivos.example.com"
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var res struct {
		MediaPath string `json:"media_path"`
		Size      int64  `json:"size"`
	}
	if resp.StatusCode != http.StatusCreated || json.Unmarshal(body, &res) != nil || res.Size != 8 || res.MediaPath != link.MediaPath {
		t.Fatalf("PUT: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(out.String(), path[3:]) || strings.Contains(out.String(), "planilha") {
		t.Errorf("log leaks the token or the file name: %q", out.String())
	}
	if err := stop(); err != nil {
		t.Errorf("stop: %v", err)
	}
}

func TestLogSummary_Uploads(t *testing.T) {
	s, err := loadForkConfig(forkEnv(uploadEnv(map[string]string{"WHATSAPP_MCP_DISABLED_TOOLS": "delete_upload,list_uploads"})))
	if err != nil {
		t.Fatalf("new tool names must be accepted in DISABLED_TOOLS: %v", err)
	}
	var out bytes.Buffer
	s.logSummary(&out)
	want := "upload links via https://zap-arquivos.example.com (5 MB/file, quota 10 MB, kept 2h, listener 127.0.0.1:0)"
	if !strings.Contains(out.String(), want) {
		t.Errorf("summary %q lacks %q", out.String(), want)
	}
}
