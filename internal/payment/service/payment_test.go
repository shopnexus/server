package service_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/account/accounttest"
	"github.com/shopnexus/server/internal/payment/domain"
	"github.com/shopnexus/server/internal/payment/repository"
	"github.com/shopnexus/server/internal/payment/service"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
	"github.com/shopnexus/server/internal/platform/restatex/restatetest"
	"github.com/shopnexus/server/internal/provider/payment"
)

// gateway is the fake whose query answers each payment in known as it is
// there; the fake itself knows none. Its cancel refuses paid ones, as
// SePay would, and records the others.
type gateway struct {
	payment.Fake

	known     map[uuid.UUID]payment.Status
	cancelled map[string]bool
}

func (g gateway) Query(_ context.Context, ref string) (payment.Result, error) {
	id, _ := payment.IDOf(ref)
	st, ok := g.known[id]
	if !ok {
		return payment.Result{}, payment.ErrNotFound
	}
	return payment.Result{Ref: ref, Amount: 15_000, Status: st, Code: string(st), OrderID: "SEPAY-77", Method: "BANK_TRANSFER"}, nil
}

func (g gateway) Cancel(_ context.Context, ref string) error {
	id, _ := payment.IDOf(ref)
	if g.known[id] == payment.Paid {
		return payment.RefusedError{Status: 400, Message: "paid"}
	}
	g.cancelled[ref] = true
	return nil
}

type env struct {
	db       *pgxpool.Pool
	payments *service.Payments
	flows    service.Flows
	client   *ingress.Client
	gateway  gateway
	account  uuid.UUID
}

func newEnv(t *testing.T) env {
	t.Helper()
	db := pgtest.New(t)
	in, prefix := restatetest.Ingress(t), restatetest.Prefix()
	g := gateway{payment.Fake{PagesURL: "http://api.test/v1/dev/payments"}, map[uuid.UUID]payment.Status{}, map[string]bool{}}
	s := service.New(service.Deps{
		Store: repository.NewStore(db), Gateway: g, PublicURL: "http://api.test", Ingress: in, Prefix: prefix, Now: time.Now,
		Log: slog.New(slog.DiscardHandler),
	})
	f := service.Flows{Payments: s}
	return env{db: db, payments: s, flows: f, client: restatetest.Start(t, restate.Reflect(f)), gateway: g, account: accounttest.New(t, db)}
}

