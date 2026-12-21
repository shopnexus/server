package service

import (
	"context"
	"fmt"
	"time"
	"uuid"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	"github.com/shopnexus/server/internal/deal/domain"
)

// DealView is the Deal schema in api/schemas/deal.yaml.
type DealView struct {
	ID             uuid.UUID      `json:"id"`
	ConversationID uuid.UUID      `json:"conversation_id"`
	BuyerID        uuid.UUID      `json:"buyer_id"`
	SellerID       uuid.UUID      `json:"seller_id"`
	Listing        ListingRef     `json:"listing"`
	Role           domain.Party   `json:"role"`
	Status         domain.Status  `json:"status"`
	OpenPrice      *OpenPriceView `json:"open_price,omitempty"`
	AgreedPrice    *int64         `json:"agreed_price,omitempty"`
	AgreedAt       *time.Time     `json:"agreed_at,omitempty"`
	OfferRange     *domain.Range  `json:"offer_range,omitempty"`
	Order          *OrderView     `json:"order,omitempty"`
	Moves          []MoveView     `json:"moves"`
}

// OpenPriceView is the OpenPrice schema in api/schemas/deal.yaml.
type OpenPriceView struct {
	By        domain.Party `json:"by"`
	Amount    int64        `json:"amount"`
	At        time.Time    `json:"at"`
	ExpiresAt time.Time    `json:"expires_at"`
	ShipTo    *ShipTo      `json:"ship_to,omitempty"`
}

// ShipTo is the ShipTo schema: the commune a buyer's offer ships to, and
// no more of the address it copied.
type ShipTo struct {
	CommuneCode string `json:"commune_code"`
	Commune     string `json:"commune"`
	Province    string `json:"province"`
}

// OrderView is the Order schema in api/schemas/deal.yaml.
type OrderView struct {
	ID           uuid.UUID           `json:"id"`
	Code         string              `json:"code"`
	Status       domain.OrderStatus  `json:"status"`
	Price        int64               `json:"price"`
	Recipient    RecipientView       `json:"recipient"`
	Shipment     *domain.Shipment    `json:"shipment,omitempty"`
	CompletedBy  domain.Party        `json:"completed_by,omitempty"`
	CancelledBy  domain.Party        `json:"cancelled_by,omitempty"`
	CancelReason domain.CancelReason `json:"cancel_reason,omitempty"`
	RequestedAt  time.Time           `json:"requested_at"`
	ShippedAt    *time.Time          `json:"shipped_at,omitempty"`
	ClosedAt     *time.Time          `json:"closed_at,omitempty"`
	DueAt        *time.Time          `json:"due_at,omitempty"`
}

// RecipientView is where the parcel goes, with the commune's and the
// province's names. Phone and Street are absent where the viewer may not
// read them.
type RecipientView struct {
	Name        string             `json:"name"`
	Phone       string             `json:"phone,omitempty"`
	Street      string             `json:"street,omitempty"`
	CommuneCode string             `json:"commune_code"`
	Commune     string             `json:"commune"`
	Province    string             `json:"province"`
	Kind        domain.AddressKind `json:"kind"`
}

// OrderItem is an order in a list, with its deal and listing.
type OrderItem struct {
	OrderView

	DealID  uuid.UUID  `json:"deal_id"`
	Listing ListingRef `json:"listing"`
	// CounterpartID is the other party. It is not in the OrderItem schema;
	// the orders view reads the person from it.
	CounterpartID uuid.UUID `json:"-"`
}

// ListingRef is the deal's listing as it is now.
type ListingRef struct {
	ID            uuid.UUID            `json:"id"`
	Slug          string               `json:"slug"`
	Title         string               `json:"title"`
	Price         int64                `json:"price"`
	CoverThumbURL string               `json:"cover_thumb_url,omitempty"`
	Status        catalogdomain.Status `json:"status"`
}

// MoveView is one move of the thread; Amount is absent on a move without
// one.
type MoveView struct {
	Kind   domain.MoveKind `json:"kind"`
	By     domain.Party    `json:"by"`
	Amount *int64          `json:"amount,omitempty"`
	At     time.Time       `json:"at"`
}

