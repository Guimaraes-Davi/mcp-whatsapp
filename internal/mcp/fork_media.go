package mcp

// Fork additions for clients that cannot read the daemon's disk (claude.ai):
// download_media returns the file itself, and send_file accepts the file
// as base64. See FORK.md.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/sealjay/mcp-whatsapp/internal/client"
	"github.com/sealjay/mcp-whatsapp/internal/security"
)

// officeMIME covers the document types WhatsApp users actually send, which
// neither Go's built-in table nor content sniffing names correctly (a .pptx
// sniffs as application/zip).
var officeMIME = map[string]string{
	".doc":  "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".odp":  "application/vnd.oasis.opendocument.presentation",
	".ods":  "application/vnd.oasis.opendocument.spreadsheet",
	".odt":  "application/vnd.oasis.opendocument.text",
	".pdf":  "application/pdf",
	".ppt":  "application/vnd.ms-powerpoint",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".xls":  "application/vnd.ms-excel",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".zip":  "application/zip",
	".csv":  "text/csv",
	".txt":  "text/plain",
}

// forkDownloadMedia replaces download_media's handler with one that attaches
// any media up to maxBytes: images as image content, everything else as an
// embedded resource with a base64 blob.
func (s *Server) forkDownloadMedia(maxBytes int64) {
	st := s.mcp.GetTool("download_media")
	if st == nil {
		return
	}
	tool := st.Tool
	tool.Description = fmt.Sprintf("Fetch the media (image, video, audio, document) of a cached message, decrypt it and return it in the result: images up to %[1]s as image content, any other file up to %[1]s as an embedded resource (base64 `blob` with `mimeType`, and the file name in `_meta.filename`). Larger files are not attached; the text block then says the size and the limit. The decrypted file is also cached under the store directory and, with `output_path`, copied under the media root. If WhatsApp's CDN refuses an expired link, the daemon asks the account's own phone once to re-upload the file (no notification to the sender or chat). Idempotent. Use list_messages to find media message IDs. The first content block is always the JSON summary `{Success, Message, MediaType, Filename, Path}`.", humanBytes(maxBytes))
	s.mcp.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		messageID := req.GetString("message_id", "")
		chatJID := req.GetString("chat_jid", "")
		if messageID == "" || chatJID == "" {
			return mcp.NewToolResultError("message_id and chat_jid are required"), nil
		}
		r := s.client.DownloadWithMediaRetry(ctx, messageID, chatJID, req.GetString("output_path", ""))
		return forkDownloadMediaResult(r, chatJID, messageID, maxBytes)
	})
}

// forkDownloadMediaResult builds the download_media result: the upstream
// JSON summary first, then the file or the reason it was not attached.
func forkDownloadMediaResult(r client.DownloadResult, chatJID, messageID string, maxBytes int64) (*mcp.CallToolResult, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("marshal: %v", err)), nil
	}
	contents := []mcp.Content{mcp.NewTextContent(string(b))}
	if !r.Success || r.Path == "" {
		return &mcp.CallToolResult{Content: contents}, nil
	}

	data, size, err := readMediaUpTo(r.Path, maxBytes)
	switch {
	case errors.Is(err, errMediaOverLimit):
		contents = append(contents, mcp.NewTextContent(fmt.Sprintf(
			"The file was not attached: it is %s, above the %s limit set by WHATSAPP_MCP_MAX_MEDIA_MB. It stays in the server cache.",
			humanBytes(size), humanBytes(maxBytes))))
		return &mcp.CallToolResult{Content: contents}, nil
	case err != nil:
		contents = append(contents, mcp.NewTextContent("The file was not attached: the cached copy could not be read."))
		return &mcp.CallToolResult{Content: contents}, nil
	}

	mimeType := mediaMIME(data, r.MediaType, r.Filename)
	encoded := base64.StdEncoding.EncodeToString(data)
	if r.MediaType == "image" && strings.HasPrefix(mimeType, "image/") {
		contents = append(contents, mcp.NewImageContent(encoded, mimeType))
	} else {
		contents = append(contents, mcp.NewEmbeddedResource(mcp.BlobResourceContents{
			URI:      mediaURIPrefix + url.PathEscape(chatJID) + "/" + messageID,
			MIMEType: mimeType,
			Blob:     encoded,
			Meta:     map[string]any{"filename": r.Filename},
		}))
	}
	return &mcp.CallToolResult{Content: contents}, nil
}

var errMediaOverLimit = errors.New("media over the configured limit")

// readMediaUpTo reads path when it is a regular file of at most maxBytes;
// otherwise it returns errMediaOverLimit with the file size.
func readMediaUpTo(path string, maxBytes int64) ([]byte, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("media is not a regular file")
	}
	if info.Size() > maxBytes {
		return nil, info.Size(), errMediaOverLimit
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(data)) > maxBytes {
		return nil, int64(len(data)), errMediaOverLimit
	}
	return data, int64(len(data)), nil
}

