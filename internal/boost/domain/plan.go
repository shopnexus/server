package domain

import (
	"encoding/json"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/platform/apperr"
)

var (
	ErrTermNotFound = apperr.New(apperr.KindNotFound, "plan_term_not_found", "no such plan purchase")
	ErrUnknownPlan  = apperr.New(apperr.KindInvalid, "unknown_plan", "no plan has that id")
	// ErrPlanActive is a purchase of another plan while one runs; the
	// running one ends first (BR-LST-08).
	ErrPlanActive = apperr.New(apperr.KindConflict, "plan_active", "another plan runs on the account")
	// ErrPlanPending is a purchase of another plan while one awaits payment.
	ErrPlanPending = apperr.New(apperr.KindConflict, "plan_pending", "another plan awaits payment")
	// ErrNoCredit is a boost paid with a plan's boost when none is left.
	ErrNoCredit = apperr.New(apperr.KindConflict, "no_boost_credit", "no plan boost is left")
)

// Plan is a seller plan: Days of Boosts to spend, for Price đồng. Basic,
// the free plan, is no plan.
type Plan struct {
	ID     string
	Days   int
	Price  int64
	Boosts int
}

// Plans are the plans sellers buy, cheapest first.
var Plans = []Plan{
	{ID: "plus", Days: 30, Price: 49_000, Boosts: 4},
	{ID: "shop", Days: 30, Price: 199_000, Boosts: 20},
}

// PlanOf finds a plan by its ID.
func PlanOf(id string) (Plan, bool) {
	for _, p := range Plans {
		if p.ID == id {
			return p, true
		}
	}
	return Plan{}, false
}

// Term is one paid stretch of a plan. A term paid while another of the
// same plan runs starts when that one ends: a renewal.
type Term struct{ s TermState }

// NewTerm is a purchase of plan, awaiting its payment. The first write ID
// is the id.
func NewTerm(id, seller, key uuid.UUID, plan Plan, payment uuid.UUID, now time.Time) Term {
	return Term{s: TermState{
		ID: id, SellerID: seller, RequestKey: key, Plan: plan.ID, Days: plan.Days, Price: plan.Price, Boosts: plan.Boosts,
		Status: StatusAwaiting, PaymentID: payment, CreatedAt: now, WriteID: id,
	}}
}

// Start runs a paid term from from, the later of its payment and the end
// of the seller's running term of the same plan, and reports whether it
// did. A term whose payment failed or expired starts too: paid money
// always buys the plan.
func (t *Term) Start(from time.Time) bool {
	switch t.s.Status {
	case StatusAwaiting, StatusFailed, StatusExpired:
	case StatusActive, StatusEnded:
		return false
	default:
		return false
	}
	ends := from.Add(time.Duration(t.s.Days) * Every)
	t.s.Status, t.s.StartsAt, t.s.EndsAt, t.s.ClosedAt = StatusActive, &from, &ends, nil
	return true
}

// Close ends a term awaiting payment whose payment failed or expired, with
// that status, and reports whether it did.
func (t *Term) Close(status Status, at time.Time) bool {
	if t.s.Status != StatusAwaiting || (status != StatusFailed && status != StatusExpired) {
		return false
	}
	t.s.Status, t.s.ClosedAt = status, &at
	return true
}

// Runs reports whether the term is paid and covers at.
func (t *Term) Runs(at time.Time) bool {
	return t.s.Status == StatusActive && !at.Before(*t.s.StartsAt) && at.Before(*t.s.EndsAt)
}

// Paid reports whether the term is paid and not over at at: running, or a
// renewal still to start.
func (t *Term) Paid(at time.Time) bool { return t.s.Status == StatusActive && at.Before(*t.s.EndsAt) }

// Left is the boosts still to spend.
func (t *Term) Left() int { return t.s.Boosts - t.s.BoostsUsed }

func (t *Term) ID() uuid.UUID        { return t.s.ID }
func (t *Term) Status() Status       { return t.s.Status }
func (t *Term) SellerID() uuid.UUID  { return t.s.SellerID }
func (t *Term) PaymentID() uuid.UUID { return t.s.PaymentID }
func (t *Term) Plan() string         { return t.s.Plan }

// EndsAt is when a paid term ends; nil before it is paid.
func (t *Term) EndsAt() *time.Time { return t.s.EndsAt }

// TermState is every stored field of a term. Stores only, and views.
type TermState struct {
	ID         uuid.UUID  `json:"id"`
	SellerID   uuid.UUID  `json:"seller_id"`
	RequestKey uuid.UUID  `json:"request_key"`
	Plan       string     `json:"plan"`
	Days       int        `json:"days"`
	Price      int64      `json:"price"`
	Boosts     int        `json:"boosts"`
	BoostsUsed int        `json:"boosts_used"`
	Status     Status     `json:"status"`
	PaymentID  uuid.UUID  `json:"payment_id"`
	CreatedAt  time.Time  `json:"created_at"`
	StartsAt   *time.Time `json:"starts_at,omitempty"`
	EndsAt     *time.Time `json:"ends_at,omitempty"`
	ClosedAt   *time.Time `json:"closed_at,omitempty"`
	WriteID    uuid.UUID  `json:"write_id"`
}

// RestoreTerm rebuilds a stored term. Stores only.
func RestoreTerm(st TermState) Term { return Term{s: st} }

// State returns every stored field.
func (t *Term) State() TermState { return t.s }

// Saved records that a store wrote t under writeID. Stores only.
func (t *Term) Saved(writeID uuid.UUID) { t.s.WriteID = writeID }

func (t Term) MarshalJSON() ([]byte, error) { return json.Marshal(t.s) }

func (t *Term) UnmarshalJSON(raw []byte) error { return json.Unmarshal(raw, &t.s) }
