package main

// Fork wiring for upload links (Guimaraes-Davi/mcp-whatsapp). See FORK.md.

import (
	"context"
	"fmt"
	"io"
	"net"
	"slices"

	"github.com/sealjay/mcp-whatsapp/internal/upload"
)

// startUploads prepares the uploads directory (removing interrupted and
// expired uploads) and starts the upload listener, in that order. It returns
// a nil manager when upload links are off: no origin, read-only mode, or
// create_upload_link disabled. stop ends the listener and waits for it; a
// listener failure at run time cancels the daemon through cancel.
func (s forkSettings) startUploads(ctx context.Context, cancel context.CancelFunc, readOnly bool, mediaRoot string, w io.Writer) (m *upload.Manager, stop func() error, err error) {
	stop = func() error { return nil }
	switch {
	case s.UploadOrigin == "":
		return nil, stop, nil
	case readOnly:
		fmt.Fprintln(w, "upload links: off in read-only mode")
		return nil, stop, nil
	case slices.Contains(s.DisabledTools, "create_upload_link"):
		fmt.Fprintln(w, "upload links: off (create_upload_link is disabled)")
		return nil, stop, nil
	}
	m, err = upload.New(upload.Config{
		MediaRoot:  mediaRoot,
		Origin:     s.UploadOrigin,
		Host:       s.UploadHost,
		MaxBytes:   s.UploadMaxBytes,
		QuotaBytes: s.UploadQuotaBytes,
		TTL:        s.UploadTTL,
		Logf:       func(f string, a ...any) { fmt.Fprintf(w, f+"\n", a...) },
	})
	if err != nil {
		return nil, stop, err
	}
	ln, err := net.Listen("tcp", s.UploadAddr)
	if err != nil {
		return nil, stop, fmt.Errorf("upload listener: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		err := m.Serve(ctx, ln)
		if err != nil {
			fmt.Fprintf(w, "upload listener: %v\n", err)
			cancel()
		}
		done <- err
	}()
	fmt.Fprintf(w, "upload links: listening on %s for PUT %s/u/<token> into %s\n", ln.Addr(), s.UploadOrigin, m.Dir())
	// stop runs at serve's exit, so it cancels ctx itself rather than
	// waiting on a context nobody else may cancel on an early return.
	return m, func() error { cancel(); return <-done }, nil
}
