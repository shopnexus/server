package service

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/boost/domain"
	"github.com/shopnexus/server/internal/boost/repository"
	paymentdomain "github.com/shopnexus/server/internal/payment/domain"
	paymentsvc "github.com/shopnexus/server/internal/payment/service"
)

// Plans is what GET /v1/plans answers. Credit is the package one of a
// plan's boosts buys.
type Plans struct {
	Items     []domain.Plan
	Credit    domain.Package
	Available bool
}

// TermView is a plan term as its seller reads it. PaymentURL and
// PaymentExpiresAt are there while it awaits payment.
type TermView struct {
	ID               uuid.UUID     `json:"id"`
	Plan             string        `json:"plan"`
	Days             int           `json:"days"`
	Price            int64         `json:"price"`
	Boosts           int           `json:"boosts"`
	BoostsLeft       int           `json:"boosts_left"`
	Status           domain.Status `json:"status"`
	PaymentURL       string        `json:"payment_url,omitempty"`
	PaymentExpiresAt *time.Time    `json:"payment_expires_at,omitempty"`
	StartsAt         *time.Time    `json:"starts_at,omitempty"`
	EndsAt           *time.Time    `json:"ends_at,omitempty"`
	ClosedAt         *time.Time    `json:"closed_at,omitempty"`
	CreatedAt        time.Time     `json:"created_at"`
}

// MyPlan is the seller's plan now: Plan is the running term's plan, basic
// without one; Terms are the running term, paid renewals and one awaiting
// payment, the earliest first. BoostsLeft is what the running term has.
type MyPlan struct {
	Plan       string     `json:"plan"`
	BoostsLeft int        `json:"boosts_left"`
	EndsAt     *time.Time `json:"ends_at,omitempty"`
	Terms      []TermView `json:"terms"`
}

// Basic is the free plan every seller has without a paid one.
const Basic = "basic"

// BuyPlanInput is a purchase of a plan under the app's key.
type BuyPlanInput struct {
	Seller uuid.UUID
	Plan   string
	Key    uuid.UUID
}

func (s *Boosts) Plans() Plans {
	out := Plans{Items: domain.Plans, Available: s.d.Payments.Available()}
	if len(s.d.Packages) > 0 {
		out.Credit = s.d.Packages[0]
	}
	return out
}

func termView(t domain.Term, p *paymentsvc.View) TermView {
	st := t.State()
	v := TermView{
		ID: st.ID, Plan: st.Plan, Days: st.Days, Price: st.Price, Boosts: st.Boosts, BoostsLeft: t.Left(), Status: st.Status,
		StartsAt: st.StartsAt, EndsAt: st.EndsAt, ClosedAt: st.ClosedAt, CreatedAt: st.CreatedAt,
	}
	if st.Status == domain.StatusAwaiting && p != nil {
		v.PaymentURL, v.PaymentExpiresAt = p.PayURL, &p.ExpiresAt
	}
	return v
}

func (s *Boosts) termViews(ctx context.Context, ts []domain.Term) ([]TermView, error) {
	var ids []uuid.UUID
	for i := range ts {
		if ts[i].Status() == domain.StatusAwaiting {
			ids = append(ids, ts[i].PaymentID())
		}
	}
	ps, err := s.d.Payments.Many(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read plan terms' payments: %w", err)
	}
	out := make([]TermView, len(ts))
	for i := range ts {
		var p *paymentsvc.View
		if got, ok := ps[ts[i].PaymentID()]; ok {
			p = &got
		}
		out[i] = termView(ts[i], p)
	}
	return out, nil
}

func (s *Boosts) oneTerm(ctx context.Context, t domain.Term) (TermView, error) {
	vs, err := s.termViews(ctx, []domain.Term{t})
	if err != nil {
		return TermView{}, err
	}
	return vs[0], nil
}

// BuyPlan is UC-LST-05: the checks, then a payment of the plan's price
// and the term awaiting it. A plan bought while the same one runs renews
// it: the new term starts when the running one ends. The store checks the
// seller's terms again under its lock.
func (s *Boosts) BuyPlan(ctx context.Context, in BuyPlanInput) (TermView, bool, error) {
	if !s.d.Payments.Available() {
		return TermView{}, false, paymentdomain.ErrUnavailable
	}
	plan, ok := domain.PlanOf(in.Plan)
	if !ok {
		return TermView{}, false, domain.ErrUnknownPlan
	}
	prior, err := s.d.Store.TermByKey(ctx, in.Seller, in.Key)
	switch {
	case err == nil:
		v, viewErr := s.oneTerm(ctx, prior)
		return v, false, viewErr
	case !errors.Is(err, domain.ErrTermNotFound):
		return TermView{}, false, fmt.Errorf("read the purchase of the key: %w", err)
	default:
	}
	refused, err := s.sellerRefusal(ctx, in.Seller)
	if err != nil {
		return TermView{}, false, err
	}
	if refused != nil {
		return TermView{}, false, refused
	}
	now := s.d.Now()
	terms, err := s.d.Store.Terms(ctx, in.Seller, now)
	if err != nil {
		return TermView{}, false, fmt.Errorf("read the seller's plans: %w", err)
	}
	for i := range terms {
		t := terms[i]
		switch {
		case t.Status() == domain.StatusActive && t.Plan() != plan.ID:
			return TermView{}, false, domain.ErrPlanActive
		case t.Status() == domain.StatusAwaiting && t.Plan() == plan.ID:
			v, viewErr := s.oneTerm(ctx, t)
			return v, false, viewErr
		case t.Status() == domain.StatusAwaiting:
			return TermView{}, false, domain.ErrPlanPending
		default:
		}
	}
	id := uuid.NewV7()
	p, err := s.d.Payments.Open(ctx, paymentsvc.OpenInput{
		Account: in.Seller, Product: paymentdomain.ProductPlan, ProductID: id, Amount: plan.Price,
	})
	if err != nil {
		return TermView{}, false, fmt.Errorf("open the plan's payment: %w", err)
	}
	t, existed, err := s.d.Store.InsertTerm(ctx, domain.NewTerm(id, in.Seller, in.Key, plan, p.ID, p.CreatedAt))
	if err != nil {
		return TermView{}, false, fmt.Errorf("store the plan term: %w", err)
	}
	if existed {
		v, viewErr := s.oneTerm(ctx, t)
		return v, false, viewErr
	}
	return termView(t, &p), true, nil
}

