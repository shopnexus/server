// Package service is module payment's use cases: a payment opened for a
// sale, the gateway's reports of it and its expiry.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"uuid"

	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/payment/domain"
	"github.com/shopnexus/server/internal/payment/repository"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/provider/payment"
)

// View is a payment as the modules that sell read it.
type View = domain.State

// OpenInput is a payment to open: amount for the product's row ProductID,
// paid by Account.
type OpenInput struct {
	Account   uuid.UUID
	Product   domain.Product
	ProductID uuid.UUID
	Amount    int64
}

// NotifyAnswer is what the IPN answers the gateway.
type NotifyAnswer int

const (
	// NotifyDone is a report recorded, or one there is nothing to record
	// from; the gateway need not send it again.
	NotifyDone NotifyAnswer = iota
	// NotifyBadKey is a report whose secret key does not check.
	NotifyBadKey
	// NotifyRetry is a fault here; the gateway sends the report again.
	NotifyRetry
)

// Service is module payment, as the modules that sell call it.
type Service interface {
	// Available reports whether this server takes payments; with
	// PAYMENT_SEPAY=off it takes none and Open is domain.ErrUnavailable.
	Available() bool
	// Open opens a payment and schedules its expiry ExpireAfter later. A
	// payment for the same product row already open is returned as it is.
	Open(ctx context.Context, in OpenInput) (View, error)
	// Get reads a payment; domain.ErrNotFound for none.
	Get(ctx context.Context, id uuid.UUID) (View, error)
	// Many reads the payments among ids, keyed by ID.
	Many(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]View, error)
	// Checkout is the form that opens a pending payment's page at the
	// gateway; domain.ErrNotFound for none, or one past its expiry. With
	// web the gateway sends the payer back with ?to=web.
	Checkout(ctx context.Context, id uuid.UUID, english, web bool) (payment.Form, error)
	// Notify records the gateway's server-to-server report (IPN): the
	// X-Secret-Key header's value and the body.
	Notify(ctx context.Context, key string, body []byte) NotifyAnswer
	// Returned reads the payment the gateway sent the payer back from,
	// after asking the gateway about it while it is pending.
	Returned(ctx context.Context, id uuid.UUID) (Return, error)
	// DevPayment reads a pending payment for the fake's page; Fake only.
	DevPayment(ctx context.Context, id uuid.UUID) (View, error)
	// DevPay pays or cancels a pending payment as the fake's payer would.
	DevPay(ctx context.Context, id uuid.UUID, paid bool) error
}

// Deps is what the service needs. Gateway is nil when the server takes no
// payments. PublicURL is the server's public origin, which the checkout
// and return pages are under.
type Deps struct {
	Store     repository.Store
	Gateway   payment.Client
	PublicURL string
	Ingress   *ingress.Client
	Prefix    string
	Now       func() time.Time
	Log       *slog.Logger
}

// Payments implements Service.
type Payments struct{ d Deps }

var _ Service = (*Payments)(nil)

func New(d Deps) *Payments { return &Payments{d: d} }

func (s *Payments) Available() bool { return s.d.Gateway != nil }

func (s *Payments) Get(ctx context.Context, id uuid.UUID) (View, error) {
	p, err := s.d.Store.Get(ctx, id)
	if err != nil {
		return View{}, fmt.Errorf("read payment %s: %w", id, err)
	}
	return p.State(), nil
}

func (s *Payments) Many(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]View, error) {
	ps, err := s.d.Store.GetMany(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read payments: %w", err)
	}
	out := make(map[uuid.UUID]View, len(ps))
	for id := range ps {
		p := ps[id]
		out[id] = p.State()
	}
	return out, nil
}

// saveTries bounds the reads again after a save that lost a race.
const saveTries = 5

// change reads payment id, lets f change it, and saves it under writeID
// with an event of the kind f returns; f returning no kind saves nothing.
// A save that lost a race reads again. The event's ID is eventID.
func (s *Payments) change(ctx context.Context, id, writeID, eventID uuid.UUID, at time.Time,
	f func(p *domain.Payment) (events.Kind, error),
) error {
	for range saveTries {
		p, err := s.d.Store.Get(ctx, id)
		if err != nil {
			return fmt.Errorf("read payment %s: %w", id, err)
		}
		kind, err := f(&p)
		if err != nil || kind == "" {
			return err
		}
		err = s.d.Store.Save(ctx, &p, writeID, events.Event{ID: eventID, Kind: kind, SubjectID: id, OccurredAt: at})
		if errors.Is(err, repository.ErrConflict) {
			continue
		}
		if err != nil {
			return fmt.Errorf("save payment %s: %w", id, err)
		}
		return nil
	}
	return fmt.Errorf("save payment %s: %w", id, repository.ErrConflict)
}

// report records r on payment id: payment.succeeded or payment.failed when
// it changed the payment.
func (s *Payments) report(ctx context.Context, id uuid.UUID, r domain.Result, at time.Time, writeID, eventID uuid.UUID) error {
	return s.change(ctx, id, writeID, eventID, at, func(p *domain.Payment) (events.Kind, error) {
		outcome, err := p.Report(r, at)
		switch {
		case err != nil:
			return "", err
		case outcome == domain.Paid:
			return events.PaymentSucceeded, nil
		case outcome == domain.Failed:
			return events.PaymentFailed, nil
		default:
			return "", nil
		}
	})
}

// result is a gateway's final result as the domain reads it.
func result(r payment.Result) domain.Result {
	return domain.Result{Amount: r.Amount, Paid: r.Status == payment.Paid, ResultCode: r.Code, GatewayRef: r.OrderID, Method: r.Method}
}

// page is the address of one of a payment's pages: checkout or return.
func (s *Payments) page(id uuid.UUID, name string) string {
	return s.d.PublicURL + "/v1/payments/" + id.String() + "/" + name
}
