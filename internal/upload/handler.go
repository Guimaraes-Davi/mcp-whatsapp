package upload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	// ReadIdleTimeout ends an upload that sends no bytes for this long.
	ReadIdleTimeout = 60 * time.Second
	// MaxUploadDuration caps one upload, however slow the connection.
	MaxUploadDuration = 2 * time.Hour
	// SweepInterval is how often expired files are removed.
	SweepInterval = 10 * time.Minute

	readHeaderTimeout = 10 * time.Second
	maxHeaderBytes    = 8 << 10
	responseTimeout   = 30 * time.Second
)

// notFoundBody is the single response for every request that is not a PUT
// with a live token on the configured host, so the answer reveals nothing.
const notFoundBody = "404 page not found\n"

func notFound(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, notFoundBody)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// Result is the 201 body of a finished upload.
type Result struct {
	UploadID  string    `json:"upload_id"`
	Filename  string    `json:"filename"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	MediaPath string    `json:"media_path"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ServeHTTP accepts only PUT /u/{token} on the configured Host.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Host, m.cfg.Host) || r.Method != http.MethodPut || !strings.HasPrefix(r.URL.Path, "/u/") {
		notFound(w)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, "/u/")
	if !validToken(token) {
		notFound(w)
		return
	}
	// Busy is decided before the token is looked at, so it says nothing
	// about the token.
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	default:
		writeError(w, http.StatusServiceUnavailable, "two uploads are already in progress; try again in a moment")
		return
	}

	m.mu.Lock()
	now := m.cfg.Now()
	link := m.lookupLocked(token, now)
	if link == nil {
		m.mu.Unlock()
		notFound(w)
		return
	}
	free, err := m.freeLocked()
	if err != nil {
		m.mu.Unlock()
		writeError(w, http.StatusInternalServerError, "cannot read the uploads directory")
		return
	}
	limit := min(m.cfg.MaxBytes, free)
	switch {
	case limit <= 0:
		m.mu.Unlock()
		writeError(w, http.StatusRequestEntityTooLarge, "the upload quota is full; delete files with delete_upload first (the link stays valid)")
		return
	case r.ContentLength > limit:
		// Refused before the link is spent, so the client can shrink the
		// file and retry with the same link.
		m.mu.Unlock()
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the file is %s; at most %s fits (per-file limit or free quota); the link stays valid", human(r.ContentLength), human(limit)))
		return
	case r.ContentLength == 0:
		m.mu.Unlock()
		writeError(w, http.StatusBadRequest, "the file is empty; the link stays valid")
		return
	}
	m.spendLocked(link)
	m.inflight[link.id] = limit
	m.mu.Unlock()

	res, status, msg := m.store(w, r, link, limit)

	m.mu.Lock()
	delete(m.inflight, link.id)
	m.mu.Unlock()

	if status != http.StatusCreated {
		m.cfg.Logf("upload %s: failed: %s", link.id, msg)
		writeError(w, status, msg+"; create a new link to try again")
		return
	}
	m.cfg.Logf("upload %s: stored %d bytes", link.id, res.Size)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(responseTimeout))
	writeJSON(w, http.StatusCreated, res)
}

