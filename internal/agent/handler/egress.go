package handler

import (
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/agent/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

type egressAnswerRequest struct {
	ID     uuid.UUID `json:"-"      path:"id"`
	Allow  bool      `json:"allow"`
	Scope  string    `json:"scope"`
	Reason string    `json:"reason"`
}

// AnswerEgress serves POST /v1/console/agent/egress-asks/{id}/answer.
func (h *Handler) AnswerEgress(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in egressAnswerRequest) (service.EgressAskView, error) {
		return h.svc.AnswerEgress(r.Context(), c, in.ID, service.EgressAnswerInput{Allow: in.Allow, Scope: in.Scope, Reason: in.Reason})
	})
}

// Hosts serves GET /v1/console/agent/conversations/{id}/hosts.
func (h *Handler) Hosts(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in idRequest) (items[service.HostView], error) {
		return listOf(h.svc.Hosts(r.Context(), c, in.ID))
	})
}

type hostRequest struct {
	ID   uuid.UUID `json:"-" path:"id"`
	Host string    `json:"-" path:"host"`
}

// DeleteHost serves DELETE /v1/console/agent/conversations/{id}/hosts/{host}.
func (h *Handler) DeleteHost(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in hostRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.DeleteHost(r.Context(), c, in.ID, in.Host)
	})
}
