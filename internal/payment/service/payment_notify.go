package service

import (
	"context"
	"errors"
	"uuid"

	"github.com/shopnexus/server/internal/payment/domain"
	"github.com/shopnexus/server/internal/provider/payment"
)

// Notify is UC-LST-03, step 8: the gateway reports a paid payment. Only a
// report whose secret key checks, of a known payment and its amount,
// moves it, and only once; a success after it failed or expired still
// marks it paid (A4). A report that is not a payment moves nothing. A bad
// key is E9's; a fault here the gateway sends again.
func (s *Payments) Notify(ctx context.Context, key string, body []byte) NotifyAnswer {
	if s.d.Gateway == nil {
		return NotifyBadKey
	}
	r, err := s.d.Gateway.Verify(key, body)
	switch {
	case errors.Is(err, payment.ErrBadKey):
		return NotifyBadKey
	case err != nil:
		s.d.Log.WarnContext(ctx, "read a payment report", "err", err)
		return NotifyDone
	case r.Status != payment.Paid:
		s.d.Log.InfoContext(ctx, "payment report with nothing to record", "ref", r.Ref, "code", r.Code)
		return NotifyDone
	}
	id, ok := payment.IDOf(r.Ref)
	if !ok {
		s.d.Log.WarnContext(ctx, "payment report of an unknown reference", "ref", r.Ref)
		return NotifyDone
	}
	err = s.report(ctx, id, result(r), s.d.Now(), uuid.NewV7(), uuid.NewV7())
	switch {
	case errors.Is(err, domain.ErrNotFound):
		s.d.Log.WarnContext(ctx, "payment report of an unknown payment", "payment", id)
		return NotifyDone
	case errors.Is(err, domain.ErrAmountMismatch):
		s.d.Log.ErrorContext(ctx, "payment report of another amount", "payment", id, "amount", r.Amount)
		return NotifyDone
	case err != nil:
		s.d.Log.ErrorContext(ctx, "record payment report", "payment", id, "err", err)
		return NotifyRetry
	default:
		return NotifyDone
	}
}
