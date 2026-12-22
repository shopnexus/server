package service

import (
	"context"
	"fmt"
	"uuid"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/payment/domain"
)

// Open is UC-LST-03, step 6: the payment and its page, the server's own
// checkout page, which sends the payer on to the gateway's. The expiry is
// scheduled before the row exists, so no payment goes unexpired; an expiry
// that finds no row, after a lost race, does nothing.
func (s *Payments) Open(ctx context.Context, in OpenInput) (View, error) {
	if s.d.Gateway == nil {
		return View{}, domain.ErrUnavailable
	}
	now := s.d.Now()
	id := uuid.NewV7()
	p := domain.NewPayment(id, in.Account, in.Product, in.ProductID, in.Amount, string(s.d.Gateway.Gateway()), s.page(id, "checkout"), now)
	if _, err := ingress.ServiceSend[uuid.UUID](s.d.Ingress, s.d.Prefix+flows, "Expire").
		Send(ctx, id, restate.WithDelay(domain.ExpireAfter), restate.WithIdempotencyKey("expire-"+id.String())); err != nil {
		return View{}, fmt.Errorf("schedule the payment's expiry: %w", err)
	}
	stored, err := s.d.Store.Insert(ctx, p)
	if err != nil {
		return View{}, fmt.Errorf("store the payment: %w", err)
	}
	return stored.State(), nil
}