// mediaMIME names the payload: images and audio by their bytes (WhatsApp
// names every photo .jpg), documents by their extension first.
func mediaMIME(data []byte, mediaType, filename string) string {
	if mediaType == "image" || mediaType == "audio" {
		return sniffResourceMIME(data, mediaType)
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if m, ok := officeMIME[ext]; ok {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	return http.DetectContentType(data)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// forkSendFileBase64 extends send_file with content_base64 + filename. The
// file is written to a private temporary directory under the media root,
// sent, and removed. A media_path call still goes to the upstream handler.
func (s *Server) forkSendFileBase64(maxBytes int64, mediaRoot string) {
	st := s.mcp.GetTool("send_file")
	if st == nil || mediaRoot == "" {
		return // read-only mode, disabled, or no media root to stage in
	}
	upstream := st.Handler
	tool := st.Tool
	tool.Description += fmt.Sprintf(" Instead of media_path, a client without access to the server's disk can pass the file itself as content_base64 (at most %s of file) together with filename; the server stages it privately, sends it and deletes it.", humanBytes(maxBytes))
	props := maps.Clone(tool.InputSchema.Properties)
	props["media_path"] = map[string]any{
		"type":        "string",
		"description": "absolute path to the media file under the configured media root (`WHATSAPP_MCP_MEDIA_ROOT`, default `<store>/uploads/`); omit when sending content_base64",
	}
	props["content_base64"] = map[string]any{
		"type":        "string",
		"description": fmt.Sprintf("the file's bytes as standard base64 (a `data:...;base64,` prefix is accepted); at most %s decoded; use instead of media_path", humanBytes(maxBytes)),
	}
	props["filename"] = map[string]any{
		"type":        "string",
		"description": "file name with extension, required with content_base64; the extension decides how WhatsApp shows it (e.g. `.jpg` image, `.pdf` document)",
	}
	tool.InputSchema.Properties = props
	tool.InputSchema.Required = []string{"recipient"}

	s.mcp.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		recipient := req.GetString("recipient", "")
		mediaPath := req.GetString("media_path", "")
		content := req.GetString("content_base64", "")
		switch {
		case recipient == "":
			return mcp.NewToolResultError("recipient: required"), nil
		case mediaPath != "" && content != "":
			return mcp.NewToolResultError("media_path and content_base64: pass only one of them"), nil
		case mediaPath == "" && content == "":
			return mcp.NewToolResultError("media_path or content_base64: one of them is required"), nil
		case mediaPath != "":
			return upstream(ctx, req)
		}

		filename := security.SafeFilenameOr(req.GetString("filename", ""), "")
		if filename == "" || strings.HasPrefix(filename, ".") {
			return mcp.NewToolResultError("filename: required with content_base64, as a plain file name with an extension"), nil
		}
		data, err := decodeUpload(content, maxBytes)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		path, cleanup, err := stageUpload(mediaRoot, filename, data)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		defer cleanup()
		safePath, err := s.client.ValidateMediaPath(path)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		ctx = withRateLimitOverride(ctx, req)
		r := s.client.SendMediaWithOptions(ctx, client.SendMediaOptions{
			Recipient: recipient,
			Caption:   req.GetString("caption", ""),
			MediaPath: safePath,
			ViewOnce:  req.GetBool("view_once", false),
		})
		s.maybeMarkChatRead(ctx, r, recipient, req.GetBool("mark_chat_read", false))
		return resultJSON(r)
	})
}

// decodeUpload validates and decodes content_base64. The size is checked on
// the encoded length first, so an oversized payload is never decoded.
func decodeUpload(content string, maxBytes int64) ([]byte, error) {
	if i := strings.Index(content, ";base64,"); strings.HasPrefix(content, "data:") && i >= 0 {
		content = content[i+len(";base64,"):]
	}
	content = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, content)
	if maxEncoded := (maxBytes + 2) / 3 * 4; int64(len(content)) > maxEncoded {
		return nil, fmt.Errorf("content_base64: the file is larger than the %s upload limit (WHATSAPP_MCP_MAX_UPLOAD_KB)", humanBytes(maxBytes))
	}
	data, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(content)
	}
	if err != nil {
		return nil, errors.New("content_base64: not valid base64")
	}
	if len(data) == 0 {
		return nil, errors.New("content_base64: the decoded file is empty")
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("content_base64: the file is larger than the %s upload limit (WHATSAPP_MCP_MAX_UPLOAD_KB)", humanBytes(maxBytes))
	}
	return data, nil
}

// stageUpload writes data to a fresh private directory under mediaRoot and
// returns the file path and a cleanup func that removes the directory.
func stageUpload(mediaRoot, filename string, data []byte) (string, func(), error) {
	dir, err := os.MkdirTemp(mediaRoot, ".fork-upload-")
	if err != nil {
		return "", func() {}, fmt.Errorf("stage upload: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("stage upload: %w", err)
	}
	return path, cleanup, nil
}
