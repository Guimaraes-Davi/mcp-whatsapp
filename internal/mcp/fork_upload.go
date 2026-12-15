package mcp

// Fork addition: upload links. create_upload_link hands a client without the
// server's disk (the claude.ai code sandbox) a single-use URL it can PUT a
// file to with curl; send_file then sends the stored file by media_path, as
// many times as needed; list_uploads and delete_upload manage the files.
// The listener itself lives in internal/upload. See FORK.md.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/sealjay/mcp-whatsapp/internal/client"
	"github.com/sealjay/mcp-whatsapp/internal/security"
	"github.com/sealjay/mcp-whatsapp/internal/upload"
)

// forkReadOnlyTools are fork tools that only read local state. KnownTool
// accepts them for WHATSAPP_MCP_DISABLED_TOOLS.
var forkReadOnlyTools = map[string]bool{
	"list_uploads": true,
}

// forkUploadTools registers create_upload_link, list_uploads and
// delete_upload. Never in read-only mode: the files exist to be sent.
func (s *Server) forkUploadTools(m *upload.Manager, ttlHours int) {
	if s.readOnly || m == nil {
		return
	}
	create := mcp.NewTool("create_upload_link",
		mcp.WithDescription(fmt.Sprintf("Create a single-use link to put a file on the server when the client cannot reach the server's disk (for example, a file in a code sandbox): run the returned `command` (curl --fail-with-body -T <local file> <upload_url>) within 15 minutes, then send the file with send_file using the returned `media_path`, as many times as needed. Nothing is sent to WhatsApp; the link works once and dies on expiry or server restart, and the stored file is kept for %d h or until delete_upload. Returns JSON `{upload_url, expires_at, max_bytes, upload_id, filename, media_path, command}`; the upload itself answers 201 with `{upload_id, filename, size, sha256, media_path}`.", ttlHours)),
		mcp.WithString("filename", mcp.Required(), mcp.Description("file name the recipient will see, with extension (e.g. `ata-assinada.pdf`); no directories, not starting with a dot; the extension decides how WhatsApp shows it unless send_file gets as_document")),
		mcp.WithNumber("size_bytes", mcp.Description(fmt.Sprintf("optional file size in bytes, checked up front against the %s per-file limit and the free quota", humanBytes(m.MaxBytes())))),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(false),
	)
	s.mcp.AddTool(create, func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		size := req.GetFloat("size_bytes", 0)
		if size < 0 || size != math.Trunc(size) || size > math.MaxInt64/2 {
			return mcp.NewToolResultError("size_bytes: a whole number of bytes"), nil
		}
		link, err := m.CreateLink(strings.TrimSpace(req.GetString("filename", "")), int64(size))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return resultJSON(link)
	})

	list := mcp.NewTool("list_uploads",
		mcp.WithDescription("List the files uploaded through create_upload_link that are still on the server, oldest first, with the space used against the quota. Reads only the server's uploads directory; nothing is sent. Returns JSON `{uploads: [{upload_id, filename, size, sha256, uploaded_at, expires_at, media_path}], used_bytes, quota_bytes, max_bytes}`; pass a media_path to send_file, or an upload_id to delete_upload to free space."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
	)
	s.mcp.AddTool(list, func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		l, err := m.List()
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if l.Uploads == nil {
			l.Uploads = []upload.Info{}
		}
		return resultJSON(l)
	})

	del := mcp.NewTool("delete_upload",
		mcp.WithDescription("Permanently delete files uploaded through create_upload_link: one by upload_id, or every stored upload with all set to true. Touches nothing outside the uploads directory, and messages already sent keep their copy on WhatsApp; the deletion cannot be undone. Returns JSON `{deleted: [{upload_id, filename, size}], freed_bytes}`."),
		mcp.WithString("upload_id", mcp.Description("the upload_id from create_upload_link or list_uploads; omit with all")),
		mcp.WithBoolean("all", mcp.DefaultBool(false), mcp.Description("if true, delete every stored upload instead of one (defaults to false)")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(true),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(false),
	)
	s.mcp.AddTool(del, func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id := strings.TrimSpace(req.GetString("upload_id", ""))
		all := req.GetBool("all", false)
		if (id == "") == !all {
			return mcp.NewToolResultError("pass either upload_id or all: true"), nil
		}
		var infos []upload.Info
		if all {
			var err error
			if infos, err = m.DeleteAll(); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
		} else {
			info, err := m.Delete(id)
			if err != nil {
				return mcp.NewToolResultError("upload_id: " + err.Error()), nil
			}
			infos = []upload.Info{info}
		}
		type deleted struct {
			UploadID string `json:"upload_id"`
			Filename string `json:"filename"`
			Size     int64  `json:"size"`
		}
		out := struct {
			Deleted    []deleted `json:"deleted"`
			FreedBytes int64     `json:"freed_bytes"`
		}{Deleted: []deleted{}}
		for _, in := range infos {
			out.Deleted = append(out.Deleted, deleted{in.UploadID, in.Filename, in.Size})
			out.FreedBytes += in.Size
		}
		return resultJSON(out)
	})
}

