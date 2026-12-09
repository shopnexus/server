// Package account owns who a person is and how they prove it: display name,
// bio, avatar, status and suspension, blocks and addresses, and sign-in with a
// phone number Firebase verified, a Google account or an email code, with its
// sessions and tokens.
package account

import (
	"fmt"
	"net/http"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/shopnexus/server/internal/platform/mailview"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/account/handler"
	"github.com/shopnexus/server/internal/account/repository"
	"github.com/shopnexus/server/internal/account/service"
	mediasvc "github.com/shopnexus/server/internal/media/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/config"
	"github.com/shopnexus/server/internal/platform/httpx"
	"github.com/shopnexus/server/internal/platform/module"
)

// Settings is what account's Mount takes beyond module.Deps.
type Settings struct {
	Keys   config.AuthConfig
	Phones service.TokenVerifier
	Google service.TokenVerifier
	// Mail mails sign-in codes.
	Mail mailview.Mailer
	// Quick serves the quick accounts, on a dev stack only.
	Quick bool
	// Forget forgets other modules' copies of an erased account's contact
	// data.
	Forget service.PersonalForgetter
}

// Guards returns the middlewares app puts in module.Deps: protect requires a
// signed-in caller, identify lets anyone through and tells the handler who
// signed in. They need only the keys, so app builds them before any module.
// A quick account's token is refused the operations doc marks
// x-quick-account: refused.
func Guards(d module.Deps, keys config.AuthConfig, doc *openapi3.T) (protect, identify func(http.Handler) http.Handler, err error) {
	refused := map[httpx.Route]bool{}
	for route, op := range httpx.Operations(doc) {
		raw, ok := op.Extensions["x-quick-account"]
		if !ok {
			continue
		}
		if raw != "refused" {
			return nil, nil, fmt.Errorf("%s %s: x-quick-account %v is not refused", route.Method, route.Path, raw)
		}
		refused[route] = true
	}
	v := domain.NewVerifier(keys)
	return handler.Protect(v, refused, d.Now, d.Log), handler.Identify(v, refused, d.Now, d.Log), nil
}

// TokenVerifier checks a customer access token as Protect does. The
// WebSocket checks with it the tokens a connection renews itself with.
func TokenVerifier(keys config.AuthConfig) func(token string, now time.Time) (authn.Principal, error) {
	return domain.NewVerifier(keys).Verify
}

// Mount registers account's HTTP handlers and returns its Restate services
// and the Service other modules call. media makes avatars.
func Mount(d module.Deps, s Settings, media mediasvc.Service) module.Mounted[service.Service] {
	svc := service.New(service.Deps{
		Accounts: repository.NewAccounts(d.Pool), Follows: repository.NewFollows(d.Pool), Addresses: repository.NewAddresses(d.Pool), Credentials: repository.NewCredentials(d.Pool),
		Sessions: repository.NewSessions(d.Pool), Signer: domain.NewSigner(s.Keys), Phones: s.Phones, Google: s.Google, Media: media,
		Challenges: repository.NewChallenges(d.Pool), Quotas: repository.NewQuotas(d.Pool), Codes: domain.NewCodes(s.Keys.OTPKey), Mail: s.Mail,
		Forget: s.Forget, Ingress: d.Ingress, Prefix: d.ServicePrefix, Now: d.Now, Log: d.Log,
	})
	handler.New(svc, d.Log).Register(d.Router, d.Protect, s.Quick)
	registerGauges(d)
	return module.Mounted[service.Service]{Services: svc.Durable(), Service: svc}
}
