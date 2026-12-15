package repository

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgSimilars struct{ db *pgxpool.Pool }

func NewSimilars(db *pgxpool.Pool) Similars { return pgSimilars{db} }

// expiredBatch is how many expired rankings a Put deletes: each Put writes
// one, so the expired never pile up.
const expiredBatch = 100

func (s pgSimilars) Get(ctx context.Context, listing uuid.UUID) (Similar, bool, error) {
	var out Similar
	err := s.db.QueryRow(ctx, `SELECT ranked, basis, computed_at FROM catalog.similar_listings WHERE listing_id = @id`,
		pgx.StrictNamedArgs{"id": listing}).Scan(&out.IDs, &out.Basis, &out.ComputedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Similar{}, false, nil
	}
	if err != nil {
		return Similar{}, false, fmt.Errorf("read similar listings: %w", err)
	}
	return out, true, nil
}

func (s pgSimilars) Put(ctx context.Context, listing uuid.UUID, sim Similar, expired time.Time) error {
	if sim.IDs == nil {
		sim.IDs = []uuid.UUID{}
	}
	_, err := s.db.Exec(ctx, `WITH expired AS (
    DELETE FROM catalog.similar_listings WHERE listing_id IN (
        SELECT listing_id FROM catalog.similar_listings WHERE computed_at < @expired AND listing_id <> @id
        ORDER BY computed_at LIMIT @batch FOR UPDATE SKIP LOCKED))
INSERT INTO catalog.similar_listings (listing_id, ranked, basis, computed_at) VALUES (@id, @ids, @basis, @at)
ON CONFLICT (listing_id) DO UPDATE SET ranked = excluded.ranked, basis = excluded.basis, computed_at = excluded.computed_at`,
		pgx.StrictNamedArgs{"id": listing, "ids": sim.IDs, "basis": sim.Basis, "at": sim.ComputedAt, "expired": expired, "batch": expiredBatch})
	if err != nil {
		return fmt.Errorf("keep similar listings: %w", err)
	}
	return nil
}
