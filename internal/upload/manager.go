// Package upload implements this fork's upload links (Guimaraes-Davi/mcp-whatsapp):
// an MCP client creates a single-use link with create_upload_link, a sandbox
// without the bearer token PUTs the raw file to it with curl, and send_file
// sends the stored file by its media_path. Files live under
// <media root>/.uploads/<id>/<name> until they expire or are deleted.
// See FORK.md.
package upload

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sealjay/mcp-whatsapp/internal/security"
)

const (
	// DirName is the uploads directory under the media root.
	DirName = ".uploads"
	// LinkTTL is how long a link stays usable before its upload starts.
	LinkTTL = 15 * time.Minute
	// MaxPendingLinks caps unused links held in memory.
	MaxPendingLinks = 32
	// MaxConcurrentUploads caps uploads in progress.
	MaxConcurrentUploads = 2

	metaName      = ".meta.json"
	partialSuffix = ".partial"
	maxNameBytes  = 200
	tokenBytes    = 32
)

// Config configures a Manager.
type Config struct {
	// MediaRoot is the daemon's media root; uploads go to MediaRoot/.uploads.
	MediaRoot string
	// Origin is the public origin of the upload listener ("https://host").
	Origin string
	// Host is the exact Host header the listener accepts.
	Host string
	// MaxBytes caps one file; QuotaBytes caps all files together.
	MaxBytes, QuotaBytes int64
	// TTL is how long a stored file is kept.
	TTL time.Duration
	// Logf receives one line per event; never a token or a file name.
	Logf func(format string, args ...any)
	// Now is the clock (time.Now when nil).
	Now func() time.Time
}

// Link is what create_upload_link returns.
type Link struct {
	UploadURL string    `json:"upload_url"`
	ExpiresAt time.Time `json:"expires_at"`
	MaxBytes  int64     `json:"max_bytes"`
	UploadID  string    `json:"upload_id"`
	Filename  string    `json:"filename"`
	MediaPath string    `json:"media_path"`
	Command   string    `json:"command"`
}