// store streams the body to .uploads/<id>/<name>.partial, then fsyncs and
// renames it and writes the metadata. On any failure the directory is
// removed.
func (m *Manager) store(w http.ResponseWriter, r *http.Request, link *pendingLink, limit int64) (Result, int, string) {
	root, err := os.OpenRoot(m.dir)
	if err != nil {
		return Result{}, http.StatusInternalServerError, "cannot open the uploads directory"
	}
	defer root.Close()
	if err := root.Mkdir(link.id, 0o700); err != nil {
		return Result{}, http.StatusInternalServerError, "cannot create the upload directory"
	}
	ok := false
	defer func() {
		if !ok {
			_ = root.RemoveAll(link.id)
		}
	}()
	partial := path.Join(link.id, link.filename+partialSuffix)
	file, err := root.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Result{}, http.StatusInternalServerError, "cannot create the file"
	}
	sum := sha256.New()
	body := &deadlineReader{
		r:        http.MaxBytesReader(w, r.Body, limit),
		rc:       http.NewResponseController(w),
		deadline: time.Now().Add(MaxUploadDuration),
	}
	n, copyErr := io.Copy(io.MultiWriter(file, sum), body)
	syncErr := file.Sync()
	closeErr := file.Close()
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(copyErr, &tooBig):
		return Result{}, http.StatusRequestEntityTooLarge, fmt.Sprintf("the file is larger than the %s that fits (per-file limit or free quota)", human(limit))
	case copyErr != nil, r.Context().Err() != nil:
		return Result{}, http.StatusBadRequest, "the upload was interrupted"
	case n == 0:
		return Result{}, http.StatusBadRequest, "the file is empty"
	case r.ContentLength >= 0 && n != r.ContentLength:
		return Result{}, http.StatusBadRequest, "the body is shorter than its Content-Length"
	case syncErr != nil || closeErr != nil:
		return Result{}, http.StatusInternalServerError, "cannot write the file"
	}
	final := path.Join(link.id, link.filename)
	if err := root.Rename(partial, final); err != nil {
		return Result{}, http.StatusInternalServerError, "cannot finish the file"
	}
	now := m.cfg.Now().UTC()
	info := Info{
		UploadID:   link.id,
		Filename:   link.filename,
		Size:       n,
		SHA256:     hexSum(sum),
		UploadedAt: now,
		ExpiresAt:  now.Add(m.cfg.TTL),
	}
	if err := writeMeta(root, link.id, info); err != nil {
		return Result{}, http.StatusInternalServerError, "cannot write the upload metadata"
	}
	ok = true
	return Result{
		UploadID:  info.UploadID,
		Filename:  info.Filename,
		Size:      info.Size,
		SHA256:    info.SHA256,
		MediaPath: m.mediaPath(info.UploadID, info.Filename),
		ExpiresAt: info.ExpiresAt,
	}, http.StatusCreated, ""
}

func writeMeta(root *os.Root, id string, info Info) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	f, err := root.OpenFile(path.Join(id, metaName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func hexSum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// deadlineReader pushes the connection's read deadline forward on every
// read: a stalled client is cut after ReadIdleTimeout, a slow but steady
// one may take up to MaxUploadDuration.
type deadlineReader struct {
	r        io.Reader
	rc       *http.ResponseController
	deadline time.Time
}

func (d *deadlineReader) Read(p []byte) (int, error) {
	next := time.Now().Add(ReadIdleTimeout)
	if next.After(d.deadline) {
		next = d.deadline
	}
	_ = d.rc.SetReadDeadline(next)
	return d.r.Read(p)
}

// tokenInLog matches upload paths in server error lines.
var tokenInLog = regexp.MustCompile(`/u/[A-Za-z0-9_-]+`)

// RedactPath hides the token of an upload path.
func RedactPath(s string) string { return tokenInLog.ReplaceAllString(s, "/u/[redacted]") }

// NewServer returns the upload listener's HTTP server. Body reads are bounded
// per request by deadlineReader, so ReadTimeout and WriteTimeout stay 0.
func (m *Manager) NewServer() *http.Server {
	return &http.Server{
		Handler:           m,
		ReadHeaderTimeout: readHeaderTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          log.New(redactWriter{m.cfg.Logf}, "", 0),
	}
}

type redactWriter struct{ logf func(string, ...any) }

func (w redactWriter) Write(p []byte) (int, error) {
	w.logf("upload listener: %s", strings.TrimSpace(RedactPath(string(p))))
	return len(p), nil
}

// Serve runs the listener and the periodic sweep until ctx ends.
func (m *Manager) Serve(ctx context.Context, ln net.Listener) error {
	srv := m.NewServer()
	go func() {
		t := time.NewTicker(SweepInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := m.Sweep(); err != nil {
					m.cfg.Logf("%v", err)
				}
			}
		}
	}()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
