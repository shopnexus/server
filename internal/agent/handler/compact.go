package handler

import (
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/agent/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

type compactRequest struct {
	ID    uuid.UUID `json:"-"     path:"id"`
	Focus string    `json:"focus"`
}

// Compact serves POST /v1/console/agent/conversations/{id}/compact: 202
// with the compaction's turn, which the console follows as any turn.
func (h *Handler) Compact(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusAccepted, func(c authn.ConsoleMember, in compactRequest) (service.TurnStarted, error) {
		return h.svc.Compact(r.Context(), c, in.ID, in.Focus)
	})
}

type asideRequest struct {
	ID       uuid.UUID `json:"-"        path:"id"`
	Question string    `json:"question"`
}

// Aside serves POST /v1/console/agent/conversations/{id}/aside.
func (h *Handler) Aside(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in asideRequest) (service.AsideAnswer, error) {
		return h.svc.Aside(r.Context(), c, in.ID, in.Question)
	})
}
