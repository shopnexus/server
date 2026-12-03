package handler

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

// fileTransferFor is how long a file's upload or download may take, past
// the server's read and write timeouts, which are for JSON.
const fileTransferFor = 5 * time.Minute

type uploadRequest struct {
	Name string `json:"-" query:"name"`
}

// UploadFile serves POST /v1/console/agent/files. The body is the file's
// bytes, which the request validator leaves unread.
func (h *Handler) UploadFile(w http.ResponseWriter, r *http.Request) {
	h.extend(r, http.NewResponseController(w).SetReadDeadline)
	httpx.ServeConsole(w, r, h.log, http.StatusCreated, func(c authn.ConsoleMember, in uploadRequest) (domain.File, error) {
		if r.ContentLength > domain.MaxFileBytes {
			return domain.File{}, domain.ErrFileTooLarge
		}
		body := http.MaxBytesReader(w, r.Body, domain.MaxFileBytes)
		return h.svc.UploadFile(r.Context(), c, in.Name, body, r.ContentLength)
	})
}

// GetFile serves GET /v1/console/agent/files/{id}: an attachment, or an
// image the console previews inline, with no type sniffing and a policy
// that runs nothing should a browser open it.
func (h *Handler) GetFile(w http.ResponseWriter, r *http.Request) {
	c, ok := httpx.ConsoleCaller(w, r, h.log)
	if !ok {
		return
	}
	var in idRequest
	if err := httpx.Bind(r, &in); err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	f, body, err := h.svc.OpenFile(r.Context(), c, in.ID)
	if err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	defer func() { _ = body.Close() }()
	h.extend(r, http.NewResponseController(w).SetWriteDeadline)
	contentType, disposition := "application/octet-stream", "attachment"
	if domain.Previewed(f.ContentType) {
		contentType, disposition = f.ContentType, "inline"
	}
	hd := w.Header()
	hd.Set("Content-Type", contentType)
	hd.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
	hd.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hd.Set("Cache-Control", "private, no-cache")
	w.WriteHeader(http.StatusOK)
	if _, err = io.Copy(w, body); err != nil && r.Context().Err() == nil {
		h.log.WarnContext(r.Context(), "agent: send a file", "file_id", f.ID, "err", err)
	}
}

// DeleteFile serves DELETE /v1/console/agent/files/{id}.
func (h *Handler) DeleteFile(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in idRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.DeleteFile(r.Context(), c, in.ID)
	})
}

// extend sets a deadline fileTransferFor away; a writer that cannot keeps
// the server's.
func (h *Handler) extend(r *http.Request, set func(time.Time) error) {
	if err := set(time.Now().Add(fileTransferFor)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.log.WarnContext(r.Context(), "agent: extend a file transfer's deadline", "err", err)
	}
}
