package handler_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/account/handler"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/config"
	"github.com/shopnexus/server/internal/platform/httpx"
)

var (
	now      = time.Date(2026, 10, 19, 10, 0, 0, 0, time.UTC)
	testKeys = func() config.AuthConfig {
		k := config.NewAuthKeys()
		k.Issuer, k.Audience = "server-test", "shopnexus-app-test"
		return k
	}()
	discard = slog.New(slog.DiscardHandler)
)

func TestProtect(t *testing.T) {
	t.Parallel()
	acc, sid := uuid.NewV7(), uuid.NewV7()
	s, _ := domain.NewSession(sid, acc, "", false, now, now)
	valid, _, _ := domain.NewSigner(testKeys).Sign(s, now)
	expired, _, _ := domain.NewSigner(testKeys).Sign(s, now.Add(-20*time.Minute))
	var seen authn.Principal
	h := handler.Protect(domain.NewVerifier(testKeys), nil, func() time.Time { return now }, discard)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen, _ = authn.From(r.Context())
			w.WriteHeader(http.StatusNoContent)
		}))
	for _, c := range []struct {
		header string
		status int
		code   string
	}{
		{"", 401, "unauthenticated"},
		{"Basic dXNlcjpwYXNz", 401, "unauthenticated"},
		{"Bearer ", 401, "unauthenticated"},
		{"Bearer junk", 401, "invalid_token"},
		{"Bearer " + expired, 401, "invalid_token"},
		{"Bearer " + valid, 204, ""},
		{"bearer " + valid, 204, ""}, // the scheme is case-insensitive (RFC 9110)
		{"BEARER " + valid, 204, ""},
		{"Bearer" + valid, 401, "unauthenticated"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
		if c.header != "" {
			r.Header.Set("Authorization", c.header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != c.status || body.Error.Code != c.code {
			t.Errorf("%q: %d %q", c.header, rec.Code, body.Error.Code)
		}
	}
	if seen.AccountID != acc || seen.SessionID != sid {
		t.Fatalf("principal %+v", seen)
	}
}

// Identify lets a request without credentials through signed out, and
// holds one with credentials to Protect's rules.
func TestIdentify(t *testing.T) {
	t.Parallel()
	acc, sid := uuid.NewV7(), uuid.NewV7()
	s, _ := domain.NewSession(sid, acc, "", false, now, now)
	valid, _, _ := domain.NewSigner(testKeys).Sign(s, now)
	var signedIn bool
	h := handler.Identify(domain.NewVerifier(testKeys), nil, func() time.Time { return now }, discard)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, signedIn = authn.From(r.Context())
			w.WriteHeader(http.StatusNoContent)
		}))
	for _, c := range []struct {
		header   string
		status   int
		signedIn bool
	}{
		{"", 204, false},
		{"Bearer " + valid, 204, true},
		{"Bearer junk", 401, false},
		{"Basic dXNlcjpwYXNz", 401, false},
	} {
		signedIn = false
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
		if c.header != "" {
			r.Header.Set("Authorization", c.header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != c.status || signedIn != c.signedIn {
			t.Errorf("%q: %d signed in %v", c.header, rec.Code, signedIn)
		}
	}
}

// A quick account's token is refused the routes marked for it and passes
// the rest; an ordinary token passes both.
func TestProtectRefusesQuickAccounts(t *testing.T) {
	t.Parallel()
	sign := func(quick bool) string {
		s, _ := domain.NewSession(uuid.NewV7(), uuid.NewV7(), "", quick, now, now)
		tok, _, _ := domain.NewSigner(testKeys).Sign(s, now)
		return tok
	}
	quick, plain := sign(true), sign(false)
	refused := map[httpx.Route]bool{{Method: http.MethodPost, Path: "/v1/boosts"}: true}
	var seen authn.Principal
	mux := http.NewServeMux()
	guard := handler.Protect(domain.NewVerifier(testKeys), refused, func() time.Time { return now }, discard)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = authn.From(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("POST /v1/boosts", guard(ok))
	mux.Handle("POST /v1/listings", guard(ok))
	for _, c := range []struct {
		token, path string
		status      int
	}{
		{quick, "/v1/boosts", 403},
		{quick, "/v1/listings", 204},
		{plain, "/v1/boosts", 204},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, c.path, http.NoBody)
		r.Header.Set("Authorization", "Bearer "+c.token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != c.status || (c.status == 403 && !strings.Contains(rec.Body.String(), `"quick_account"`)) {
			t.Errorf("%s quick=%v: %d %s", c.path, c.token == quick, rec.Code, rec.Body)
		}
	}
	if seen.Quick {
		t.Fatal("the last pass was an ordinary token")
	}
}
