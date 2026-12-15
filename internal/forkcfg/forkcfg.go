// Package forkcfg reads the environment variables added by this fork
// (Guimaraes-Davi/mcp-whatsapp). Every variable is optional: with none of
// them set, the daemon behaves exactly as upstream (Sealjay/mcp-whatsapp).
// See FORK.md for the list and the reasons behind each one.
package forkcfg

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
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

	EnvUploadOrigin   = "WHATSAPP_MCP_UPLOAD_ORIGIN"
	EnvUploadAddr     = "WHATSAPP_MCP_UPLOAD_ADDR"
	EnvUploadMaxMB    = "WHATSAPP_MCP_UPLOAD_MAX_MB"
	EnvUploadQuotaMB  = "WHATSAPP_MCP_UPLOAD_QUOTA_MB"
	EnvUploadTTLHours = "WHATSAPP_MCP_UPLOAD_TTL_HOURS"
)

// Upload-link defaults and limits. WhatsApp takes videos up to 100 MB and
// documents up to 2 GB; the quota protects a disk shared with other projects.
const (
	DefaultUploadAddr     = "0.0.0.0:8768"
	DefaultUploadMaxMB    = 100
	UploadMaxMBLimit      = 2048
	DefaultUploadQuotaMB  = 1024
	UploadQuotaMBLimit    = 102400
	DefaultUploadTTLHours = 24
	UploadTTLHoursLimit   = 720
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

	// UploadOrigin ("https://host") turns on upload links; "" keeps them off.
	UploadOrigin string
	// UploadHost is the exact Host header the upload listener accepts.
	UploadHost string
	// UploadAddr is the upload listener's bind address.
	UploadAddr string
	// UploadMaxBytes caps one uploaded file.
	UploadMaxBytes int64
	// UploadQuotaBytes caps all uploaded files together.
	UploadQuotaBytes int64
	// UploadTTL is how long an uploaded file is kept.
	UploadTTL time.Duration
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
	if err := loadUploads(getenv, &cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// loadUploads parses the upload-link variables. The four tuning variables
// are range-checked even without the origin, so a typo fails at boot, but
// only the origin turns the feature on: docker-compose always passes the
// defaults.
func loadUploads(getenv func(string) string, cfg *Config) error {
	addr, maxMB, quotaMB, hours, err := parseUploadTuning(getenv)
	if err != nil {
		return err
	}
	raw := strings.TrimSpace(getenv(EnvUploadOrigin))
	// docker-compose renders "https://${UPLOAD_DOMAIN:-}" as a bare scheme
	// when the domain is empty: that means "off".
	if raw == "" || raw == "https://" {
		return nil
	}
	origin, host, err := parseOrigin(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", EnvUploadOrigin, err)
	}
	cfg.UploadOrigin, cfg.UploadHost = origin, host

	cfg.UploadAddr = addr
	cfg.UploadMaxBytes = int64(maxMB) << 20
	cfg.UploadQuotaBytes = int64(quotaMB) << 20
	cfg.UploadTTL = time.Duration(hours) * time.Hour
	return nil
}

func parseUploadTuning(getenv func(string) string) (addr string, maxMB, quotaMB, hours int, err error) {
	addr = strings.TrimSpace(getenv(EnvUploadAddr))
	if addr == "" {
		addr = DefaultUploadAddr
	}
	if h, port, perr := net.SplitHostPort(addr); perr != nil || port == "" || strings.ContainsAny(h, "/ ") {
		return "", 0, 0, 0, fmt.Errorf("%s: expected host:port, e.g. %s", EnvUploadAddr, DefaultUploadAddr)
	}
	if maxMB, err = parseBoundedDefault(getenv(EnvUploadMaxMB), 1, UploadMaxMBLimit, DefaultUploadMaxMB); err != nil {
		return "", 0, 0, 0, fmt.Errorf("%s: %w", EnvUploadMaxMB, err)
	}
	if quotaMB, err = parseBoundedDefault(getenv(EnvUploadQuotaMB), 1, UploadQuotaMBLimit, DefaultUploadQuotaMB); err != nil {
		return "", 0, 0, 0, fmt.Errorf("%s: %w", EnvUploadQuotaMB, err)
	}
	if quotaMB < maxMB {
		return "", 0, 0, 0, fmt.Errorf("%s (%d) must be at least %s (%d)", EnvUploadQuotaMB, quotaMB, EnvUploadMaxMB, maxMB)
	}
	if hours, err = parseBoundedDefault(getenv(EnvUploadTTLHours), 1, UploadTTLHoursLimit, DefaultUploadTTLHours); err != nil {
		return "", 0, 0, 0, fmt.Errorf("%s: %w", EnvUploadTTLHours, err)
	}
	return addr, maxMB, quotaMB, hours, nil
}

// parseOrigin accepts "https://host" or "https://host:port" with nothing
// after it, and returns the canonical origin and the Host header to match.
func parseOrigin(raw string) (origin, host string, err error) {
	u, perr := url.Parse(raw)
	if perr != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", fmt.Errorf("%q must be https://host with no path, e.g. https://files.example.com", raw)
	}
	host = strings.ToLower(u.Host)
	name := u.Hostname()
	if name == "" || strings.ContainsAny(name, "*@ ") || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return "", "", fmt.Errorf("%q has no valid host name", raw)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", "", fmt.Errorf("%q has an invalid port", raw)
		}
	}
	return "https://" + host, host, nil
}

func parseBoundedDefault(raw string, lo, hi, def int) (int, error) {
	if strings.TrimSpace(raw) == "" {
		return def, nil
	}
	return parseBounded(raw, lo, hi)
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
