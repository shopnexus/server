package handler

import (
	"net/http"
	"uuid"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

type listingRequest struct {
	ID uuid.UUID `json:"-" path:"id"`
}

type holdRequest struct {
	ID     uuid.UUID                `json:"-"      path:"id"`
	Reason catalogdomain.HoldReason `json:"reason"`
	Note   string                   `json:"note"`
}

// HideListing serves POST /v1/console/listings/{id}/hide.
func (h *Handler) HideListing(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(caller authn.ConsoleMember, in holdRequest) (catalogsvc.ReportedListing, error) {
		return h.catalog.Hold(r.Context(), in.ID, audit.ByMember(caller), in.Reason, in.Note)
	})
}

// UnhideListing serves POST /v1/console/listings/{id}/unhide.
func (h *Handler) UnhideListing(w http.ResponseWriter, r *http.Request) {
	httpx.ServeConsole(w, r, h.log, http.StatusOK, func(caller authn.ConsoleMember, in listingRequest) (catalogsvc.ReportedListing, error) {
		return h.catalog.Lift(r.Context(), in.ID, audit.ByMember(caller))
	})
}
