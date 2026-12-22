package service

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/catalog/domain"
)

// SearchCard is a listing as a search page and the seller view show it.
type SearchCard struct {
	ID            uuid.UUID        `json:"id"`
	Slug          string           `json:"slug"`
	SellerID      uuid.UUID        `json:"seller_id"`
	Title         string           `json:"title"`
	Price         int64            `json:"price"`
	CoverThumbURL string           `json:"cover_thumb_url,omitempty"`
	CategoryCode  string           `json:"category_code"`
	Condition     domain.Condition `json:"condition"`
	AllowOffers   bool             `json:"allow_offers"`
	Commune       string           `json:"commune"`
	CommuneCode   string           `json:"commune_code"`
	// Province is the name of the commune's province.
	Province string `json:"province"`
	// DistanceKm is whole kilometres from the search's origin, 0 under 1
	// km; absent without an origin.
	DistanceKm *int              `json:"distance_km,omitempty"`
	PriceDrop  *domain.PriceDrop `json:"price_drop,omitempty"`
	// PublishedAt is when the listing first went on sale, BumpedAt its
	// latest boost's move up, nil for none.
	PublishedAt *time.Time `json:"published_at,omitempty"`
	BumpedAt    *time.Time `json:"bumped_at,omitempty"`
	// PhotoThumbURLs are the thumbnails of the first CardPhotos photos, the
	// cover first.
	PhotoThumbURLs []string `json:"photo_thumb_urls,omitempty"`
}

// CardPhotos is how many photo thumbnails a card carries.
const CardPhotos = 5

func (c *Catalog) Search(ctx context.Context, s domain.Search) ([]SearchCard, error) {
	hits, err := c.d.Searches.Search(ctx, c.withVectors(s))
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	want := len(hits)
	if s.Keep > 0 {
		want = s.Keep
	}
	out := make([]SearchCard, 0, want)
	seen := map[[2]string]bool{}
	// A batch reads a quarter more listings than the cards still missing,
	// for those that left sale or repeat one kept.
	for start := 0; start < len(hits) && len(out) < want; {
		end := min(len(hits), start+(want-len(out))*5/4+1)
		ids := make([]uuid.UUID, 0, end-start)
		for _, h := range hits[start:end] {
			ids = append(ids, h.ID)
		}
		ls, err := c.d.Listings.GetMany(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("read listings: %w", err)
		}
		byID := make(map[uuid.UUID]*domain.Listing, len(ls))
		for i := range ls {
			byID[ls[i].ID()] = &ls[i]
		}
		inOrder := make([]domain.Listing, 0, len(ls))
		for _, id := range ids {
			// Every search finds active listings only; one that left sale
			// since, as in kept hits, or was deleted after the index scan is
			// gone, and so is one whose seller was suspended since.
			l, ok := byID[id]
			if !ok || l.PublicStatus() != domain.StatusActive {
				continue
			}
			if s.Keep > 0 {
				key := domain.RepeatKey(l.SellerID(), l.Title())
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			inOrder = append(inOrder, *l)
		}
		inOrder = inOrder[:min(len(inOrder), want-len(out))]
		cards, err := c.cards(ctx, inOrder, s.Filters.Origin)
		if err != nil {
			return nil, err
		}
		out = append(out, cards...)
		start = end
	}
	return out, nil
}

// cards are ls as cards, in order, each measured from origin when it is not
// nil; one query reads the communes of all of them.
func (c *Catalog) cards(ctx context.Context, ls []domain.Listing, origin *domain.Point) ([]SearchCard, error) {
	codes := make([]string, len(ls))
	for i := range ls {
		codes[i] = ls[i].CommuneCode()
	}
	places, err := c.Places(ctx, codes)
	if err != nil {
		return nil, err
	}
	now := c.d.Now()
	out := make([]SearchCard, len(ls))
	for i := range ls {
		l := &ls[i]
		place := places[l.CommuneCode()]
		out[i] = SearchCard{
			ID: l.ID(), Slug: l.Slug(), SellerID: l.SellerID(), Title: l.Title(), Price: l.Price(), CategoryCode: l.CategoryCode(),
			Condition: l.Condition(), AllowOffers: l.AllowOffers(), Commune: place.Commune.DisplayName,
			CommuneCode: l.CommuneCode(), Province: place.Province.DisplayName, PublishedAt: l.PublishedAt(), BumpedAt: l.BumpedAt(),
		}
		ps := l.Photos()
		if len(ps) > 0 && ps[0].Keys.Photo != "" {
			out[i].CoverThumbURL = c.d.Media.URL(ps[0].Keys.Thumb)
		}
		for _, p := range ps[:min(len(ps), CardPhotos)] {
			if p.Keys.Photo != "" {
				out[i].PhotoThumbURLs = append(out[i].PhotoThumbURLs, c.d.Media.URL(p.Keys.Thumb))
			}
		}
		if origin != nil {
			out[i].DistanceKm = new(domain.DistanceKm(*origin, l.Point()))
		}
		if d, ok := l.PriceDrop(now); ok {
			out[i].PriceDrop = &d
		}
	}
	return out, nil
}

func (c *Catalog) FindPlaces(ctx context.Context, names []string) (map[string]domain.Point, error) {
	found, err := c.d.Regions.FindPlaces(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("find places: %w", err)
	}
	out := make(map[string]domain.Point, len(found))
	for name, points := range found {
		if len(points) == 1 {
			out[name] = points[0]
		}
	}
	return out, nil
}

// withVectors sets the vector versions of a hybrid search.
func (c *Catalog) withVectors(s domain.Search) domain.Search {
	if s.Hybrid() {
		s.Vectors.TextVersion, s.Vectors.PhotoVersion = c.d.TextVersion, c.d.ImageVersion
	}
	return s
}

func (c *Catalog) Words(ctx context.Context, text string) ([]string, error) {
	words, err := c.d.Searches.Words(ctx, text)
	if err != nil {
		return nil, fmt.Errorf("split words: %w", err)
	}
	return words, nil
}
