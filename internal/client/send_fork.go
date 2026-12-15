package client

// Fork addition (Guimaraes-Davi/mcp-whatsapp): stream attachments from disk
// instead of reading them whole, so a 100 MB video or a 2 GB document does
// not sit in memory during the upload. See FORK.md.

import (
	"context"
	"fmt"
	"os"

	"go.mau.fi/whatsmeow"
)

// uploadStream encrypts path into a temporary file inside the media root
// (never the system temp dir, which may be a memory-backed tmpfs) and uploads
// it. The temporary file is removed before returning.
func (c *Client) uploadStream(ctx context.Context, wa *whatsmeow.Client, path string, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	in, err := os.Open(path)
	if err != nil {
		return whatsmeow.UploadResponse{}, fmt.Errorf("read media file: %w", err)
	}
	defer in.Close()
	tmp, err := os.CreateTemp(c.allowedMediaRoot, ".fork-enc-*")
	if err != nil {
		return whatsmeow.UploadResponse{}, fmt.Errorf("prepare media upload: %w", err)
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	return wa.UploadReader(ctx, in, tmp, mediaType)
}
