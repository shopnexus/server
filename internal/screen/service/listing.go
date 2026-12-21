package service

import (
	"context"
	"fmt"
	"time"
	"uuid"

	chototsvc "github.com/shopnexus/server/internal/chotot/service"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
	boostsvc "github.com/shopnexus/server/internal/boost/service"
	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	chatdomain "github.com/shopnexus/server/internal/chat/domain"
	dealsvc "github.com/shopnexus/server/internal/deal/service"
	"github.com/shopnexus/server/internal/platform/locale"
	trustdomain "github.com/shopnexus/server/internal/trust/domain"
	trustsvc "github.com/shopnexus/server/internal/trust/service"
)

// ListingScreen is the ListingScreen schema in api/schemas/screen_listing.yaml.
// DistanceKm is nil without a position; it sits beside the listing because
// it depends on the request.
type ListingScreen struct {
	Listing    catalogsvc.ListingView `json:"listing"`
	DistanceKm *int                   `json:"distance_km,omitempty"`
	Seller     SellerSummary          `json:"seller"`
	Viewer     *ListingViewer         `json:"viewer,omitempty"`
	// Boost is the listing's live boost, and Boostable whether a package
	// may be bought for it now; both for its seller only.
	Boost     *boostsvc.View `json:"boost,omitempty"`
	Boostable *bool          `json:"boostable,omitempty"`
}

// SellerStatsTTL is how long a process keeps a seller's counts: a new
// review or sale shows other viewers after it.
const SellerStatsTTL = time.Minute

// SellerStatsCacheSize is how many sellers' counts a process keeps at most.
const SellerStatsCacheSize = 10_000

// sellerStats is the part of a SellerSummary that is costly to read.
type sellerStats struct {
	Rating        trustsvc.Rating
	Sold          int
	PhoneVerified bool
	ReplyTime     chatdomain.ReplyTime
	External      *chototsvc.ReputationView
}

func (s *Screen) sellerStats(ctx context.Context, id uuid.UUID) (sellerStats, error) {
	rating, err := s.d.Trust.Rating(ctx, id, trustdomain.RoleSeller)
	if err != nil {
		return sellerStats{}, fmt.Errorf("read the rating: %w", err)
	}
	counts, err := s.d.Catalog.SellerCounts(ctx, id)
	if err != nil {
		return sellerStats{}, fmt.Errorf("count the listings: %w", err)
	}
	replyTime, err := s.d.Chats.ReplyTime(ctx, id)
	if err != nil {
		return sellerStats{}, fmt.Errorf("read the reply time: %w", err)
	}
	phoneVerified, err := s.d.Accounts.HasPhone(ctx, id)
	if err != nil {
		return sellerStats{}, fmt.Errorf("read the phone identity: %w", err)
	}
	external, _, err := s.d.Chotot.Reputation(ctx, id)
	if err != nil {
		return sellerStats{}, fmt.Errorf("read the Chợ Tốt rating: %w", err)
	}
	return sellerStats{Rating: rating, Sold: counts.Sold, PhoneVerified: phoneVerified, ReplyTime: replyTime, External: external}, nil
}

// SellerSummary is the SellerSummary schema in api/schemas/screen_listing.yaml.
type SellerSummary struct {
	ID          uuid.UUID       `json:"id"`
	DisplayName string          `json:"display_name"`
	AvatarURL   string          `json:"avatar_url,omitempty"`
	JoinedAt    time.Time       `json:"joined_at"`
	Rating      trustsvc.Rating `json:"rating"`
	Sold        int             `json:"sold"`
	// PhoneVerified is whether the seller has a phone identity; the number
	// stays out of the view.
	PhoneVerified bool `json:"phone_verified"`
	// ReplyTime is "" when the seller has too few answers to tell.
	ReplyTime chatdomain.ReplyTime `json:"reply_time,omitempty"`
	// AwayUntil is set only while the seller is in away mode.
	AwayUntil *time.Time `json:"away_until,omitempty"`
	// ExternalReputation is the seller's rating elsewhere, named as theirs.
	ExternalReputation *chototsvc.ReputationView `json:"external_reputation,omitempty"`
}

// ListingViewer is the ListingViewer schema in
// api/schemas/screen_listing.yaml. ConversationID is zero when there is
// none.
type ListingViewer struct {
	Saved          bool                 `json:"saved"`
	Deal           *dealsvc.DealSummary `json:"deal,omitempty"`
	ConversationID uuid.UUID            `json:"conversation_id,omitzero"`
}

// ListingRead is what a read of the listing view asks for.
type ListingRead struct {
	// Ref is the listing's ID or the slug of its web address.
	Ref  string
	Near catalogdomain.Near
	// Prefetch marks a browser's speculative read, which counts no view:
	// the person may never open the page.
	Prefetch bool
	// Locale names the listing's specs.
	Locale locale.Tag
}