// mediaSender is the part of *client.Client that send_file uses.
type mediaSender interface {
	ValidateMediaPath(userPath string) (string, error)
	SendMediaWithOptions(ctx context.Context, opts client.SendMediaOptions) client.SendResult
}

type sendFileForkArgs struct {
	Recipient       string
	MediaPath       string
	ContentBase64   string
	Filename        string
	Caption         string
	ViewOnce        bool
	AsDocument      bool
	DeleteAfterSend bool
}

// sendFileForkResult is the upstream `{Success, Message, ID}` plus, only when
// delete_after_send was asked, whether the uploaded copy was removed.
type sendFileForkResult struct {
	client.SendResult
	UploadDeleted *bool  `json:",omitempty"`
	UploadNote    string `json:",omitempty"`
}

// forkSendFile replaces send_file when base64 uploads or upload links are on.
// It keeps the upstream arguments and adds content_base64 + filename (base64
// on), as_document and delete_after_send (links on).
func (s *Server) forkSendFile(maxBase64 int64, mediaRoot string, uploads *upload.Manager) {
	st := s.mcp.GetTool("send_file")
	if st == nil || mediaRoot == "" || (maxBase64 <= 0 && uploads == nil) {
		return // read-only mode, disabled, nothing to add, or no media root
	}
	tool := st.Tool
	props := maps.Clone(tool.InputSchema.Properties)
	if uploads != nil {
		tool.Description += " For a file the client holds but the server does not (for example, in a code sandbox), call create_upload_link, upload with its curl command and pass the returned media_path here. as_document sends any file, image or video included, as a document with its name and original quality; delete_after_send removes an uploaded file once the send succeeds. A large file takes a while to reach WhatsApp (roughly 10 to 60 s for 100 MB): if the call times out, check list_messages before sending again, because the message may already be out."
		props["media_path"] = map[string]any{
			"type":        "string",
			"description": "absolute path to the media file under the configured media root (`WHATSAPP_MCP_MEDIA_ROOT`, default `<store>/uploads/`), such as the media_path returned by create_upload_link or list_uploads",
		}
		props["as_document"] = map[string]any{
			"type":        "boolean",
			"default":     false,
			"description": "if true, send the file as a document whatever its extension, keeping its name and full quality (defaults to false)",
		}
		props["delete_after_send"] = map[string]any{
			"type":        "boolean",
			"default":     false,
			"description": "if true and media_path is a file from create_upload_link, delete it after a successful send; kept when the send fails; leave false to send the same file again (defaults to false)",
		}
	}
	if maxBase64 > 0 {
		tool.Description += fmt.Sprintf(" Instead of media_path, a small file (at most %s) can be passed as content_base64 together with filename; the server stages it privately, sends it and deletes it.", humanBytes(maxBase64))
		if uploads == nil {
			props["media_path"] = map[string]any{
				"type":        "string",
				"description": "absolute path to the media file under the configured media root (`WHATSAPP_MCP_MEDIA_ROOT`, default `<store>/uploads/`); omit when sending content_base64",
			}
		}
		props["content_base64"] = map[string]any{
			"type":        "string",
			"description": fmt.Sprintf("the file's bytes as standard base64 (a `data:...;base64,` prefix is accepted); at most %s decoded; use instead of media_path", humanBytes(maxBase64)),
		}
		props["filename"] = map[string]any{
			"type":        "string",
			"description": "file name with extension, required with content_base64; the extension decides how WhatsApp shows it (e.g. `.jpg` image, `.pdf` document)",
		}
		tool.InputSchema.Required = []string{"recipient"}
	}
	tool.InputSchema.Properties = props

	s.mcp.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		a := sendFileForkArgs{
			Recipient:     strings.TrimSpace(req.GetString("recipient", "")),
			MediaPath:     req.GetString("media_path", ""),
			ContentBase64: "",
			Caption:       req.GetString("caption", ""),
			ViewOnce:      req.GetBool("view_once", false),
		}
		if maxBase64 > 0 {
			a.ContentBase64 = req.GetString("content_base64", "")
			a.Filename = req.GetString("filename", "")
		}
		if uploads != nil {
			a.AsDocument = req.GetBool("as_document", false)
			a.DeleteAfterSend = req.GetBool("delete_after_send", false)
		}
		ctx = withRateLimitOverride(ctx, req)
		r, err := sendFileFork(ctx, s.client, uploads, maxBase64, mediaRoot, a)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		s.maybeMarkChatRead(ctx, r.SendResult, a.Recipient, req.GetBool("mark_chat_read", false))
		return resultJSON(r)
	})
}

