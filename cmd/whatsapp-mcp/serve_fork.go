package main

// Fork wiring for serve (Guimaraes-Davi/mcp-whatsapp). See FORK.md.

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/sealjay/mcp-whatsapp/internal/forkcfg"
	mcpsrv "github.com/sealjay/mcp-whatsapp/internal/mcp"
	"github.com/sealjay/mcp-whatsapp/internal/ratelimit"
	"github.com/sealjay/mcp-whatsapp/internal/upload"
)

// envPairInLog turns on pairing from the log without a phone number: the
// daemon prints the QR as text and renews expired sessions.
const envPairInLog = "WHATSAPP_MCP_PAIR_IN_LOG"

type forkSettings struct {
	forkcfg.Config
	pairInLog bool
}

func loadForkConfig(getenv func(string) string) (forkSettings, error) {
	cfg, err := forkcfg.Load(getenv)
	if err != nil {
		return forkSettings{}, err
	}
	for _, name := range cfg.DisabledTools {
		if !mcpsrv.KnownTool(name) {
			return forkSettings{}, fmt.Errorf("%s: unknown tool %q", forkcfg.EnvDisabledTools, name)
		}
	}
	s := forkSettings{Config: cfg}
	if raw := strings.TrimSpace(getenv(envPairInLog)); raw != "" {
		if s.pairInLog, err = strconv.ParseBool(raw); err != nil {
			return forkSettings{}, fmt.Errorf("%s must be a boolean (for example, 1 or 0)", envPairInLog)
		}
	}
	return s, nil
}

// rateLimiter returns nil (the client's upstream default) unless a limit
// override is set.
func (s forkSettings) rateLimiter() *ratelimit.Limiter {
	if s.MaxSendsPerHour == 0 && s.MaxChatsPerHour == 0 {
		return nil
	}
	return ratelimit.New(ratelimit.DefaultConfig().WithOverrides(s.MaxSendsPerHour, s.MaxChatsPerHour))
}

func (s forkSettings) mcpConfig(mediaRoot string, uploads *upload.Manager) mcpsrv.ForkConfig {
	return mcpsrv.ForkConfig{
		BlockedChats:   s.BlockedChats,
		DisabledTools:  s.DisabledTools,
		MaxMediaBytes:  s.MaxMediaBytes,
		MaxUploadBytes: s.MaxUploadBytes,
		MediaRoot:      mediaRoot,
		Uploads:        uploads,
		UploadTTLHours: int(s.UploadTTL.Hours()),
	}
}

// logSummary prints which fork settings are active, without values that
// identify anyone (blocked chats are counted, the phone is masked).
func (s forkSettings) logSummary(w io.Writer) {
	var parts []string
	if s.PairPhone != "" {
		parts = append(parts, "pairing code for "+forkcfg.MaskPhone(s.PairPhone))
	} else if s.pairInLog {
		parts = append(parts, "pairing QR in log")
	}
	if len(s.AllowedHosts) > 0 {
		parts = append(parts, "extra hosts "+strings.Join(s.AllowedHosts, ","))
	}
	if s.MaxMediaBytes > 0 {
		parts = append(parts, fmt.Sprintf("media up to %d MB in results", s.MaxMediaBytes>>20))
	}
	if s.MaxUploadBytes > 0 {
		parts = append(parts, fmt.Sprintf("base64 uploads up to %d KB", s.MaxUploadBytes>>10))
	}
	if n := len(s.BlockedChats); n > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked chat(s)", n))
	}
	if s.MaxSendsPerHour > 0 || s.MaxChatsPerHour > 0 {
		cfg := ratelimit.DefaultConfig().WithOverrides(s.MaxSendsPerHour, s.MaxChatsPerHour)
		chats := "no chat cap"
		if cfg.MaxChatsPerHour > 0 {
			chats = fmt.Sprintf("%d chats/h", cfg.MaxChatsPerHour)
		}
		parts = append(parts, fmt.Sprintf("%d sends/h, %s", cfg.MaxSendsPerHour, chats))
	}
	if n := len(s.DisabledTools); n > 0 {
		parts = append(parts, fmt.Sprintf("%d disabled tool(s)", n))
	}
	if s.UploadOrigin != "" {
		parts = append(parts, fmt.Sprintf("upload links via %s (%d MB/file, quota %d MB, kept %dh, listener %s)",
			s.UploadOrigin, s.UploadMaxBytes>>20, s.UploadQuotaBytes>>20, int(s.UploadTTL.Hours()), s.UploadAddr))
	}
	if len(parts) > 0 {
		fmt.Fprintf(w, "fork settings: %s\n", strings.Join(parts, "; "))
	}
}
