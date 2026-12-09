package handler

import (
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/agent/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

// ListConnectors serves GET /v1/console/settings/connectors.
func (h *Handler) ListConnectors(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, _ httpx.None) (service.ConnectorList, error) {
		return h.svc.Connectors(r.Context())
	})
}

// CreateConnector serves POST /v1/console/settings/connectors.
func (h *Handler) CreateConnector(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusCreated, func(c authn.ConsoleMember, in service.NewConnector) (service.ConnectorView, error) {
		return h.svc.CreateConnector(r.Context(), c, in)
	})
}

// GetConnector serves GET /v1/console/settings/connectors/{id}.
func (h *Handler) GetConnector(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, in idRequest) (service.ConnectorView, error) {
		return h.svc.Connector(r.Context(), in.ID)
	})
}

type connectorPatchRequest struct {
	service.ConnectorPatch

	ID uuid.UUID `json:"-" path:"id"`
}

// UpdateConnector serves PATCH /v1/console/settings/connectors/{id}.
func (h *Handler) UpdateConnector(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in connectorPatchRequest) (service.ConnectorView, error) {
		return h.svc.UpdateConnector(r.Context(), c, in.ID, in.ConnectorPatch)
	})
}

// DeleteConnector serves DELETE /v1/console/settings/connectors/{id}.
func (h *Handler) DeleteConnector(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in idRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.DeleteConnector(r.Context(), c, in.ID)
	})
}

// RefreshConnector serves POST /v1/console/settings/connectors/{id}/refresh.
func (h *Handler) RefreshConnector(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in idRequest) (service.ConnectorView, error) {
		return h.svc.RefreshConnector(r.Context(), c, in.ID)
	})
}

type connectorAgentRequest struct {
	ID    uuid.UUID `json:"-" path:"id"`
	Agent uuid.UUID `json:"-" path:"agent_id"`
}

// EnableConnector serves PUT /v1/console/settings/connectors/{id}/agents/{agent_id}.
func (h *Handler) EnableConnector(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in connectorAgentRequest) (service.ConnectorView, error) {
		return h.svc.SetAgentConnector(r.Context(), c, in.ID, in.Agent, true)
	})
}

// DisableConnector serves DELETE /v1/console/settings/connectors/{id}/agents/{agent_id}.
func (h *Handler) DisableConnector(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in connectorAgentRequest) (service.ConnectorView, error) {
		return h.svc.SetAgentConnector(r.Context(), c, in.ID, in.Agent, false)
	})
}
