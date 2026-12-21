package worker

import (
	"fmt"
	"time"
	"uuid"

	restate "github.com/restatedev/sdk-go"

	"github.com/shopnexus/server/internal/deal/service"
	"github.com/shopnexus/server/internal/platform/events"
)

// OfferExpiry drops open prices that waited domain.Waits.Offer: Mount
// subscribes Moved to deal.moved, and Moved sends Expire for each new
// offer or counter, delayed until it is due.
type OfferExpiry struct {
	Prefix string
	Deals  service.Service
}

func (w OfferExpiry) ServiceName() string { return w.Prefix + "DealOfferExpiry" }

// OfferRef names an open price by its deal and its time. Restate keeps it
// as the timer's input for the whole wait, so its JSON stays the same
// across releases.
type OfferRef struct {
	DealID uuid.UUID `json:"deal_id"`
	At     time.Time `json:"at"`
}

// Moved schedules the expiry of each offer or counter e carries. The send
// is keyed by the move, so a redelivered event schedules no second one.
func (w OfferExpiry) Moved(ctx restate.Context, e events.Event) error {
	waits, err := restate.Run(ctx, func(rc restate.RunContext) ([]service.OfferWait, error) {
		return w.Deals.OfferWaits(rc, e.SubjectID, service.MovedIDs(e))
	})
	if err != nil {
		return fmt.Errorf("deal %s moved: %w", e.SubjectID, err)
	}
	for _, o := range waits {
		restate.ServiceSend(ctx, w.ServiceName(), "Expire").Send(OfferRef{DealID: e.SubjectID, At: o.At},
			restate.WithDelay(o.Wait), restate.WithIdempotencyKey(o.MoveID.String()))
	}
	return nil
}

// Expire drops the open price ref names when it is still open.
func (w OfferExpiry) Expire(ctx restate.Context, ref OfferRef) error {
	if err := restate.RunVoid(ctx, func(rc restate.RunContext) error {
		return w.Deals.ExpireOffer(rc, ref.DealID, ref.At)
	}); err != nil {
		return fmt.Errorf("expire the open price of deal %s: %w", ref.DealID, err)
	}
	return nil
}
