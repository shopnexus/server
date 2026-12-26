// Package trust is what people can rely on about each other: the reviews
// buyers give sellers, the rating they add up to, the reports people make
// of listings and accounts, and the scam warnings of chat.
package trust

import (
	restate "github.com/restatedev/sdk-go"

	accountsvc "github.com/shopnexus/server/internal/account/service"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	chatsvc "github.com/shopnexus/server/internal/chat/service"
	dealsvc "github.com/shopnexus/server/internal/deal/service"
	mediasvc "github.com/shopnexus/server/internal/media/service"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/module"
	"github.com/shopnexus/server/internal/trust/domain"
	"github.com/shopnexus/server/internal/trust/handler"
	"github.com/shopnexus/server/internal/trust/repository"
	"github.com/shopnexus/server/internal/trust/scammodel"
	"github.com/shopnexus/server/internal/trust/service"
	"github.com/shopnexus/server/internal/trust/worker"
)

// Settings is what trust's Mount takes beyond module.Deps: what the scam
// check needs, and search's cosine floors for the price signal.
type Settings struct {
	ScamModel *scammodel.Model
	// WebsiteOrigins are the marketplace's own, whose links are no sign,
	// and MarkKey is the key contacts are hashed under.
	WebsiteOrigins    []string
	MarkKey           []byte
	TextMin, PhotoMin float64
}

// Mount registers the trust endpoints, subscribes the scam worker to
// message.sent and account.deleted, and returns trust's Restate services and
// the Service screen reads ratings, reviews and warnings through.
func Mount(d module.Deps, s Settings, accounts accountsvc.Service, catalog catalogsvc.Service, deals dealsvc.Service,
	chats chatsvc.Service, media mediasvc.Service,
) module.Mounted[service.Service] {
	svc := service.New(service.Deps{
		Reviews: repository.NewReviews(d.Pool), Reports: repository.NewReports(d.Pool), Cases: repository.NewCases(d.Pool), Scams: repository.NewScamWarnings(d.Pool),
		Accounts: accounts, Catalog: catalog, Deals: deals, Chats: chats, Media: media, Model: s.ScamModel,
		Facts: []service.FactSource{
			service.AccountAge{Accounts: accounts},
			service.MarketGap{Catalog: catalog, TextMin: s.TextMin, PhotoMin: s.PhotoMin},
		},
		Rules: domain.NewRules(s.WebsiteOrigins), Marks: repository.NewScamMarks(d.Pool), MarkKey: s.MarkKey,
		Log: d.Log, Now: d.Now,
	})
	handler.New(svc, d.Log).Register(d.Router, d.Protect, d.Identify)
	registerGauges(d)
	w := worker.ScamWorker{Prefix: d.ServicePrefix, Trust: svc}
	d.Events.Subscribe(events.MessageSent, w.ServiceName(), "MessageSent")
	d.Events.Subscribe(events.AccountDeleted, w.ServiceName(), "AccountDeleted")
	return module.Mounted[service.Service]{Services: []restate.ServiceDefinition{restate.Reflect(w)}, Service: svc}
}