// statusOf is how the deal's rules see each listing status.
var statusOf = map[catalogdomain.Status]domain.ListingStatus{
	catalogdomain.StatusActive:     domain.ListingActive,
	catalogdomain.StatusProcessing: domain.ListingPaused,
	catalogdomain.StatusRejected:   domain.ListingPaused,
	catalogdomain.StatusHidden:     domain.ListingHidden,
	catalogdomain.StatusReserved:   domain.ListingReserved,
	catalogdomain.StatusSold:       domain.ListingGone,
	catalogdomain.StatusDeleted:    domain.ListingGone,
}

// facts is what the deal's rules read of its listing.
func facts(l catalogsvc.Summary) domain.Listing {
	return domain.Listing{Price: l.Price, AllowOffers: l.AllowOffers, Status: statusOf[l.Status], ReservedFor: l.ReservedFor}
}

// listingRef is the deal's listing as a view shows it.
func listingRef(l catalogsvc.Summary) ListingRef {
	return ListingRef{ID: l.ID, Slug: l.Slug, Title: l.Title, Price: l.Price, CoverThumbURL: l.CoverThumbURL, Status: l.Status}
}

// orderView shows o to viewer, with the recipient's commune at place and
// the time its timer under w fires.
func orderView(o domain.Order, viewer domain.Party, place catalogsvc.Location, w domain.Waits) OrderView {
	r := o.RecipientFor(viewer)
	// Where the parcel is picked up is the seller's; the buyer reads the
	// shipment without it.
	// The step's time and the shop are the server's own.
	sh := o.Shipment
	if sh != nil {
		copied := *sh
		copied.StatusAt, copied.ShopCode = nil, ""
		if viewer != domain.Seller {
			copied.Pickup = nil
		}
		sh = &copied
	}
	return OrderView{
		ID: o.ID, Code: o.Code, Status: o.Status, Price: o.Price,
		Recipient: RecipientView{
			Name: r.Name, Phone: r.Phone, Street: r.Street, CommuneCode: r.CommuneCode,
			Commune: place.Commune.DisplayName, Province: place.Province.DisplayName, Kind: r.Kind,
		},
		Shipment: sh, CompletedBy: o.CompletedBy, CancelledBy: o.CancelledBy, CancelReason: o.CancelReason,
		RequestedAt: o.RequestedAt, ShippedAt: o.ShippedAt, ClosedAt: o.ClosedAt, DueAt: o.DueAt(w),
	}
}

// openPriceView shows the open price o, when one stands, with the commune
// of a buyer's offer at places; nil places leave it out.
func openPriceView(o *domain.OpenPrice, places map[string]catalogsvc.Location, w domain.Waits) *OpenPriceView {
	if o == nil {
		return nil
	}
	v := &OpenPriceView{By: o.By, Amount: o.Amount, At: o.At, ExpiresAt: o.ExpiresAt(w)}
	if o.To != nil && places != nil {
		p := places[o.To.CommuneCode]
		v.ShipTo = &ShipTo{CommuneCode: o.To.CommuneCode, Commune: p.Commune.DisplayName, Province: p.Province.DisplayName}
	}
	return v
}

// placeCodes are the communes d's views show: its order's recipient's and
// its open offer's.
func placeCodes(d *domain.Deal) []string {
	var codes []string
	if o := d.Order(); o != nil {
		codes = append(codes, o.Recipient.CommuneCode)
	}
	if o := d.OpenPrice(); o != nil && o.To != nil {
		codes = append(codes, o.To.CommuneCode)
	}
	return codes
}

