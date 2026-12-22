package service

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/repository"
)

// Similar ranks a listing's similar listings once and keeps the ranking,
// keyed by what it read of the source: an edit or a new vector moves the
// basis, and the next view ranks again, as does one after domain.SimilarTTL.
// The basis is read before the vectors, so a vector written in between
// leaves a basis that no longer matches. A ranking runs apart from ctx, so
// a caller gone still keeps it, and the views of one listing share it.
func (c *Catalog) Similar(ctx context.Context, listing uuid.UUID) ([]uuid.UUID, error) {
	l, err := c.d.Listings.Get(ctx, listing)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the listing: %w", err)
	}
	if !slices.Contains(domain.Public, l.PublicStatus()) {
		return nil, domain.ErrNotFound
	}
	state, err := c.d.Vectors.State(ctx, listing, c.d.TextVersion, c.d.ImageVersion)
	if err != nil {
		return nil, fmt.Errorf("read the listing's vectors: %w", err)
	}
	src := domain.SimilarSource{
		Title: l.Title(), Category: l.CategoryCode(), Price: l.Price(), TextHash: state.TextHash, Photos: state.Photos,
		TextVersion: c.d.TextVersion, PhotoVersion: c.d.ImageVersion, TextMin: c.d.TextMin, PhotoMin: c.d.PhotoMin,
	}
	basis := src.Basis()
	kept, found, err := c.d.Similars.Get(ctx, listing)
	if err != nil {
		return nil, fmt.Errorf("read the kept ranking: %w", err)
	}
	now := c.d.Now()
	if found && bytes.Equal(kept.Basis, basis) && now.Sub(kept.ComputedAt) < domain.SimilarTTL {
		return kept.IDs, nil
	}
	ranked := c.similar.DoChan(listing.String()+hex.EncodeToString(basis), func() (any, error) {
		return c.rankSimilar(context.WithoutCancel(ctx), listing, src, basis, now)
	})
	select {
	case r := <-ranked:
		if r.Err != nil {
			return nil, r.Err
		}
		ids, ok := r.Val.([]uuid.UUID)
		if !ok {
			return nil, fmt.Errorf("the shared ranking returned %T", r.Val)
		}
		return ids, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("rank similar listings: %w", ctx.Err())
	}
}

// rankSimilar runs the ranking of src, the listing left out, and keeps it.
func (c *Catalog) rankSimilar(ctx context.Context, listing uuid.UUID, src domain.SimilarSource, basis []byte, now time.Time) ([]uuid.UUID, error) {
	text, photo, err := c.d.Vectors.Source(ctx, listing, src.TextVersion, src.PhotoVersion)
	if err != nil {
		return nil, fmt.Errorf("read the listing's vectors: %w", err)
	}
	s := domain.Search{
		Sort: domain.SortRelevance, Limit: domain.SimilarDepth, Weights: domain.FuseSimilar,
		Vectors: domain.Vectors{
			Text: text, Photo: photo, TextVersion: src.TextVersion, PhotoVersion: src.PhotoVersion,
			TextMin: src.TextMin, PhotoMin: src.PhotoMin,
		},
		ExcludeListings: []uuid.UUID{listing},
	}
	s.Phrases, s.Boosts = src.Terms()
	hits, err := c.d.Searches.Search(ctx, s)
	if err != nil {
		return nil, fmt.Errorf("rank similar listings: %w", err)
	}
	ids := make([]uuid.UUID, len(hits))
	for i, h := range hits {
		ids[i] = h.ID
	}
	if err = c.d.Similars.Put(ctx, listing, repository.Similar{IDs: ids, Basis: basis, ComputedAt: now},
		now.Add(-domain.SimilarTTL)); err != nil {
		c.d.Log.WarnContext(ctx, "keep similar listings", "listing", listing, "err", err)
	}
	return ids, nil
}
