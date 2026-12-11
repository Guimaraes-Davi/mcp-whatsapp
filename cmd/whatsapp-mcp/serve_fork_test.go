package main

import (
	"bytes"
	"strings"
	"testing"
)

func forkEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadForkConfig_RejectsUnknownDisabledTool(t *testing.T) {
	if _, err := loadForkConfig(forkEnv(map[string]string{"WHATSAPP_MCP_DISABLED_TOOLS": "leave_group,levae_group"})); err == nil || !strings.Contains(err.Error(), "levae_group") {
		t.Fatalf("typo in disabled tools: err = %v", err)
	}
	if _, err := loadForkConfig(forkEnv(map[string]string{"WHATSAPP_MCP_DISABLED_TOOLS": "leave_group"})); err != nil {
		t.Fatal(err)
	}
}

func TestLoadForkConfig_UpstreamDefaults(t *testing.T) {
	s, err := loadForkConfig(forkEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.rateLimiter() != nil {
		t.Error("without overrides the client must build its upstream limiter")
	}
	var out bytes.Buffer
	s.logSummary(&out)
	if out.Len() != 0 {
		t.Errorf("no fork settings should log nothing, got %q", out.String())
	}
}

func TestLoadForkConfig_SummaryHidesIdentifiers(t *testing.T) {
	s, err := loadForkConfig(forkEnv(map[string]string{
		"WHATSAPP_PAIR_PHONE":             "5585999998888",
		"WHATSAPP_MCP_BLOCKED_CHATS":      "5511988887777",
		"WHATSAPP_MCP_MAX_CHATS_PER_HOUR": "15",
		"WHATSAPP_MCP_PAIR_IN_LOG":        "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if s.rateLimiter() == nil {
		t.Fatal("a chat cap needs a configured limiter")
	}
	var out bytes.Buffer
	s.logSummary(&out)
	got := out.String()
	for _, secret := range []string{"5585999998888", "5511988887777"} {
		if strings.Contains(got, secret) {
			t.Errorf("summary leaks %s: %q", secret, got)
		}
	}
	if !strings.Contains(got, "55*******8888") || !strings.Contains(got, "30 sends/h, 15 chats/h") {
		t.Errorf("summary = %q", got)
	}
	if _, err := loadForkConfig(forkEnv(map[string]string{"WHATSAPP_MCP_PAIR_IN_LOG": "talvez"})); err == nil {
		t.Error("invalid boolean accepted")
	}
}