func (e env) open(t *testing.T) service.View {
	t.Helper()
	p, err := e.payments.Open(context.Background(), service.OpenInput{
		Account: e.account, Product: domain.ProductBoost, ProductID: uuid.NewV7(), Amount: 15_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// expire runs the expiry of payment id now.
func (e env) expire(t *testing.T, id uuid.UUID) {
	t.Helper()
	if _, err := ingress.Service[uuid.UUID, restate.Void](e.client, e.flows.ServiceName(), "Expire").Request(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}

func (e env) events(t *testing.T, id uuid.UUID, kind string) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(context.Background(), `SELECT count(*) FROM platform.events WHERE subject_id = $1 AND kind = $2`, id, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A payment still pending at its expiry is cancelled at the gateway, then
// asked about: one the gateway knows paid is recorded paid, one it does
// not know expires.
//
// UC-LST-03 A3.
func TestPaymentExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	lost, never := e.open(t), e.open(t)
	if lost.ExpiresAt.Sub(lost.CreatedAt) != domain.ExpireAfter || lost.PayURL != "http://api.test/v1/payments/"+lost.ID.String()+"/checkout" {
		t.Fatalf("opened %+v", lost)
	}
	e.gateway.known[lost.ID] = payment.Paid
	e.expire(t, lost.ID)
	e.expire(t, never.ID)
	if p, _ := e.payments.Get(ctx, lost.ID); p.Status != domain.StatusPaid || p.GatewayRef != "SEPAY-77" || e.events(t, lost.ID, "payment.succeeded") != 1 {
		t.Fatalf("lost IPN %+v", p)
	}
	if p, _ := e.payments.Get(ctx, never.ID); p.Status != domain.StatusExpired || e.events(t, never.ID, "payment.expired") != 1 {
		t.Fatalf("never paid %+v", p)
	}
	if !e.gateway.cancelled[payment.Ref(never.ID)] || e.gateway.cancelled[payment.Ref(lost.ID)] {
		t.Fatalf("cancelled %v", e.gateway.cancelled)
	}
	// An expiry again, or of a payment never stored, changes nothing.
	e.expire(t, never.ID)
	e.expire(t, uuid.NewV7())
	if e.events(t, never.ID, "payment.expired") != 1 {
		t.Fatal("expired twice")
	}
}

// The IPN records a report whose key checks once, of a known payment and
// its amount, and a success after the payment expired still marks it
// paid; the return page records only what the gateway answers.
//
// UC-LST-03 A4, A7, E8, E9.
func TestPaymentReports(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	now := time.Now()
	p := e.open(t)
	answer := func(name, key string, body []byte, want service.NotifyAnswer) {
		t.Helper()
		if got := e.payments.Notify(ctx, key, body); got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
	// E9
	answer("a wrong key", "nope", e.gateway.IPN(p.ID, 15_000, now), service.NotifyBadKey)
	answer("an unknown payment", payment.FakeKey, e.gateway.IPN(uuid.NewV7(), 15_000, now), service.NotifyDone)
	answer("another amount", payment.FakeKey, e.gateway.IPN(p.ID, 14_000, now), service.NotifyDone)
	answer("a body it cannot read", payment.FakeKey, []byte("{"), service.NotifyDone)
	if got, _ := e.payments.Get(ctx, p.ID); got.Status != domain.StatusPending {
		t.Fatalf("after bad reports %+v", got)
	}
	// A4
	e.expire(t, p.ID)
	answer("paid after it expired", payment.FakeKey, e.gateway.IPN(p.ID, 15_000, now), service.NotifyDone)
	answer("paid again", payment.FakeKey, e.gateway.IPN(p.ID, 15_000, now), service.NotifyDone)
	if got, _ := e.payments.Get(ctx, p.ID); got.Status != domain.StatusPaid || got.ClosedAt != nil || got.BankCode != "BANK_TRANSFER" ||
		e.events(t, p.ID, "payment.succeeded") != 1 {
		t.Fatalf("after the late success %+v", got)
	}

	// A7: a return records nothing until the gateway says paid.
	q := e.open(t)
	if r, err := e.payments.Returned(ctx, q.ID); err != nil || !r.Found || r.Payment.Status != domain.StatusPending {
		t.Fatalf("return before the gateway knows %+v %v", r, err)
	}
	e.gateway.known[q.ID] = payment.Pending
	if r, err := e.payments.Returned(ctx, q.ID); err != nil || r.Payment.Status != domain.StatusPending {
		t.Fatalf("return the gateway still waits on %+v %v", r, err)
	}
	e.gateway.known[q.ID] = payment.Paid
	if r, err := e.payments.Returned(ctx, q.ID); err != nil || r.Payment.Status != domain.StatusPaid {
		t.Fatalf("return the gateway confirms %+v %v", r, err)
	}
	// E8: the payer cancelled at the gateway.
	c := e.open(t)
	e.gateway.known[c.ID] = payment.Cancelled
	if r, err := e.payments.Returned(ctx, c.ID); err != nil || r.Payment.Status != domain.StatusFailed || e.events(t, c.ID, "payment.failed") != 1 {
		t.Fatalf("return of a cancel %+v %v", r, err)
	}
	if r, err := e.payments.Returned(ctx, uuid.NewV7()); err != nil || r.Found {
		t.Fatalf("return of no payment %+v %v", r, err)
	}
}

// The checkout page hands out the gateway's form only for a pending
// payment before its expiry, and the fake's page likewise takes no payment
// from then on, so a late press records nothing.
//
// UC-LST-03 A4.
func TestPaymentPagesExpire(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	p := e.open(t)
	// The dev page is served for the fake itself.
	at := func(now time.Time) *service.Payments {
		return service.New(service.Deps{
			Store: repository.NewStore(e.db), Gateway: e.gateway.Fake, PublicURL: "http://api.test", Now: func() time.Time { return now },
			Log: slog.New(slog.DiscardHandler),
		})
	}
	early := at(p.ExpiresAt.Add(-time.Second))
	if f, err := early.Checkout(ctx, p.ID, false, false); err != nil || f.Action != "http://api.test/v1/dev/payments/"+p.ID.String() || len(f.Fields) != 0 {
		t.Fatalf("the checkout in time: %+v %v", f, err)
	}
	// From the website the page goes back with to=web.
	if f, err := early.Checkout(ctx, p.ID, false, true); err != nil || len(f.Fields) != 1 || f.Fields[0] != (payment.Field{Name: "to", Value: "web"}) {
		t.Fatalf("the website's checkout: %+v %v", f, err)
	}
	if _, err := early.DevPayment(ctx, p.ID); err != nil {
		t.Fatalf("the page in time: %v", err)
	}
	late := at(p.ExpiresAt)
	if _, err := late.Checkout(ctx, p.ID, false, false); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("the checkout at expiry: %v", err)
	}
	if _, err := late.DevPayment(ctx, p.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("the page at expiry: %v", err)
	}
	if err := late.DevPay(ctx, p.ID, true); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("paying at expiry: %v", err)
	}
	if got, _ := e.payments.Get(ctx, p.ID); got.Status != domain.StatusPending {
		t.Fatalf("after a late press %+v", got)
	}
}
