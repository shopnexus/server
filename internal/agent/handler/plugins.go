package handler

import (
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

// ListMarketplaces serves GET /v1/console/settings/plugins/marketplaces.
func (h *Handler) ListMarketplaces(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, _ httpx.None) (service.MarketplaceList, error) {
		return h.svc.Marketplaces(r.Context())
	})
}

// AddMarketplace serves POST /v1/console/settings/plugins/marketplaces.
func (h *Handler) AddMarketplace(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusCreated, func(c authn.ConsoleMember, in service.NewMarketplace) (service.MarketplaceView, error) {
		return h.svc.AddMarketplace(r.Context(), c, in)
	})
}

// RefreshMarketplace serves POST /v1/console/settings/plugins/marketplaces/{id}/refresh.
func (h *Handler) RefreshMarketplace(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in idRequest) (service.MarketplaceView, error) {
		return h.svc.RefreshMarketplace(r.Context(), c, in.ID)
	})
}

// RemoveMarketplace serves DELETE /v1/console/settings/plugins/marketplaces/{id}.
func (h *Handler) RemoveMarketplace(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in idRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.RemoveMarketplace(r.Context(), c, in.ID)
	})
}

// MarketplacePlugins serves GET /v1/console/settings/plugins/marketplaces/{id}/plugins.
func (h *Handler) MarketplacePlugins(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, in idRequest) (service.PluginEntryList, error) {
		return h.svc.MarketplacePlugins(r.Context(), in.ID)
	})
}

// ReviewPlugin serves POST /v1/console/settings/plugins/reviews. Reading a
// repo may take its download's time.
func (h *Handler) ReviewPlugin(w http.ResponseWriter, r *http.Request) {
	h.extend(r, http.NewResponseController(w).SetWriteDeadline)
	httpx.ServeConsole(w, r, h.log, http.StatusCreated, func(c authn.ConsoleMember, in service.NewPluginReview) (service.PluginReviewView, error) {
		return h.svc.ReviewPlugin(r.Context(), c, in)
	})
}

// UploadPlugin serves POST /v1/console/settings/plugins/uploads. The body
// is the zip's bytes, which the request validator leaves unread.
func (h *Handler) UploadPlugin(w http.ResponseWriter, r *http.Request) {
	h.extend(r, http.NewResponseController(w).SetReadDeadline)
	httpx.ServeConsole(w, r, h.log, http.StatusCreated, func(c authn.ConsoleMember, in uploadRequest) (service.PluginReviewView, error) {
		if r.ContentLength > domain.MaxPluginUploadBytes {
			return service.PluginReviewView{}, domain.ErrPluginTooLarge
		}
		return h.svc.UploadPlugin(r.Context(), c, in.Name, http.MaxBytesReader(w, r.Body, domain.MaxPluginUploadBytes+1))
	})
}

// GetPluginReview serves GET /v1/console/settings/plugins/reviews/{id}.
func (h *Handler) GetPluginReview(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, in idRequest) (service.PluginReviewView, error) {
		return h.svc.GetPluginReview(r.Context(), in.ID)
	})
}

// DiscardPluginReview serves DELETE /v1/console/settings/plugins/reviews/{id}.
func (h *Handler) DiscardPluginReview(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in idRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.DiscardPluginReview(r.Context(), c, in.ID)
	})
}

type pluginInstallRequest struct {
	service.PluginChoices

	ID uuid.UUID `json:"-" path:"id"`
}

// InstallPlugin serves POST /v1/console/settings/plugins/reviews/{id}/install.
func (h *Handler) InstallPlugin(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in pluginInstallRequest) (service.PluginView, error) {
		return h.svc.InstallPlugin(r.Context(), c, in.ID, in.PluginChoices)
	})
}

// ListPlugins serves GET /v1/console/settings/plugins.
func (h *Handler) ListPlugins(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, _ httpx.None) (service.PluginList, error) {
		return h.svc.Plugins(r.Context())
	})
}

// GetPlugin serves GET /v1/console/settings/plugins/{id}.
func (h *Handler) GetPlugin(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, in idRequest) (service.PluginView, error) {
		return h.svc.Plugin(r.Context(), in.ID)
	})
}

type pluginPatchRequest struct {
	service.PluginPatch

	ID uuid.UUID `json:"-" path:"id"`
}

// UpdatePlugin serves PATCH /v1/console/settings/plugins/{id}.
func (h *Handler) UpdatePlugin(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in pluginPatchRequest) (service.PluginView, error) {
		return h.svc.UpdatePlugin(r.Context(), c, in.ID, in.PluginPatch)
	})
}

// RemovePlugin serves DELETE /v1/console/settings/plugins/{id}.
func (h *Handler) RemovePlugin(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in idRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.RemovePlugin(r.Context(), c, in.ID)
	})
}

type pluginAgentRequest struct {
	ID    uuid.UUID `json:"-" path:"id"`
	Agent uuid.UUID `json:"-" path:"agent_id"`
}

// EnablePlugin serves PUT /v1/console/settings/plugins/{id}/agents/{agent_id}.
func (h *Handler) EnablePlugin(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in pluginAgentRequest) (service.PluginView, error) {
		return h.svc.SetAgentPlugin(r.Context(), c, in.ID, in.Agent, true)
	})
}

// DisablePlugin serves DELETE /v1/console/settings/plugins/{id}/agents/{agent_id}.
func (h *Handler) DisablePlugin(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in pluginAgentRequest) (service.PluginView, error) {
		return h.svc.SetAgentPlugin(r.Context(), c, in.ID, in.Agent, false)
	})
}
