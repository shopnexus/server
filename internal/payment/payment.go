// Package payment is the platform's own takings: one payment per purchase
// through a gateway, SePay or its fake, and never given back.
// The modules that sell open payments through its Service and hear what
// became of them through payment.* events; payment never imports them.
package payment

import (
	restate "github.com/restatedev/sdk-go"

	"github.com/shopnexus/server/internal/payment/handler"
	"github.com/shopnexus/server/internal/payment/repository"
	"github.com/shopnexus/server/internal/payment/service"
	"github.com/shopnexus/server/internal/platform/module"
	provider "github.com/shopnexus/server/internal/provider/payment"
)

// Mount registers the payment pages and the gateway's routes, the dev page
// only with the fake, and returns payment's Restate service and Service. A
// nil gateway takes no payments. The pages are under publicURL, the
// server's public origin; a payment opened from the website goes back to
// website, its origin, when it is set.
func Mount(d module.Deps, gateway provider.Client, publicURL, website string) module.Mounted[service.Service] {
	svc := service.New(service.Deps{
		Store: repository.NewStore(d.Pool), Gateway: gateway, PublicURL: publicURL, Ingress: d.Ingress, Prefix: d.ServicePrefix,
		Now: d.Now, Log: d.Log,
	})
	_, fake := gateway.(provider.Fake)
	handler.New(svc, d.Log, website).Register(d.Router, fake)
	return module.Mounted[service.Service]{Services: []restate.ServiceDefinition{restate.Reflect(service.Flows{Payments: svc})}, Service: svc}
}