// view builds the DealView of d for viewer, one of its sides, from its
// listing, its moves, the places of its communes and the waits.
func view(viewer uuid.UUID, d domain.Deal, l catalogsvc.Summary, moves []domain.Move, places map[string]catalogsvc.Location,
	w domain.Waits,
) DealView {
	by, _ := d.PartyOf(viewer)
	v := DealView{
		ID: d.ID(), ConversationID: d.ConversationID(), BuyerID: d.BuyerID(), SellerID: d.SellerID(),
		Listing: listingRef(l),
		Role:    by, Status: d.Status(), OpenPrice: openPriceView(d.OpenFor(facts(l)), places, w), AgreedAt: d.AgreedAt(),
		Moves: make([]MoveView, 0, len(moves)),
	}
	if d.Status() == domain.StatusAgreed || d.Status() == domain.StatusSold {
		v.AgreedPrice = new(d.AgreedPrice())
	}
	if o := d.Order(); o != nil {
		v.Order = new(orderView(*o, by, places[o.Recipient.CommuneCode], w))
	}
	if r, ok := d.OfferRange(by, facts(l)); ok {
		v.OfferRange = &r
	}
	for _, m := range moves {
		mv := MoveView{Kind: m.Kind, By: m.By, At: m.At}
		if m.Amount != 0 {
			mv.Amount = new(m.Amount)
		}
		v.Moves = append(v.Moves, mv)
	}
	return v
}

// read builds d's view for viewer, reading its moves and its places.
func (s *Deals) read(ctx context.Context, viewer uuid.UUID, d domain.Deal, l catalogsvc.Summary) (DealView, error) {
	moves, err := s.d.Deals.Moves(ctx, []uuid.UUID{d.ID()})
	if err != nil {
		return DealView{}, fmt.Errorf("read moves: %w", err)
	}
	places := map[string]catalogsvc.Location{}
	if codes := placeCodes(&d); len(codes) > 0 {
		if places, err = s.d.Catalog.Places(ctx, codes); err != nil {
			return DealView{}, fmt.Errorf("read the communes: %w", err)
		}
	}
	return view(viewer, d, l, moves[d.ID()], places, s.d.Waits), nil
}

// OrderFacts is what another module reads of an order: module support
// checks a report of a parcel that did not arrive against it.
type OrderFacts struct {
	BuyerID      uuid.UUID
	SellerID     uuid.UUID
	ListingID    uuid.UUID
	Status       domain.OrderStatus
	Code         string
	Price        int64
	Shipment     *domain.Shipment
	CompletedBy  domain.Party
	CancelledBy  domain.Party
	CancelReason domain.CancelReason
	RequestedAt  time.Time
	ShippedAt    *time.Time
	ClosedAt     *time.Time
}

// DealSummary is the DealSummary schema in api/schemas/deal.yaml.
type DealSummary struct {
	ID             uuid.UUID          `json:"id"`
	ConversationID uuid.UUID          `json:"conversation_id"`
	Role           domain.Party       `json:"role"`
	Listing        ListingRef         `json:"listing"`
	Status         domain.Status      `json:"status"`
	OpenPrice      *OpenPriceView     `json:"open_price,omitempty"`
	AgreedPrice    *int64             `json:"agreed_price,omitempty"`
	OrderStatus    domain.OrderStatus `json:"order_status,omitempty"`
	YourTurn       bool               `json:"your_turn"`
}

// summary is d at a glance for viewer, one of its sides, with its listing
// and the waits; its open price shows no commune.
func summary(viewer uuid.UUID, d *domain.Deal, l catalogsvc.Summary, w domain.Waits) DealSummary {
	by, _ := d.PartyOf(viewer)
	v := DealSummary{
		ID: d.ID(), ConversationID: d.ConversationID(), Role: by, Listing: listingRef(l), Status: d.Status(),
		OpenPrice: openPriceView(d.OpenFor(facts(l)), nil, w), YourTurn: d.TurnOf(by, facts(l)),
	}
	if d.Status() == domain.StatusAgreed || d.Status() == domain.StatusSold {
		v.AgreedPrice = new(d.AgreedPrice())
	}
	if o := d.Order(); o != nil {
		v.OrderStatus = o.Status
	}
	return v
}

// PairSummary is the deal an inbox row shows and how many other deals of
// the pair are active.
type PairSummary struct {
	Deal        DealSummary
	OtherActive int
}
