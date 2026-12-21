package service

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/deal/domain"
	"github.com/shopnexus/server/internal/deal/repository"
)

// OfferWait is an open price an offer or counter move made: the move, the
// price's time, which names it, and how long it still waits, 0 when due.
type OfferWait struct {
	MoveID uuid.UUID     `json:"move_id"`
	At     time.Time     `json:"at"`
	Wait   time.Duration `json:"wait"`
}

func (s *Deals) OfferWaits(ctx context.Context, dealID uuid.UUID, ids []uuid.UUID) ([]OfferWait, error) {
	moves, err := s.d.Deals.MovesOf(ctx, dealID, ids)
	if err != nil {
		return nil, fmt.Errorf("read moves: %w", err)
	}
	now := s.d.Now()
	var out []OfferWait
	for _, m := range moves {
		if m.Kind != domain.MoveOffer && m.Kind != domain.MoveCounter {
			continue
		}
		out = append(out, OfferWait{MoveID: m.ID, At: m.At, Wait: max(m.At.Add(s.d.Waits.Offer).Sub(now), 0)})
	}
	return out, nil
}

// ExpireOffer drops the deal's open price made at at, as the system. Any
// other open price, or none, changes nothing, so a late or repeated call
// is harmless. A deal another write changed meanwhile fails the call, and
// the worker's retry reads it again.
func (s *Deals) ExpireOffer(ctx context.Context, dealID uuid.UUID, at time.Time) error {
	d, err := s.d.Deals.Get(ctx, dealID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get deal: %w", err)
	}
	now := s.d.Now()
	if errors.Is(d.OfferExpired(at, now), domain.ErrMoveNotAllowed) {
		return nil
	}
	if err = s.d.Deals.Save(ctx, &d, uuid.NewV7(), uuid.Nil(), moved(d.ID(), now)); err != nil {
		return fmt.Errorf("save deal: %w", err)
	}
	return nil
}
