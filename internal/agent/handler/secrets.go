package handler

import (
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/agent/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

type secretRequest struct {
	ID    uuid.UUID `json:"-"     path:"id"`
	Name  string    `json:"-"     path:"name"`
	Value string    `json:"value"`
}

type secretNameRequest struct {
	ID   uuid.UUID `json:"-" path:"id"`
	Name string    `json:"-" path:"name"`
}

// Secrets serves GET /v1/console/agent/conversations/{id}/secrets.
func (h *Handler) Secrets(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in idRequest) (items[service.SecretView], error) {
		return listOf(h.svc.Secrets(r.Context(), c, in.ID))
	})
}

// SetSecret serves PUT /v1/console/agent/conversations/{id}/secrets/{name}.
func (h *Handler) SetSecret(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in secretRequest) (service.SecretView, error) {
		return h.svc.SetSecret(r.Context(), c, in.ID, in.Name, in.Value)
	})
}

// DeleteSecret serves DELETE /v1/console/agent/conversations/{id}/secrets/{name}.
func (h *Handler) DeleteSecret(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in secretNameRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.DeleteSecret(r.Context(), c, in.ID, in.Name)
	})
}

// RevealHidden serves GET /v1/console/agent/conversations/{id}/hidden/{name}.
func (h *Handler) RevealHidden(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in secretNameRequest) (service.HiddenValue, error) {
		return h.svc.RevealHidden(r.Context(), c, in.ID, in.Name)
	})
}
