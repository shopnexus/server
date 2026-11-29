package handler

import (
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/account/service"
	"github.com/shopnexus/server/internal/platform/httpx"
	"github.com/shopnexus/server/internal/platform/locale"
)

type quickRequest struct {
	Key        uuid.UUID `header:"Idempotency-Key" json:"-"`
	DeviceName string    `json:"device_name"`
}

// SignUpQuick serves POST /v1/dev/quick-accounts.
func (h *Handler) SignUpQuick(w http.ResponseWriter, r *http.Request) {
	httpx.Serve(w, r, h.log, http.StatusOK, func(in quickRequest) (service.SignedIn, error) {
		return h.svc.SignUpQuick(r.Context(), service.QuickInput{
			Key: in.Key, IP: httpx.ClientIP(r), DeviceName: in.DeviceName, Locale: locale.FromRequest(r),
		})
	})
}

// QuickLeft serves GET /v1/dev/quick-accounts.
func (h *Handler) QuickLeft(w http.ResponseWriter, r *http.Request) {
	httpx.Serve(w, r, h.log, http.StatusOK, func(httpx.None) (service.QuickQuota, error) {
		return h.svc.QuickLeft(r.Context(), httpx.ClientIP(r))
	})
}
