// Package erasure deletes accounts: it asks deal for open orders and
// account to erase, and every module clears its own rows on
// account.deleted. It also erases quick accounts when their lifetime ends.
package erasure

import (
	restate "github.com/restatedev/sdk-go"

	accountsvc "github.com/shopnexus/server/internal/account/service"
	dealsvc "github.com/shopnexus/server/internal/deal/service"
	"github.com/shopnexus/server/internal/erasure/handler"
	"github.com/shopnexus/server/internal/erasure/service"
	"github.com/shopnexus/server/internal/erasure/worker"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/module"
)

// Mount registers DELETE /v1/accounts/me, subscribes the quick accounts'
// timer to account.created and returns its Restate service.
func Mount(d module.Deps, accounts accountsvc.Service, deals dealsvc.Service) []restate.ServiceDefinition {
	svc := service.New(service.Deps{Accounts: accounts, Deals: deals, Now: d.Now})
	handler.New(svc, d.Log).Register(d.Router, d.Protect)
	expiry := worker.QuickExpiry{Prefix: d.ServicePrefix, Erasure: svc}
	d.Events.Subscribe(events.AccountCreated, expiry.ServiceName(), "Created")
	return []restate.ServiceDefinition{restate.Reflect(expiry)}
}
