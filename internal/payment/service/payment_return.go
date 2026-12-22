package service

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/shopnexus/server/internal/payment/domain"
	"github.com/shopnexus/server/internal/provider/payment"
)

// Return is the payment the gateway sent the payer back from; Found is
// false for an unknown one.
type Return struct {
	Found   bool
	Payment View
}

// Returned is UC-LST-03, step 9: the payer's browser comes back, from a
// success, an error or a cancel alike. The redirect itself says nothing:
// a pending payment makes the server ask the gateway, and only its answer
// is recorded: paid (A7) or cancelled (E8). One the gateway still takes
// money for stays pending for the IPN or the expiry.
func (s *Payments) Returned(ctx context.Context, id uuid.UUID) (Return, error) {
	p, err := s.d.Store.Get(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return Return{}, nil
	}
	if err != nil {
		return Return{}, fmt.Errorf("read payment %s: %w", id, err)
	}
	if p.Status() != domain.StatusPending || s.d.Gateway == nil {
		return Return{Found: true, Payment: p.State()}, nil
	}
	got, err := s.d.Gateway.Query(ctx, payment.Ref(id))
	switch {
	case err == nil && got.Status != payment.Pending:
		now := s.d.Now()
		if err = s.report(ctx, id, result(got), now, uuid.NewV7(), uuid.NewV7()); err != nil && !errors.Is(err, domain.ErrAmountMismatch) {
			return Return{}, err
		}
		if p, err = s.d.Store.Get(ctx, id); err != nil {
			return Return{}, fmt.Errorf("read payment %s: %w", id, err)
		}
	case err != nil && !errors.Is(err, payment.ErrNotFound):
		s.d.Log.WarnContext(ctx, "ask the gateway about a returned payment", "payment", id, "err", err)
	default: // not paid yet; the IPN or the expiry records it
	}
	return Return{Found: true, Payment: p.State()}, nil
}
