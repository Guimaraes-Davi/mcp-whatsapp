// Package forkcfg reads the environment variables added by this fork
// (Guimaraes-Davi/mcp-whatsapp). Every variable is optional: with none of
// them set, the daemon behaves exactly as upstream (Sealjay/mcp-whatsapp).
// See FORK.md for the list and the reasons behind each one.
package forkcfg

import (
	"fmt"
	"strconv"
	"strings"
)

// Environment variable names.
const (
	EnvPairPhone       = "WHATSAPP_PAIR_PHONE"
	EnvAllowedHosts    = "WHATSAPP_MCP_ALLOWED_HOSTS"
	EnvMaxMediaMB      = "WHATSAPP_MCP_MAX_MEDIA_MB"
	EnvMaxUploadKB     = "WHATSAPP_MCP_MAX_UPLOAD_KB"
	EnvBlockedChats    = "WHATSAPP_MCP_BLOCKED_CHATS"
	EnvMaxSendsPerHour = "WHATSAPP_MCP_MAX_SENDS_PER_HOUR"
	EnvMaxChatsPerHour = "WHATSAPP_MCP_MAX_CHATS_PER_HOUR"
	EnvDisabledTools   = "WHATSAPP_MCP_DISABLED_TOOLS"
)

// Limits on the configurable values.
const (
	// MaxMediaMBLimit caps WHATSAPP_MCP_MAX_MEDIA_MB. Base64 adds a third,
	// so 50 MB of media is already a ~67 MB tool result.
	MaxMediaMBLimit = 50
	// MaxUploadKBLimit caps WHATSAPP_MCP_MAX_UPLOAD_KB. The daemon refuses
	// request bodies over 1 MiB (internal/daemon/server.go), and 700 KB of
	// file is ~933 KB of base64 plus the JSON-RPC envelope.
	MaxUploadKBLimit = 700
	// MaxPerHourLimit caps the two hourly send limits.
	MaxPerHourLimit = 1000
)

// Config is the parsed fork configuration. Zero values mean "keep the
// upstream behaviour".
type Config struct {
	// PairPhone is the account's phone number (digits only, country code
	// first). When set and the store is unpaired, serve requests a pairing
	// code and prints it to the log.
	PairPhone string
	// AllowedHosts are extra Host header names (without port) accepted by
	// the daemon, e.g. the compose service name a reverse proxy uses.
	AllowedHosts []string
	// MaxMediaBytes enables embedding any downloaded media in download_media
	// results up to this size. 0 keeps the upstream behaviour.
	MaxMediaBytes int64
	// MaxUploadBytes enables send_file's content_base64 argument for files up
	// to this size. 0 keeps the upstream schema (media_path only).
	MaxUploadBytes int64
	// BlockedChats are JIDs or phone numbers hidden from every tool.
	BlockedChats []string
	// MaxSendsPerHour overrides the limiter's hourly send cap (upstream: 30).
	MaxSendsPerHour int
	// MaxChatsPerHour caps distinct chats sent to in any trailing hour.
	// 0 means no distinct-chat cap (upstream).
	MaxChatsPerHour int
	// DisabledTools are tool names that are not registered.
	DisabledTools []string
}

// Load parses the fork variables through getenv (os.Getenv in production).
func Load(getenv func(string) string) (Config, error) {
	var cfg Config
	var err error

	if raw := strings.TrimSpace(getenv(EnvPairPhone)); raw != "" {
		cfg.PairPhone, err = parsePhone(raw)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", EnvPairPhone, err)
		}
	}
	if cfg.AllowedHosts, err = parseHosts(getenv(EnvAllowedHosts)); err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvAllowedHosts, err)
	}
	mb, err := parseBounded(getenv(EnvMaxMediaMB), 1, MaxMediaMBLimit)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvMaxMediaMB, err)
	}
	cfg.MaxMediaBytes = int64(mb) * 1024 * 1024
	kb, err := parseBounded(getenv(EnvMaxUploadKB), 1, MaxUploadKBLimit)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvMaxUploadKB, err)
	}
	cfg.MaxUploadBytes = int64(kb) * 1024
	if cfg.BlockedChats, err = parseBlockedChats(getenv(EnvBlockedChats)); err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvBlockedChats, err)
	}
	if cfg.MaxSendsPerHour, err = parseBounded(getenv(EnvMaxSendsPerHour), 1, MaxPerHourLimit); err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvMaxSendsPerHour, err)
	}
	if cfg.MaxChatsPerHour, err = parseBounded(getenv(EnvMaxChatsPerHour), 1, MaxPerHourLimit); err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvMaxChatsPerHour, err)
	}
	cfg.DisabledTools = splitList(getenv(EnvDisabledTools))
	return cfg, nil
}

// MaskPhone renders a phone number (or the user part of a JID) for logs:
// country code and the last four digits stay visible.
func MaskPhone(raw string) string {
	user, _, _ := strings.Cut(raw, "@")
	user, _, _ = strings.Cut(user, ":")
	if len(user) <= 6 {
		return strings.Repeat("*", len(user))
	}
	return user[:2] + strings.Repeat("*", len(user)-6) + user[len(user)-4:]
}

func parsePhone(raw string) (string, error) {
	digits := strings.TrimPrefix(raw, "+")
	for _, r := range digits {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("use digits only, country code first (e.g. 55 + area code + number)")
		}
	}
	if len(digits) < 10 || len(digits) > 15 || strings.HasPrefix(digits, "0") {
		return "", fmt.Errorf("expected 10 to 15 digits starting with the country code")
	}
	return digits, nil
}

func parseHosts(raw string) ([]string, error) {
	var hosts []string
	for _, h := range splitList(raw) {
		h = strings.ToLower(h)
		if strings.ContainsAny(h, ":/@ ?#[]*") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
			return nil, fmt.Errorf("%q is not a bare host name (no port, scheme or wildcard)", h)
		}
		hosts = append(hosts, h)
	}
	return hosts, nil
}

func parseBlockedChats(raw string) ([]string, error) {
	var out []string
	for _, entry := range splitList(raw) {
		entry = strings.ToLower(strings.TrimPrefix(entry, "+"))
		user, server, hasServer := strings.Cut(entry, "@")
		if user == "" || (hasServer && server == "") {
			return nil, fmt.Errorf("%q is neither a JID nor a phone number", entry)
		}
		if !hasServer {
			for _, r := range user {
				if r < '0' || r > '9' {
					return nil, fmt.Errorf("%q: phone numbers must be digits only", entry)
				}
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

func parseBounded(raw string, lo, hi int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("must be a whole number from %d to %d", lo, hi)
	}
	return n, nil
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