// Term reads one of the seller's terms; domain.ErrTermNotFound for
// another's.
func (s *Boosts) Term(ctx context.Context, seller, id uuid.UUID) (TermView, error) {
	t, err := s.d.Store.Term(ctx, id)
	if err != nil {
		return TermView{}, fmt.Errorf("read plan term %s: %w", id, err)
	}
	if t.SellerID() != seller {
		return TermView{}, domain.ErrTermNotFound
	}
	return s.oneTerm(ctx, t)
}

func (s *Boosts) MyPlan(ctx context.Context, seller uuid.UUID) (MyPlan, error) {
	now := s.d.Now()
	ts, err := s.d.Store.Terms(ctx, seller, now)
	if err != nil {
		return MyPlan{}, fmt.Errorf("read the seller's plans: %w", err)
	}
	vs, err := s.termViews(ctx, ts)
	if err != nil {
		return MyPlan{}, err
	}
	out := MyPlan{Plan: Basic, Terms: vs}
	for i := range ts {
		if !ts[i].Runs(now) {
			continue
		}
		out.Plan, out.BoostsLeft = ts[i].Plan(), out.BoostsLeft+ts[i].Left()
	}
	// The plan is paid until its last renewal ends.
	for i := range ts {
		if ts[i].Status() == domain.StatusActive && ts[i].Plan() == out.Plan {
			out.EndsAt = ts[i].EndsAt()
		}
	}
	return out, nil
}

// credit is the running term whose boost a boost bought now spends: the
// one that ends first with any left.
func (s *Boosts) credit(ctx context.Context, seller uuid.UUID, now time.Time) (uuid.UUID, error) {
	ts, err := s.d.Store.Terms(ctx, seller, now)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("read the seller's plans: %w", err)
	}
	for i := range ts {
		if ts[i].Runs(now) && ts[i].Left() > 0 {
			return ts[i].ID(), nil
		}
	}
	return uuid.UUID{}, domain.ErrNoCredit
}

// termPaid is UC-LST-05's payment landing: paid money always buys the
// plan, from the payment, or from the end of the seller's paid term of
// the same plan, a renewal.
func (s *Boosts) termPaid(ctx context.Context, payment uuid.UUID, from time.Time, writeID uuid.UUID) error {
	for range saveTries {
		t, err := s.d.Store.TermByPayment(ctx, payment)
		if errors.Is(err, domain.ErrTermNotFound) {
			s.d.Log.ErrorContext(ctx, "a payment landed for no plan term", "payment", payment)
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the plan term of payment %s: %w", payment, err)
		}
		if t.Status() == domain.StatusFailed || t.Status() == domain.StatusExpired {
			s.d.Log.ErrorContext(ctx, "a payment landed after its plan term closed", "term", t.ID(), "payment", payment)
		}
		ts, err := s.d.Store.Terms(ctx, t.SellerID(), from)
		if err != nil {
			return fmt.Errorf("read the seller's plans: %w", err)
		}
		start := from
		for i := range ts {
			o := ts[i]
			if o.ID() != t.ID() && o.Status() == domain.StatusActive && o.Plan() == t.Plan() && o.EndsAt().After(start) {
				start = *o.EndsAt()
			}
		}
		if !t.Start(start) {
			return nil
		}
		err = s.d.Store.SaveTerm(ctx, &t, writeID)
		if errors.Is(err, repository.ErrConflict) {
			continue
		}
		if err != nil {
			return fmt.Errorf("save plan term %s: %w", t.ID(), err)
		}
		return nil
	}
	return fmt.Errorf("save the plan term of payment %s: %w", payment, repository.ErrConflict)
}

// termClosed closes the term awaiting a payment that failed or expired.
func (s *Boosts) termClosed(ctx context.Context, payment uuid.UUID, status domain.Status, at time.Time, writeID uuid.UUID) error {
	for range saveTries {
		t, err := s.d.Store.TermByPayment(ctx, payment)
		if errors.Is(err, domain.ErrTermNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the plan term of payment %s: %w", payment, err)
		}
		if !t.Close(status, at) {
			return nil
		}
		err = s.d.Store.SaveTerm(ctx, &t, writeID)
		if errors.Is(err, repository.ErrConflict) {
			continue
		}
		if err != nil {
			return fmt.Errorf("save plan term %s: %w", t.ID(), err)
		}
		return nil
	}
	return fmt.Errorf("save the plan term of payment %s: %w", payment, repository.ErrConflict)
}
