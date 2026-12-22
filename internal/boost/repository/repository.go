// Package repository stores module boost's purchases.
package repository

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/boost/domain"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/page"
)

// ErrConflict is a save that lost to another write; the caller reads again.
var ErrConflict = errors.New("boost: changed meanwhile")

// Store stores boosts. Inserts for one listing take its lock, so the
// listing's live boost is read one purchase at a time.
type Store interface {
	// Insert stores b, awaiting payment, and returns it with false. It
	// returns instead, with true: the boost the seller's key made already,
	// or the listing's boost of the same package awaiting payment. A
	// running one is domain.ErrActive with its ID, one of another package
	// awaiting payment domain.ErrPending with its ID. A deleted seller is
	// accountdomain.ErrSessionRevoked. A boost with a term ID spends one of
	// that term's boosts, domain.ErrNoCredit when none is left, and finds
	// no boost awaiting payment: that is domain.ErrPending.
	Insert(ctx context.Context, b domain.Boost) (domain.Boost, bool, error)
	// ByKey reads the boost seller's key made; domain.ErrNotFound for none.
	ByKey(ctx context.Context, seller, key uuid.UUID) (domain.Boost, error)
	// Get reads a boost; domain.ErrNotFound for none.
	Get(ctx context.Context, id uuid.UUID) (domain.Boost, error)
	// ByPayment reads the boost a payment pays for; domain.ErrNotFound for
	// none.
	ByPayment(ctx context.Context, payment uuid.UUID) (domain.Boost, error)
	// Live reads the boost awaiting payment or running on each of
	// listings, keyed by listing.
	Live(ctx context.Context, listings []uuid.UUID) (map[uuid.UUID]domain.Boost, error)
	// OfListing reads the listing's boosts newest first, below p's cursor,
	// at most p.Fetch().
	OfListing(ctx context.Context, listing uuid.UUID, p page.Request) ([]domain.Boost, error)
	// Save writes b under writeID with evs when its write ID is still the
	// stored one; ErrConflict otherwise, and nothing is written.
	Save(ctx context.Context, b *domain.Boost, writeID uuid.UUID, evs ...events.Event) error

	// InsertTerm stores t, awaiting payment, and returns it with false. It
	// returns instead, with true: the term the seller's key made, or the
	// seller's term of the same plan awaiting payment. Another plan paid
	// and not over is domain.ErrPlanActive, another awaiting payment
	// domain.ErrPlanPending.
	InsertTerm(ctx context.Context, t domain.Term) (domain.Term, bool, error)
	// TermByKey reads the term seller's key made; domain.ErrTermNotFound
	// for none, as for the other reads of one term.
	TermByKey(ctx context.Context, seller, key uuid.UUID) (domain.Term, error)
	Term(ctx context.Context, id uuid.UUID) (domain.Term, error)
	TermByPayment(ctx context.Context, payment uuid.UUID) (domain.Term, error)
	// Terms reads the seller's terms awaiting payment, or paid and not
	// over at at, the earliest first.
	Terms(ctx context.Context, seller uuid.UUID, at time.Time) ([]domain.Term, error)
	// SaveTerm writes t's status and dates under writeID when its write ID
	// is still the stored one; ErrConflict otherwise.
	SaveTerm(ctx context.Context, t *domain.Term, writeID uuid.UUID) error
}
