package mcp

// Fork addition: forward_media sends the media of a cached message to another
// chat. The server fetches the file from WhatsApp, re-uploads it and sends
// it, so the bytes never pass through the MCP client and the size is limited
// only by WhatsApp, not by WHATSAPP_MCP_MAX_UPLOAD_KB. See FORK.md.

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/sealjay/mcp-whatsapp/internal/client"
	"github.com/sealjay/mcp-whatsapp/internal/security"
)

// forkMutationTools are registered only by the fork. They are never
// read-only, and KnownTool accepts them so WHATSAPP_MCP_DISABLED_TOOLS can
// name them.
var forkMutationTools = map[string]bool{
	"forward_media":      true,
	"create_upload_link": true,
	"delete_upload":      true,
}

// mediaForwarder is the part of *client.Client that forward_media uses.
type mediaForwarder interface {
	DownloadWithMediaRetry(ctx context.Context, messageID, chatJID, outputPath string) client.DownloadResult
	ValidateMediaPath(userPath string) (string, error)
	SendMediaWithOptions(ctx context.Context, opts client.SendMediaOptions) client.SendResult
}

type forwardArgs struct {
	ChatJID   string
	MessageID string
	Recipient string
	Caption   string
}

// forkForwardMedia registers forward_media. It goes with the base64 upload
// (both serve clients that cannot reach the server's disk), stays out of
// read-only mode and needs a media root to stage the file in.
func (s *Server) forkForwardMedia(mediaRoot string) {
	if s.readOnly || mediaRoot == "" {
		return
	}
	tool := mcp.NewTool("forward_media",
		mcp.WithDescription("Send the media (image, video, audio or document) of an existing message to a recipient, without the file passing through the client: the server fetches it from WhatsApp, uploads it again and sends it as a new message, with no size limit beyond WhatsApp's. Use it for a file that is already in a chat (for example a PDF sent to your own number) when the client cannot reach the server's disk; use send_file for a file under the media root and send_message for text. Reversible via delete_message (revoke); returns a JSON object `{Success, Message, ID}` where `ID` is the new message ID."),
		mcp.WithString("chat_jid", mcp.Required(), mcp.Description(jidDesc+"; the chat that holds the source message")),
		mcp.WithString("message_id", mcp.Required(), mcp.Description("WhatsApp message ID of the source media message (use `message_id` from list_messages)")),
		mcp.WithString("recipient", mcp.Required(), mcp.Description(recipientDesc)),
		mcp.WithString("caption", mcp.Description("optional caption for the new image, video or document; the source caption is not copied; ignored for audio")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
	)
	s.mcp.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		a := forwardArgs{
			ChatJID:   strings.TrimSpace(req.GetString("chat_jid", "")),
			MessageID: strings.TrimSpace(req.GetString("message_id", "")),
			Recipient: strings.TrimSpace(req.GetString("recipient", "")),
			Caption:   req.GetString("caption", ""),
		}
		if a.ChatJID == "" || a.MessageID == "" || a.Recipient == "" {
			return mcp.NewToolResultError("chat_jid, message_id and recipient are required"), nil
		}
		ctx = withRateLimitOverride(ctx, req)
		r, err := forwardMedia(ctx, s.client, mediaRoot, a)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return resultJSON(r)
	})
}

// forwardMedia fetches the source media into the daemon cache, copies it
// under the original file name into a private directory in the media root,
// sends it through the normal send path (rate limiter included) and removes
// the copy. An error means nothing was sent.
func forwardMedia(ctx context.Context, f mediaForwarder, mediaRoot string, a forwardArgs) (client.SendResult, error) {
	d := f.DownloadWithMediaRetry(ctx, a.MessageID, a.ChatJID, "")
	if !d.Success || d.Path == "" {
		reason := d.Message
		if reason == "" {
			reason = "the message has no media"
		}
		return client.SendResult{}, fmt.Errorf("forward_media: could not fetch the source media: %s", reason)
	}
	filename := security.SafeFilenameOr(d.Filename, "")
	if filename == "" || strings.HasPrefix(filename, ".") {
		filename = security.SafeFilenameOr(filepath.Base(d.Path), "file")
	}
	staged, cleanup, err := stageCopy(mediaRoot, filename, d.Path)
	if err != nil {
		return client.SendResult{}, err
	}
	defer cleanup()
	safePath, err := f.ValidateMediaPath(staged)
	if err != nil {
		return client.SendResult{}, err
	}
	return f.SendMediaWithOptions(ctx, client.SendMediaOptions{
		Recipient: a.Recipient,
		Caption:   a.Caption,
		MediaPath: safePath,
	}), nil
}

// stageCopy copies src into a fresh private directory under mediaRoot and
// returns the copy's path and a cleanup func that removes the directory.
func stageCopy(mediaRoot, filename, src string) (string, func(), error) {
	in, err := os.Open(src)
	if err != nil {
		return "", func() {}, fmt.Errorf("forward_media: read cached media: %w", err)
	}
	defer in.Close()
	dir, err := os.MkdirTemp(mediaRoot, ".fork-forward-")
	if err != nil {
		return "", func() {}, fmt.Errorf("forward_media: stage media: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, filename)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("forward_media: stage media: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		cleanup()
		return "", func() {}, fmt.Errorf("forward_media: stage media: %w", err)
	}
	if err := out.Close(); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("forward_media: stage media: %w", err)
	}
	return path, cleanup, nil
}