// sendFileFork validates the arguments, stages a base64 file when given one,
// sends through the normal path (rate limiter included) and applies
// delete_after_send. An error means nothing was sent.
func sendFileFork(ctx context.Context, sender mediaSender, uploads *upload.Manager, maxBase64 int64, mediaRoot string, a sendFileForkArgs) (sendFileForkResult, error) {
	switch {
	case a.Recipient == "":
		return sendFileForkResult{}, errors.New("recipient: required")
	case a.MediaPath != "" && a.ContentBase64 != "":
		return sendFileForkResult{}, errors.New("media_path and content_base64: pass only one of them")
	case a.MediaPath == "" && a.ContentBase64 == "":
		if maxBase64 > 0 {
			return sendFileForkResult{}, errors.New("media_path or content_base64: one of them is required")
		}
		return sendFileForkResult{}, errors.New("recipient and media_path are required")
	}

	path := a.MediaPath
	if a.ContentBase64 != "" {
		filename := security.SafeFilenameOr(a.Filename, "")
		if filename == "" || strings.HasPrefix(filename, ".") {
			return sendFileForkResult{}, errors.New("filename: required with content_base64, as a plain file name with an extension")
		}
		data, err := decodeUpload(a.ContentBase64, maxBase64)
		if err != nil {
			return sendFileForkResult{}, err
		}
		staged, cleanup, err := stageUpload(mediaRoot, filename, data)
		if err != nil {
			return sendFileForkResult{}, err
		}
		defer cleanup()
		path = staged
	}
	safePath, err := sender.ValidateMediaPath(path)
	if err != nil {
		return sendFileForkResult{}, err
	}
	r := sendFileForkResult{SendResult: sender.SendMediaWithOptions(ctx, client.SendMediaOptions{
		Recipient:  a.Recipient,
		Caption:    a.Caption,
		MediaPath:  safePath,
		ViewOnce:   a.ViewOnce,
		AsDocument: a.AsDocument,
	})}
	if !a.DeleteAfterSend || a.ContentBase64 != "" {
		return r, nil
	}
	deleted := false
	r.UploadDeleted = &deleted
	id, owned := "", false
	if uploads != nil {
		id, owned = uploads.Owns(safePath)
	}
	switch {
	case !owned:
		r.UploadNote = "delete_after_send: media_path is not a file from create_upload_link, so it was kept"
	case !r.Success:
		r.UploadNote = "delete_after_send: the send failed, so the uploaded file was kept for another try"
	default:
		if _, err := uploads.Delete(id); err != nil {
			r.UploadNote = "delete_after_send: the message was sent but the uploaded file could not be deleted: " + err.Error()
		} else {
			deleted = true
		}
	}
	return r, nil
}
