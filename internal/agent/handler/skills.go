package handler

import (
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

// ListSkills serves GET /v1/console/settings/skills.
func (h *Handler) ListSkills(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(_ authn.ConsoleMember, _ httpx.None) (service.SkillList, error) {
		return h.svc.Skills(r.Context())
	})
}

// UploadSkill serves POST /v1/console/settings/skills/uploads. The body is
// the file's bytes, which the request validator leaves unread.
func (h *Handler) UploadSkill(w http.ResponseWriter, r *http.Request) {
	h.extend(r, http.NewResponseController(w).SetReadDeadline)
	httpx.ServeConsole(w, r, h.log, http.StatusCreated, func(c authn.ConsoleMember, in uploadRequest) (service.SkillUploadView, error) {
		if r.ContentLength > domain.MaxSkillUploadBytes {
			return service.SkillUploadView{}, domain.ErrSkillTooLarge
		}
		return h.svc.UploadSkill(r.Context(), c, in.Name, http.MaxBytesReader(w, r.Body, domain.MaxSkillUploadBytes+1))
	})
}

// DiscardSkillUpload serves DELETE /v1/console/settings/skills/uploads/{id}.
func (h *Handler) DiscardSkillUpload(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in idRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.DiscardSkillUpload(r.Context(), c, in.ID)
	})
}

// InstallSkill serves POST /v1/console/settings/skills/uploads/{id}/install.
func (h *Handler) InstallSkill(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in idRequest) (service.SkillView, error) {
		return h.svc.InstallSkill(r.Context(), c, in.ID)
	})
}

// RemoveSkill serves DELETE /v1/console/settings/skills/{id}.
func (h *Handler) RemoveSkill(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusNoContent, func(c authn.ConsoleMember, in idRequest) (httpx.None, error) {
		return httpx.None{}, h.svc.RemoveSkill(r.Context(), c, in.ID)
	})
}

type skillAgentRequest struct {
	ID    uuid.UUID `json:"-" path:"id"`
	Agent uuid.UUID `json:"-" path:"agent_id"`
}

// EnableSkill serves PUT /v1/console/settings/skills/{id}/agents/{agent_id}.
func (h *Handler) EnableSkill(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in skillAgentRequest) (service.SkillView, error) {
		return h.svc.SetAgentSkill(r.Context(), c, in.ID, in.Agent, true)
	})
}

// DisableSkill serves DELETE /v1/console/settings/skills/{id}/agents/{agent_id}.
func (h *Handler) DisableSkill(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(c authn.ConsoleMember, in skillAgentRequest) (service.SkillView, error) {
		return h.svc.SetAgentSkill(r.Context(), c, in.ID, in.Agent, false)
	})
}
