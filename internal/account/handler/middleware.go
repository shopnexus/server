package handler

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/httpx"
)

// Protect checks the bearer token and puts the principal in the request
// context, and counts the caller against the route's rate limit tier. A
// quick account's token on a route of quickRefused is 403 quick_account. It
// reads no database: a signed-out session's access token works until it
// expires, and write use cases check the account themselves.
func Protect(v domain.Verifier, quickRefused map[httpx.Route]bool, now func() time.Time, log *slog.Logger) func(http.Handler) http.Handler {
	return guard(v, quickRefused, now, log, true)
}

// Identify is Protect for a route anyone may call: a request without an
// Authorization header goes on signed out, and one with it must carry a
// valid token.
func Identify(v domain.Verifier, quickRefused map[httpx.Route]bool, now func() time.Time, log *slog.Logger) func(http.Handler) http.Handler {
	return guard(v, quickRefused, now, log, false)
}

func guard(v domain.Verifier, quickRefused map[httpx.Route]bool, now func() time.Time, log *slog.Logger, required bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !required && r.Header.Get("Authorization") == "" {
				next.ServeHTTP(w, r)
				return
			}
			// The scheme is case-insensitive (RFC 9110).
			scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
			if !strings.EqualFold(scheme, "Bearer") || token == "" {
				httpx.WriteError(w, r, log, authn.ErrUnauthenticated)
				return
			}
			p, err := v.Verify(token, now())
			if err == nil && p.Quick {
				// The mux set the pattern of the route this guard wraps.
				_, path, _ := strings.Cut(r.Pattern, " ")
				if quickRefused[httpx.Route{Method: r.Method, Path: path}] {
					err = domain.ErrQuickRefused
				}
			}
			if err == nil {
				err = httpx.LimitCaller(r, p.AccountID)
			}
			if err != nil {
				httpx.WriteError(w, r, log, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(authn.With(r.Context(), p)))
		})
	}
}
