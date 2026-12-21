package service

import (
	"context"
	"fmt"
	"time"
	"uuid"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	"github.com/shopnexus/server/internal/chotot/domain"
)

// LinkView is the ChototLink schema in api/schemas/chotot.yaml.
type LinkView struct {
	domain.Settings

	OID        string     `json:"oid"`
	Name       string     `json:"name"`
	AvatarURL  *string    `json:"avatar_url"`
	ProfileURL string     `json:"profile_url"`
	LinkedAt   time.Time  `json:"linked_at"`
	CheckedAt  *time.Time `json:"checked_at"`
	Imported   int        `json:"imported"`
	Waiting    *int       `json:"waiting"`
	// Reputation is the profile's rating on Chợ Tốt, shown or not; nil
	// before one with a review was read.
	Reputation *ReputationView `json:"reputation"`
}

// ReputationSource names where an outside reputation comes from.
const ReputationSource = "chotot"

// ReputationView is the ExternalReputation schema in api/schemas/trust.yaml.
type ReputationView struct {
	Source      string     `json:"source"`
	ProfileURL  string     `json:"profile_url"`
	ProfileName string     `json:"profile_name"`
	Rating      float64    `json:"rating"`
	Reviews     int        `json:"reviews"`
	Sold        *int       `json:"sold,omitempty"`
	JoinedAt    *time.Time `json:"joined_at,omitempty"`
	CheckedAt   time.Time  `json:"checked_at"`
}

// reputationView is r as l's profile's.
func reputationView(l domain.Link, r domain.Reputation) *ReputationView {
	return &ReputationView{
		Source: ReputationSource, ProfileURL: domain.ProfileURL(l.OID), ProfileName: l.Name, Rating: r.Rating, Reviews: r.Reviews,
		Sold: r.Sold, JoinedAt: r.JoinedAt, CheckedAt: r.CheckedAt,
	}
}

// StateView is the ChototState schema.
type StateView struct {
	Link *LinkView `json:"link"`
}

// DraftView is the ChototDraft schema.
type DraftView struct {
	Title        string                      `json:"title"`
	Price        *int64                      `json:"price"`
	Description  string                      `json:"description"`
	CategoryCode *string                     `json:"category_code"`
	Condition    catalogdomain.Condition     `json:"condition"`
	Specs        []catalogdomain.Spec        `json:"specs"`
	Photos       []catalogsvc.DraftPhotoView `json:"photos"`
	ExpiresAt    time.Time                   `json:"expires_at"`
}

// ImportView is the ChototImport schema.
type ImportView struct {
	ListID    int64              `json:"list_id"`
	State     domain.ImportState `json:"state"`
	ListingID *uuid.UUID         `json:"listing_id"`
	Review    []string           `json:"review"`
	Reason    *string            `json:"reason"`
	Draft     *DraftView         `json:"draft"`
	UpdatedAt time.Time          `json:"updated_at"`
}

// ImportListView is the ChototImportList schema.
type ImportListView struct {
	Items []ImportView `json:"items"`
}

// AdView is the ChototAd schema.
type AdView struct {
	ListID    int64          `json:"list_id"`
	Title     string         `json:"title"`
	Price     *int64         `json:"price"`
	ThumbURL  *string        `json:"thumb_url"`
	URL       string         `json:"url"`
	State     domain.AdState `json:"state"`
	Reason    *string        `json:"reason"`
	ListingID *uuid.UUID     `json:"listing_id"`
	Import    *ImportView    `json:"import"`
}

// AdListView is the ChototAdList schema.
type AdListView struct {
	Items []AdView `json:"items"`
	Room  int      `json:"room"`
}

// LinkFacts is a link as notification reads it.
type LinkFacts struct {
	ID      uuid.UUID `json:"id"`
	Account uuid.UUID `json:"account"`
}

// SaleFacts is a sold copy as notification reads it: its import, its
// seller, the copy and its title, and the listing on Chợ Tốt.
type SaleFacts struct {
	ID        uuid.UUID `json:"id"`
	Account   uuid.UUID `json:"account"`
	ListingID uuid.UUID `json:"listing_id"`
	Title     string    `json:"title"`
	ListID    int64     `json:"list_id"`
}

// nonEmpty is s, nil when empty.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// linkView is l with the account's count of imports.
func linkView(l domain.Link, imported int) LinkView {
	v := LinkView{
		OID: l.OID, Name: l.Name, AvatarURL: nonEmpty(l.AvatarURL), ProfileURL: domain.ProfileURL(l.OID),
		LinkedAt: l.LinkedAt, CheckedAt: l.CheckedAt, Imported: imported, Waiting: l.Waiting, Settings: l.Settings,
	}
	if r := l.Reputation; r != nil && r.Reviews > 0 {
		v.Reputation = reputationView(l, *r)
	}
	return v
}

// imported counts the account's imports of profile oid that are a listing
// here; drafts wait in Nháp instead.
func imported(imps []domain.Import, oid string) int {
	n := 0
	for k := range imps {
		if i := &imps[k]; i.OID == oid && i.State == domain.Listed {
			n++
		}
	}
	return n
}

// importViews are imps, all of account's, each with its draft's photos that
// are still waiting and a presigned URL for each. It asks media once.
func (d Deps) importViews(ctx context.Context, account uuid.UUID, imps []domain.Import, now time.Time) ([]ImportView, error) {
	var photos []uuid.UUID
	for k := range imps {
		if i := &imps[k]; i.WaitsAsDraft(now) {
			photos = append(photos, i.Draft.Photos...)
		}
	}
	var gone []uuid.UUID
	if len(photos) > 0 {
		var err error
		if gone, err = d.Media.Gone(ctx, account, photos); err != nil {
			return nil, fmt.Errorf("check the drafts' photos: %w", err)
		}
	}
	out := make([]ImportView, len(imps))
	for k := range imps {
		i := &imps[k]
		out[k] = ImportView{
			ListID: i.ListID, State: i.State, ListingID: i.ListingID, Review: i.Review,
			Reason: nonEmpty(i.Reason), UpdatedAt: i.UpdatedAt,
		}
		if !i.WaitsAsDraft(now) {
			continue
		}
		dv, err := d.draftView(ctx, i, gone)
		if err != nil {
			return nil, err
		}
		out[k].Draft = &dv
	}
	return out, nil
}

// draftView is i's draft without the photos in gone.
func (d Deps) draftView(ctx context.Context, i *domain.Import, gone []uuid.UUID) (DraftView, error) {
	dr := i.Draft
	photos := catalogdomain.KeepPhotos(dr.Photos, gone)
	v := DraftView{
		Title: dr.Title, Price: dr.Price, Description: dr.Description, CategoryCode: nonEmpty(dr.CategoryCode),
		Condition: dr.Condition, Specs: dr.Specs, Photos: make([]catalogsvc.DraftPhotoView, 0, len(photos)), ExpiresAt: i.DraftEnds(),
	}
	if v.Specs == nil {
		v.Specs = []catalogdomain.Spec{}
	}
	for _, id := range photos {
		url, err := d.Media.PresignPhoto(ctx, id)
		if err != nil {
			return DraftView{}, fmt.Errorf("presign a photo: %w", err)
		}
		v.Photos = append(v.Photos, catalogsvc.DraftPhotoView{UploadID: id, URL: url})
	}
	return v, nil
}
