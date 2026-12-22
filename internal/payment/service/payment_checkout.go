package service

import (
	"context"
	"fmt"
	"uuid"

	"github.com/shopnexus/server/internal/payment/domain"
	"github.com/shopnexus/server/internal/provider/payment"
)

// description is the line every payment shows at the gateway; the
// gateway names the payment by its reference.
const description = "ShopNexus"

// Checkout is UC-LST-03, step 7: the payer's browser opens the payment.
// Only a pending payment before its expiry gets the gateway's form, so a
// page left open past it takes no money.
func (s *Payments) Checkout(ctx context.Context, id uuid.UUID, english, web bool) (payment.Form, error) {
	if s.d.Gateway == nil {
		return payment.Form{}, domain.ErrNotFound
	}
	p, err := s.d.Store.Get(ctx, id)
	if err != nil {
		return payment.Form{}, fmt.Errorf("read payment %s: %w", id, err)
	}
	if p.Status() != domain.StatusPending || !s.d.Now().Before(p.State().ExpiresAt) {
		return payment.Form{}, domain.ErrNotFound
	}
	back := s.page(id, "return")
	if web {
		back += "?to=web"
	}
	return s.d.Gateway.Form(payment.Order{
		ID: id, Amount: p.Amount(), Description: description, English: english, ReturnURL: back,
	}), nil
}