// Info describes one stored file.
type Info struct {
	UploadID   string    `json:"upload_id"`
	Filename   string    `json:"filename"`
	Size       int64     `json:"size"`
	SHA256     string    `json:"sha256"`
	UploadedAt time.Time `json:"uploaded_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	MediaPath  string    `json:"media_path"`
}

// Listing is what list_uploads returns.
type Listing struct {
	Uploads    []Info `json:"uploads"`
	UsedBytes  int64  `json:"used_bytes"`
	QuotaBytes int64  `json:"quota_bytes"`
	MaxBytes   int64  `json:"max_bytes"`
}

type pendingLink struct {
	hash     [32]byte
	id       string
	filename string
	expires  time.Time
}

// Manager owns the uploads directory, the pending links and the quota.
type Manager struct {
	cfg Config
	dir string // resolved <media root>/.uploads

	mu       sync.Mutex
	links    []*pendingLink
	inflight map[string]int64 // upload id -> bytes reserved
	sem      chan struct{}
}

// New prepares the uploads directory and removes interrupted and expired
// uploads. Call it before the listener accepts requests.
func New(cfg Config) (*Manager, error) {
	if cfg.MediaRoot == "" || cfg.Origin == "" || cfg.Host == "" || cfg.MaxBytes <= 0 || cfg.QuotaBytes <= 0 || cfg.TTL <= 0 {
		return nil, errors.New("upload: incomplete configuration")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if err := os.MkdirAll(cfg.MediaRoot, 0o755); err != nil {
		return nil, fmt.Errorf("upload: media root: %w", err)
	}
	root, err := filepath.EvalSymlinks(cfg.MediaRoot)
	if err != nil {
		return nil, fmt.Errorf("upload: media root: %w", err)
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, fmt.Errorf("upload: media root: %w", err)
	}
	dir := filepath.Join(root, DirName)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("upload: %w", err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, errors.New("upload: " + dir + " must be a directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("upload: %w", err)
	}
	m := &Manager{
		cfg:      cfg,
		dir:      dir,
		inflight: map[string]int64{},
		sem:      make(chan struct{}, MaxConcurrentUploads),
	}
	if err := m.Sweep(); err != nil {
		return nil, err
	}
	return m, nil
}

// Dir is the resolved uploads directory.
func (m *Manager) Dir() string { return m.dir }

// MaxBytes is the per-file limit.
func (m *Manager) MaxBytes() int64 { return m.cfg.MaxBytes }

// CreateLink validates filename (and size, when known) and returns a
// single-use upload link. size 0 means unknown.
func (m *Manager) CreateLink(filename string, size int64) (Link, error) {
	if err := ValidateFilename(filename); err != nil {
		return Link{}, err
	}
	if size < 0 {
		return Link{}, errors.New("size_bytes: must not be negative")
	}
	if size > m.cfg.MaxBytes {
		return Link{}, fmt.Errorf("size_bytes: %s is above the %s per-file limit (WHATSAPP_MCP_UPLOAD_MAX_MB)", human(size), human(m.cfg.MaxBytes))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.cfg.Now()
	m.pruneLocked(now)
	free, err := m.freeLocked()
	if err != nil {
		return Link{}, err
	}
	if free <= 0 {
		return Link{}, fmt.Errorf("the upload quota (%s) is full; delete files with delete_upload or wait for them to expire", human(m.cfg.QuotaBytes))
	}
	if size > free {
		return Link{}, fmt.Errorf("size_bytes: %s does not fit in the %s left of the upload quota; delete files with delete_upload first", human(size), human(free))
	}
	if len(m.links) >= MaxPendingLinks {
		return Link{}, fmt.Errorf("too many unused upload links (%d); use or let them expire (%s) first", MaxPendingLinks, LinkTTL)
	}
	token, err := randomString(tokenBytes, base64.RawURLEncoding.EncodeToString)
	if err != nil {
		return Link{}, err
	}
	id, err := randomString(16, hex.EncodeToString)
	if err != nil {
		return Link{}, err
	}
	l := &pendingLink{hash: sha256.Sum256([]byte(token)), id: id, filename: filename, expires: now.Add(LinkTTL)}
	m.links = append(m.links, l)
	url := m.cfg.Origin + "/u/" + token
	return Link{
		UploadURL: url,
		ExpiresAt: l.expires.UTC(),
		MaxBytes:  min(m.cfg.MaxBytes, free),
		UploadID:  id,
		Filename:  filename,
		MediaPath: m.mediaPath(id, filename),
		Command:   "curl --fail-with-body -T '<path of the local file>' '" + url + "'",
	}, nil
}

// ValidateFilename accepts a plain file name with an extension.
func ValidateFilename(name string) error {
	switch {
	case name == "":
		return errors.New("filename: required")
	case len(name) > maxNameBytes || !utf8.ValidString(name):
		return fmt.Errorf("filename: at most %d bytes of UTF-8", maxNameBytes)
	case strings.ContainsAny(name, `/\`) || security.SafeFilenameOr(name, "") != name:
		return errors.New("filename: a plain file name without directories or control characters")
	case strings.HasPrefix(name, "."):
		return errors.New("filename: must not start with a dot")
	case strings.HasSuffix(name, partialSuffix):
		return errors.New("filename: the .partial extension is reserved")
	}
	ext := filepath.Ext(name)
	if len(ext) < 2 || strings.TrimSpace(ext[1:]) == "" || strings.TrimSpace(strings.TrimSuffix(name, ext)) == "" {
		return errors.New("filename: needs an extension (e.g. .pdf, .xlsx, .mp4); WhatsApp uses it to pick the message type")
	}
	return nil
}

// List returns the stored files, oldest first, and the quota usage.
func (m *Manager) List() (Listing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	infos, err := m.readAllLocked()
	if err != nil {
		return Listing{}, err
	}
	used := m.reservedLocked()
	for _, in := range infos {
		used += in.Size
	}
	return Listing{Uploads: infos, UsedBytes: used, QuotaBytes: m.cfg.QuotaBytes, MaxBytes: m.cfg.MaxBytes}, nil
}

// ErrNotFound is returned for an unknown upload id.
var ErrNotFound = errors.New("no stored upload with that upload_id")

// Delete removes one stored file.
func (m *Manager) Delete(id string) (Info, error) {
	if !validID(id) {
		return Info{}, ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, busy := m.inflight[id]; busy {
		return Info{}, errors.New("that upload is still in progress")
	}
	info, err := m.readMetaLocked(id)
	if err != nil {
		return Info{}, ErrNotFound
	}
	if err := m.removeLocked(id); err != nil {
		return Info{}, err
	}
	m.cfg.Logf("upload %s: deleted (%d bytes): requested", id, info.Size)
	return info, nil
}

// DeleteAll removes every stored file that is not being uploaded.
func (m *Manager) DeleteAll() ([]Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	infos, err := m.readAllLocked()
	if err != nil {
		return nil, err
	}
	var done []Info
	for _, info := range infos {
		if err := m.removeLocked(info.UploadID); err != nil {
			return done, err
		}
		m.cfg.Logf("upload %s: deleted (%d bytes): requested", info.UploadID, info.Size)
		done = append(done, info)
	}
	return done, nil
}

// Owns reports the upload id when path (already resolved, as
// ValidateMediaPath returns it) is exactly a stored file
// .uploads/<id>/<name>.
func (m *Manager) Owns(path string) (string, bool) {
	rel, err := filepath.Rel(m.dir, filepath.Clean(path))
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 2 || !validID(parts[0]) || ValidateFilename(parts[1]) != nil {
		return "", false
	}
	return parts[0], true
}

// Sweep removes expired uploads and anything an interrupted upload left
// behind (a directory without valid metadata, a .partial file). In-flight
// uploads are skipped, so the same rules serve at boot and every 10 minutes.
func (m *Manager) Sweep() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.cfg.Now()
	m.pruneLocked(now)
	root, err := os.OpenRoot(m.dir)
	if err != nil {
		return fmt.Errorf("upload cleanup: %w", err)
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("upload cleanup: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if _, busy := m.inflight[name]; busy {
			continue
		}
		reason := ""
		var size int64
		info, merr := m.readMetaLocked(name)
		switch {
		case !e.IsDir() || !validID(name):
			reason = "unexpected entry"
		case merr != nil:
			reason = "interrupted upload"
		case !now.Before(info.ExpiresAt):
			reason, size = "expired", info.Size
		}
		if reason == "" {
			continue
		}
		if err := root.RemoveAll(name); err != nil {
			return fmt.Errorf("upload cleanup: %w", err)
		}
		label := name
		if !validID(name) {
			label = "(invalid id)"
		}
		m.cfg.Logf("upload %s: removed (%d bytes): %s", label, size, reason)
	}
	return nil
}

// lookupLocked finds the link for token, comparing against every pending
// link in constant time.
func (m *Manager) lookupLocked(token string, now time.Time) *pendingLink {
	m.pruneLocked(now)
	h := sha256.Sum256([]byte(token))
	var found *pendingLink
	for _, l := range m.links {
		if subtle.ConstantTimeCompare(h[:], l.hash[:]) == 1 {
			found = l
		}
	}
	return found
}

func (m *Manager) spendLocked(l *pendingLink) {
	for i, x := range m.links {
		if x == l {
			m.links = append(m.links[:i], m.links[i+1:]...)
			return
		}
	}
}

func (m *Manager) pruneLocked(now time.Time) {
	kept := m.links[:0]
	for _, l := range m.links {
		if now.Before(l.expires) {
			kept = append(kept, l)
		}
	}
	m.links = kept
}

func (m *Manager) reservedLocked() int64 {
	var n int64
	for _, r := range m.inflight {
		n += r
	}
	return n
}

// freeLocked is the quota left after stored files and in-flight reservations.
func (m *Manager) freeLocked() (int64, error) {
	infos, err := m.readAllLocked()
	if err != nil {
		return 0, err
	}
	used := m.reservedLocked()
	for _, in := range infos {
		used += in.Size
	}
	return m.cfg.QuotaBytes - used, nil
}

func (m *Manager) readAllLocked() ([]Info, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, fmt.Errorf("upload: %w", err)
	}
	var out []Info
	for _, e := range entries {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		if _, busy := m.inflight[e.Name()]; busy {
			continue
		}
		if info, err := m.readMetaLocked(e.Name()); err == nil {
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UploadedAt.Before(out[j].UploadedAt) })
	return out, nil
}

func (m *Manager) readMetaLocked(id string) (Info, error) {
	if !validID(id) {
		return Info{}, ErrNotFound
	}
	root, err := os.OpenRoot(filepath.Join(m.dir, id))
	if err != nil {
		return Info{}, err
	}
	defer root.Close()
	data, err := root.ReadFile(metaName)
	if err != nil {
		return Info{}, err
	}
	var info Info
	if err := json.Unmarshal(data, &info); err != nil || info.UploadID != id || ValidateFilename(info.Filename) != nil {
		return Info{}, errors.New("invalid upload metadata")
	}
	st, err := root.Stat(info.Filename)
	if err != nil || !st.Mode().IsRegular() || st.Size() != info.Size {
		return Info{}, errors.New("stored file missing or changed")
	}
	info.MediaPath = m.mediaPath(id, info.Filename)
	return info, nil
}

func (m *Manager) removeLocked(id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	root, err := os.OpenRoot(m.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(id)
}

func (m *Manager) mediaPath(id, filename string) string {
	return filepath.Join(m.dir, id, filename)
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

func validToken(token string) bool {
	if len(token) != base64.RawURLEncoding.EncodedLen(tokenBytes) {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return err == nil
}

func randomString(n int, enc func([]byte) string) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("upload: random: %w", err)
	}
	return enc(b), nil
}

func human(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}