// Listing reads the listing signed out, so its seller too gets
// catalogdomain.ErrNotFound unless it is active or reserved, then its
// distance from in.Near. A viewer who is not the seller also gets their
// save, deal and conversation with the seller, the seller the listing's
// boost standing; a viewer who is not the seller counts a view of the
// listing unless the read is a prefetch. The count is best effort: a failed
// count is logged, and the view answers all the same.
func (s *Screen) Listing(ctx context.Context, viewer *uuid.UUID, in ListingRead) (ListingScreen, error) {
	id, err := s.listingID(ctx, in.Ref)
	if err != nil {
		return ListingScreen{}, err
	}
	l, distance, err := s.d.Catalog.GetNear(ctx, nil, id, in.Near, in.Locale)
	if err != nil {
		return ListingScreen{}, fmt.Errorf("read the listing: %w", err)
	}
	// The account is read fresh, so away mode and profile changes show at
	// once; the counts are kept, and the seller reads theirs fresh.
	seller, err := s.d.Accounts.Get(ctx, l.SellerID)
	if err != nil {
		return ListingScreen{}, fmt.Errorf("read the seller: %w", err)
	}
	stats, kept := s.sellers.Get(l.SellerID.String())
	if !kept || (viewer != nil && *viewer == l.SellerID) {
		if stats, err = s.sellerStats(ctx, l.SellerID); err != nil {
			return ListingScreen{}, err
		}
		s.sellers.Put(l.SellerID.String(), stats)
	}
	summary := SellerSummary{
		ID: l.SellerID, DisplayName: seller.DisplayName, AvatarURL: seller.AvatarURL, JoinedAt: seller.CreatedAt,
		Rating: stats.Rating, Sold: stats.Sold, PhoneVerified: stats.PhoneVerified, ReplyTime: stats.ReplyTime,
		AwayUntil: seller.AwayUntil, ExternalReputation: stats.External,
	}
	out := ListingScreen{Listing: l, DistanceKm: distance, Seller: summary}
	if viewer != nil && *viewer == l.SellerID {
		standing, boostErr := s.d.Boosts.Standings(ctx, l.SellerID, map[uuid.UUID]catalogdomain.Status{id: l.Status})
		if boostErr != nil {
			return ListingScreen{}, fmt.Errorf("read the boost: %w", boostErr)
		}
		sd := standing[id]
		out.Boost, out.Boostable = sd.Boost, &sd.Boostable
	}
	if viewer == nil || *viewer == l.SellerID {
		return out, nil
	}
	saved, err := s.d.Discovery.IsSaved(ctx, *viewer, id)
	if err != nil {
		return ListingScreen{}, fmt.Errorf("read the save: %w", err)
	}
	deal, hasDeal, err := s.d.Deals.BuyerSummary(ctx, *viewer, id)
	if err != nil {
		return ListingScreen{}, fmt.Errorf("read the deal: %w", err)
	}
	conversation, err := s.d.Chats.ConversationWith(ctx, *viewer, l.SellerID)
	if err != nil {
		return ListingScreen{}, fmt.Errorf("read the conversation: %w", err)
	}
	out.Viewer = &ListingViewer{Saved: saved, ConversationID: conversation}
	if hasDeal {
		out.Viewer.Deal = &deal
	}
	if in.Prefetch {
		return out, nil
	}
	if err = s.d.Discovery.Viewed(ctx, *viewer, id); err != nil {
		s.d.Log.WarnContext(ctx, "a listing view went uncounted", "listing", id, "err", err)
	}
	return out, nil
}

// SoldListingScreen is the SoldListingScreen schema in
// api/schemas/screen_listing.yaml.
type SoldListingScreen struct {
	Listing SoldListing `json:"listing"`
}

// SoldListing is the SoldListing schema in api/schemas/screen_listing.yaml.
type SoldListing struct {
	ID           uuid.UUID               `json:"id"`
	Slug         string                  `json:"slug"`
	Title        string                  `json:"title"`
	Price        int64                   `json:"price"`
	CategoryCode string                  `json:"category_code"`
	Condition    catalogdomain.Condition `json:"condition"`
	Location     catalogsvc.Location     `json:"location"`
	Photos       []catalogsvc.PhotoView  `json:"photos"`
	SoldAt       time.Time               `json:"sold_at"`
}

// SoldListing reads what anyone still sees of a sold listing. A listing in
// another status, or one whose seller deleted their account, is
// catalogdomain.ErrNotFound: erasure keeps a sold listing for the buyer's
// order, not for the public.
func (s *Screen) SoldListing(ctx context.Context, ref string) (SoldListingScreen, error) {
	id, err := s.listingID(ctx, ref)
	if err != nil {
		return SoldListingScreen{}, err
	}
	l, err := s.d.Catalog.GetSold(ctx, id, locale.Vietnamese) // the sold view shows no specs
	if err != nil {
		return SoldListingScreen{}, fmt.Errorf("read the listing: %w", err)
	}
	seller, err := s.d.Accounts.Get(ctx, l.SellerID)
	if err != nil {
		return SoldListingScreen{}, fmt.Errorf("read the seller: %w", err)
	}
	if seller.Status == accountdomain.StatusDeleted {
		return SoldListingScreen{}, catalogdomain.ErrNotFound
	}
	return SoldListingScreen{Listing: SoldListing{
		ID: l.ID, Slug: l.Slug, Title: l.Title, Price: l.Price, CategoryCode: l.CategoryCode, Condition: l.Condition,
		Location: l.Location, Photos: l.Photos, SoldAt: *l.SoldAt,
	}}, nil
}

// listingID is the listing ref names: an ID, or the slug of its web
// address, found by the code that ends it.
func (s *Screen) listingID(ctx context.Context, ref string) (uuid.UUID, error) {
	if id, err := uuid.Parse(ref); err == nil {
		return id, nil
	}
	ids, err := s.d.Catalog.IDsBySlug(ctx, []string{ref})
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("find the listing: %w", err)
	}
	id, ok := ids[ref]
	if !ok {
		return uuid.UUID{}, catalogdomain.ErrNotFound
	}
	return id, nil
}
