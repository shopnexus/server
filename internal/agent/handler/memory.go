package handler

import (
	"net/http"

	"github.com/shopnexus/server/internal/agent/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

type noteRequest struct {
	ID string `json:"-" path:"id"`
}

// Memory serves GET /v1/console/agent/memory.
func (h *Handler) Memory(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, _ httpx.None) (service.MemoryView, error) {
		return h.svc.Memory(r.Context(), c)
	})
}

// ForgetMemory serves DELETE /v1/console/agent/memory.
func (h *Handler) ForgetMemory(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, _ httpx.None) (httpx.None, error) {
		return httpx.None{}, h.svc.ForgetMemory(r.Context(), c)
	})
}

// ForgetNote serves DELETE /v1/console/agent/memory/{id}.
func (h *Handler) ForgetNote(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in noteRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.ForgetNote(r.Context(), c, in.ID)
	})
}

// RestoreNote serves POST /v1/console/agent/memory/{id}/restore.
func (h *Handler) RestoreNote(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in noteRequest) (service.NoteView, error) {
		return h.svc.RestoreNote(r.Context(), c, in.ID)
	})
}
