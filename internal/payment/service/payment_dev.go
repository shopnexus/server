package service

import (
	"context"
	"fmt"
	"uuid"

	"github.com/shopnexus/server/internal/payment/domain"
	"github.com/shopnexus/server/internal/provider/payment"
)

// pending reads a payment the fake still waits on; domain.ErrNotFound for
// another, one past its expiry, or when the gateway is not the fake.
func (s *Payments) pending(ctx context.Context, id uuid.UUID) (payment.Fake, domain.Payment, error) {
	fake, ok := s.d.Gateway.(payment.Fake)
	if !ok {
		return payment.Fake{}, domain.Payment{}, domain.ErrNotFound
	}
	p, err := s.d.Store.Get(ctx, id)
	if err != nil {
		return payment.Fake{}, domain.Payment{}, fmt.Errorf("read payment %s: %w", id, err)
	}
	if p.Status() != domain.StatusPending || !s.d.Now().Before(p.State().ExpiresAt) {
		return payment.Fake{}, domain.Payment{}, domain.ErrNotFound
	}
	return fake, p, nil
}

func (s *Payments) DevPayment(ctx context.Context, id uuid.UUID) (View, error) {
	_, p, err := s.pending(ctx, id)
	if err != nil {
		return View{}, err
	}
	return p.State(), nil
}

// DevPay does what SePay does once the payer acts. Pay sends the IPN SePay
// would, in process and through the same key check. Cancel records what
// the return page would once SePay answered CANCELLED.
func (s *Payments) DevPay(ctx context.Context, id uuid.UUID, paid bool) error {
	fake, p, err := s.pending(ctx, id)
	if err != nil {
		return err
	}
	if !paid {
		err = s.report(ctx, id, domain.Result{Amount: p.Amount(), ResultCode: "CANCELLED"}, s.d.Now(), uuid.NewV7(), uuid.NewV7())
		return err
	}
	if a := s.Notify(ctx, payment.FakeKey, fake.IPN(id, p.Amount(), s.d.Now())); a != NotifyDone {
		return fmt.Errorf("fake IPN of payment %s answered %d", id, a)
	}
	return nil
}
