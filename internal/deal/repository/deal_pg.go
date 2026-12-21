package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/deal/domain"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/platform/stream"
)

type pgDeals struct{ db *pgxpool.Pool }

func NewDeals(db *pgxpool.Pool) Deals { return pgDeals{db} }

const dealColumns = `id, conversation_id, listing_id, buyer_id, seller_id, status, open_by, open_amount, open_at,
       open_recipient_name, open_recipient_phone, open_recipient_street, open_recipient_commune, open_recipient_kind,
       listed_price, agreed_price, agreed_at, write_id, created_at, updated_at`

const orderColumns = `o.id, o.code, o.status, o.price, o.recipient_name, o.recipient_phone, o.recipient_street,
       o.recipient_commune, o.recipient_kind, o.shipment_mode, o.carrier, o.tracking_code, o.fee, o.shipment_status,
       o.picked_up_at, o.delivered_at, o.shipment_status_at, o.shop_code, o.pickup_point_id, o.pickup_name, o.pickup_phone,
       o.pickup_street, o.pickup_commune, o.cancelled_by, o.cancel_reason, o.completed_by, o.requested_at, o.shipped_at, o.closed_at`

// selectDeal reads deals as d with each one's latest order.
const selectDeal = `SELECT d.id, d.conversation_id, d.listing_id, d.buyer_id, d.seller_id, d.status, d.open_by, d.open_amount, d.open_at,
       d.open_recipient_name, d.open_recipient_phone, d.open_recipient_street, d.open_recipient_commune, d.open_recipient_kind,
       d.listed_price, d.agreed_price, d.agreed_at, d.write_id, d.created_at, d.updated_at, ` + orderColumns + `
FROM deal.deals d
LEFT JOIN LATERAL (SELECT id FROM deal.orders WHERE orders.deal_id = d.id ORDER BY orders.id DESC LIMIT 1) latest ON true
LEFT JOIN deal.orders o ON o.id = latest.id
`

// orderScan holds an order's nullable columns while a row is scanned.
type orderScan struct {
	id                             *uuid.UUID
	code, status                   *string
	price                          *int64
	name, phone, street, commune   *string
	kind                           *string
	mode, carrier, tracking, state *string
	fee                            *int64
	pickedUpAt, deliveredAt        *time.Time
	statusAt                       *time.Time
	shopCode                       *string
	pickupPoint, pickupName        *string
	pickupPhone, pickupStreet      *string
	pickupCommune                  *string
	cancelledBy, cancelReason      *string
	completedBy                    *string
	requestedAt                    *time.Time
	shippedAt, closedAt            *time.Time
}

func (o *orderScan) dest() []any {
	return []any{
		&o.id, &o.code, &o.status, &o.price, &o.name, &o.phone, &o.street, &o.commune, &o.kind, &o.mode, &o.carrier, &o.tracking,
		&o.fee, &o.state, &o.pickedUpAt, &o.deliveredAt, &o.statusAt, &o.shopCode, &o.pickupPoint, &o.pickupName, &o.pickupPhone, &o.pickupStreet, &o.pickupCommune,
		&o.cancelledBy, &o.cancelReason, &o.completedBy, &o.requestedAt, &o.shippedAt, &o.closedAt,
	}
}

// order is the scanned order, nil when the row had none.
func (o *orderScan) order() *domain.Order {
	if o.id == nil {
		return nil
	}
	out := &domain.Order{
		ID: *o.id, Code: *o.code, Status: domain.OrderStatus(*o.status), Price: *o.price,
		Recipient: domain.Recipient{
			Name: *o.name, Phone: *o.phone, Street: *o.street, CommuneCode: *o.commune, Kind: domain.AddressKind(*o.kind),
		},
		RequestedAt: *o.requestedAt, ShippedAt: o.shippedAt, ClosedAt: o.closedAt,
	}
	if o.mode != nil {
		out.Shipment = &domain.Shipment{
			Mode: domain.ShipmentMode(*o.mode), Carrier: domain.Carrier(*o.carrier), TrackingCode: *o.tracking,
			Fee: o.fee, Status: domain.ShipmentStatus(*o.state), PickedUpAt: o.pickedUpAt, DeliveredAt: o.deliveredAt,
			StatusAt: o.statusAt, ShopCode: deref(o.shopCode),
		}
		if o.pickupPoint != nil || o.pickupName != nil || o.pickupCommune != nil {
			out.Shipment.Pickup = &domain.ShipmentPickup{
				PointID: deref(o.pickupPoint), Name: deref(o.pickupName), Phone: deref(o.pickupPhone),
				Street: deref(o.pickupStreet), CommuneCode: deref(o.pickupCommune),
			}
		}
	}
	if o.completedBy != nil {
		out.CompletedBy = domain.Party(*o.completedBy)
	}
	if o.cancelledBy != nil {
		out.CancelledBy, out.CancelReason = domain.Party(*o.cancelledBy), domain.CancelReason(*o.cancelReason)
	}
	return out
}

// deref is *p, or "" for nil.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// orNullID is id, or NULL for [uuid.Nil].
func orNullID(id uuid.UUID) any {
	if id == uuid.Nil() {
		return nil
	}
	return id
}

// orNull is s, or NULL for "".
func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func scanDeal(row pgx.CollectableRow) (domain.Deal, error) {
	var (
		st         domain.DealState
		openBy     *domain.Party
		openAmount *int64
		openAt     *time.Time
		to         struct{ name, phone, street, commune, kind *string }
		agreed     *int64
	)
	var o orderScan
	dest := append([]any{
		&st.ID, &st.ConversationID, &st.ListingID, &st.BuyerID, &st.SellerID, &st.Status, &openBy, &openAmount, &openAt,
		&to.name, &to.phone, &to.street, &to.commune, &to.kind,
		&st.ListedPrice, &agreed, &st.AgreedAt, &st.WriteID, &st.CreatedAt, &st.UpdatedAt,
	}, o.dest()...)
	if err := row.Scan(dest...); err != nil {
		return domain.Deal{}, fmt.Errorf("scan deal: %w", err)
	}
	st.Order = o.order()
	if openBy != nil {
		st.Open = &domain.OpenPrice{By: *openBy, Amount: *openAmount, At: *openAt}
		// The release before may leave a copy beside a seller's price.
		if to.commune != nil && *openBy == domain.Buyer {
			st.Open.To = &domain.Recipient{
				Name: *to.name, Phone: *to.phone, Street: *to.street, CommuneCode: *to.commune, Kind: domain.AddressKind(*to.kind),
			}
		}
	}
	if agreed != nil {
		st.AgreedPrice = *agreed
	}
	return domain.RestoreDeal(st), nil
}

// dealArgs are a deal's columns as named arguments, NULL where the state
// has nothing.
func dealArgs(st domain.DealState) pgx.StrictNamedArgs {
	a := pgx.StrictNamedArgs{
		"id": st.ID, "conversation_id": st.ConversationID, "listing_id": st.ListingID, "buyer_id": st.BuyerID, "seller_id": st.SellerID,
		"status": st.Status, "open_by": nil, "open_amount": nil, "open_at": nil, "open_recipient_name": nil,
		"open_recipient_phone": nil, "open_recipient_street": nil, "open_recipient_commune": nil, "open_recipient_kind": nil,
		"listed_price": st.ListedPrice, "agreed_price": nil, "agreed_at": st.AgreedAt, "write_id": st.WriteID,
		"created_at": st.CreatedAt, "updated_at": st.UpdatedAt,
	}
	if o := st.Open; o != nil {
		a["open_by"], a["open_amount"], a["open_at"] = o.By, o.Amount, o.At
		if r := o.To; r != nil {
			a["open_recipient_name"], a["open_recipient_phone"], a["open_recipient_street"] = r.Name, r.Phone, r.Street
			a["open_recipient_commune"], a["open_recipient_kind"] = r.CommuneCode, r.Kind
		}
	}
	if st.Status == domain.StatusAgreed || st.Status == domain.StatusSold {
		a["agreed_price"] = st.AgreedPrice
	}
	return a
}

const insertDeal = `
INSERT INTO deal.deals (` + dealColumns + `)
VALUES (@id, @conversation_id, @listing_id, @buyer_id, @seller_id, @status, @open_by, @open_amount, @open_at,
        @open_recipient_name, @open_recipient_phone, @open_recipient_street, @open_recipient_commune, @open_recipient_kind,
        @listed_price, @agreed_price, @agreed_at, @write_id, @created_at, @updated_at)
ON CONFLICT (listing_id, buyer_id) DO NOTHING`

func (s pgDeals) Insert(ctx context.Context, d domain.Deal) (bool, error) {
	tag, err := s.db.Exec(ctx, insertDeal, dealArgs(d.State()))
	if err != nil {
		return false, fmt.Errorf("insert deal: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s pgDeals) Get(ctx context.Context, id uuid.UUID) (domain.Deal, error) {
	return s.one(ctx, selectDeal+`WHERE d.id = @id`, pgx.StrictNamedArgs{"id": id})
}

func (s pgDeals) Find(ctx context.Context, listingID, buyer uuid.UUID) (domain.Deal, error) {
	return s.one(ctx, selectDeal+`WHERE d.listing_id = @listing_id AND d.buyer_id = @buyer_id`,
		pgx.StrictNamedArgs{"listing_id": listingID, "buyer_id": buyer})
}

// one reads the deal query q finds, or ErrNotFound.
func (s pgDeals) one(ctx context.Context, q string, a pgx.StrictNamedArgs) (domain.Deal, error) {
	rows, err := s.db.Query(ctx, q, a)
	if err != nil {
		return domain.Deal{}, fmt.Errorf("select deal: %w", err)
	}
	d, err := pgx.CollectOneRow(rows, scanDeal)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Deal{}, ErrNotFound
	}
	if err != nil {
		return domain.Deal{}, fmt.Errorf("select deal: %w", err)
	}
	return d, nil
}

const saveDeal = `
UPDATE deal.deals
SET status = @status, open_by = @open_by, open_amount = @open_amount, open_at = @open_at,
    open_recipient_name = @open_recipient_name, open_recipient_phone = @open_recipient_phone,
    open_recipient_street = @open_recipient_street, open_recipient_commune = @open_recipient_commune,
    open_recipient_kind = @open_recipient_kind, listed_price = @listed_price, agreed_price = @agreed_price, agreed_at = @agreed_at,
    updated_at = @updated_at, write_id = @write_id
WHERE id = @id AND (write_id = @read_write_id OR write_id = @write_id)
RETURNING old.write_id = @write_id`

// insertMoves writes a save's moves in one statement.
const insertMoves = `
INSERT INTO deal.moves (id, deal_id, kind, by_party, amount, moved_at, order_id, request_key)
SELECT id, @deal_id, kind, by_party, amount, moved_at, order_id, @request_key
FROM unnest(@ids::uuid[], @kinds::text[], @by_parties::text[], @amounts::bigint[], @moved_at::timestamptz[], @order_ids::uuid[])
    AS m(id, kind, by_party, amount, moved_at, order_id)
ON CONFLICT (id) DO NOTHING`

// countSlots counts what the buyer holds against domain.MaxOpenOrders on
// deals other than @deal: open orders and open offers.
const countSlots = `
SELECT (SELECT count(*) FROM deal.orders WHERE buyer_id = @buyer AND status = ANY(@open) AND deal_id <> @deal)
     + (SELECT count(*) FROM deal.deals
        WHERE buyer_id = @buyer AND status = 'negotiating' AND open_by = 'buyer' AND id <> @deal)`

const upsertOrder = `
INSERT INTO deal.orders (id, deal_id, listing_id, buyer_id, seller_id, status, price, recipient_name, recipient_phone,
                    recipient_street, recipient_commune, recipient_kind, shipment_mode, carrier, tracking_code, fee, shipment_status,
                    picked_up_at, delivered_at, shipment_status_at, shop_code, pickup_point_id, pickup_name, pickup_phone,
                    pickup_street, pickup_commune, cancelled_by, cancel_reason, completed_by, requested_at, shipped_at, closed_at)
VALUES (@id, @deal_id, @listing_id, @buyer_id, @seller_id, @status, @price, @recipient_name, @recipient_phone,
        @recipient_street, @recipient_commune, @recipient_kind, @shipment_mode, @carrier, @tracking_code, @fee, @shipment_status,
        @picked_up_at, @delivered_at, @shipment_status_at, @shop_code, @pickup_point_id, @pickup_name, @pickup_phone,
        @pickup_street, @pickup_commune, @cancelled_by, @cancel_reason, @completed_by, @requested_at, @shipped_at, @closed_at)
ON CONFLICT (id) DO UPDATE
SET status = excluded.status, shipment_mode = excluded.shipment_mode, carrier = excluded.carrier,
    tracking_code = excluded.tracking_code, fee = excluded.fee, shipment_status = excluded.shipment_status,
    picked_up_at = excluded.picked_up_at, delivered_at = excluded.delivered_at,
    shipment_status_at = excluded.shipment_status_at, shop_code = excluded.shop_code, pickup_point_id = excluded.pickup_point_id,
    pickup_name = excluded.pickup_name, pickup_phone = excluded.pickup_phone, pickup_street = excluded.pickup_street,
    pickup_commune = excluded.pickup_commune,
    cancelled_by = excluded.cancelled_by, cancel_reason = excluded.cancel_reason, completed_by = excluded.completed_by,
    shipped_at = excluded.shipped_at, closed_at = excluded.closed_at`

// linkedShop finds the seller's carrier account at the shop a shipment was
// made at: module shipping's table, read so a shipment never outlives it.
const linkedShop = `
SELECT 1 FROM shipping.carrier_shops WHERE account_id = @seller AND carrier = @carrier AND shop_code = @shop`

// ships reports whether d's save ships its order with a linked shipment
// made at a known shop; one with no shop code predates 0093 or a test's
// stand-in for shipping.
func ships(d *domain.Deal) bool {
	o := d.Order()
	if o == nil || o.Status != domain.OrderShipped || o.Shipment == nil || o.Shipment.ShopCode == "" ||
		o.Shipment.Mode != domain.ModeLinked {
		return false
	}
	return slices.ContainsFunc(d.Pending(), func(m domain.Move) bool { return m.Kind == domain.MoveShipped })
}

// takesSlot reports whether d's save adds a slot of the buyer's against
// domain.MaxOpenOrders: a buyer's offer or a COD request. The seller's
// accept turns the offer's slot into the order's.
func takesSlot(d *domain.Deal) bool {
	return slices.ContainsFunc(d.Pending(), func(m domain.Move) bool {
		return m.Kind == domain.MoveOffer || m.Kind == domain.MoveCodRequested
	})
}

// errSaved ends a save whose row already has its write ID: an earlier try
// of the same save committed.
var errSaved = errors.New("deal: saved already")

// orderArgs are the order's columns as named arguments, NULL where it has
// nothing.
func orderArgs(st domain.DealState, o domain.Order) pgx.StrictNamedArgs {
	a := pgx.StrictNamedArgs{
		"id": o.ID, "deal_id": st.ID, "listing_id": st.ListingID, "buyer_id": st.BuyerID, "seller_id": st.SellerID,
		"status": o.Status, "price": o.Price, "recipient_name": o.Recipient.Name,
		"recipient_phone": o.Recipient.Phone, "recipient_street": o.Recipient.Street,
		"recipient_commune": o.Recipient.CommuneCode, "recipient_kind": o.Recipient.Kind, "shipment_mode": nil, "carrier": nil, "tracking_code": nil,
		"fee": nil, "shipment_status": nil, "picked_up_at": nil, "delivered_at": nil, "shipment_status_at": nil, "shop_code": nil, "pickup_point_id": nil, "pickup_name": nil,
		"pickup_phone": nil, "pickup_street": nil, "pickup_commune": nil, "cancelled_by": nil, "cancel_reason": nil,
		"completed_by": nil, "requested_at": o.RequestedAt, "shipped_at": o.ShippedAt, "closed_at": o.ClosedAt,
	}
	if s := o.Shipment; s != nil {
		a["shipment_mode"], a["carrier"], a["tracking_code"] = s.Mode, s.Carrier, s.TrackingCode
		a["fee"], a["shipment_status"], a["picked_up_at"], a["delivered_at"] = s.Fee, s.Status, s.PickedUpAt, s.DeliveredAt
		a["shipment_status_at"], a["shop_code"] = s.StatusAt, orNull(s.ShopCode)
		if p := s.Pickup; p != nil {
			a["pickup_point_id"], a["pickup_name"], a["pickup_phone"] = orNull(p.PointID), orNull(p.Name), orNull(p.Phone)
			a["pickup_street"], a["pickup_commune"] = orNull(p.Street), orNull(p.CommuneCode)
			if p.CommuneCode != "" {
				// A copied address may have the account's empty display name.
				a["pickup_name"] = p.Name
			}
		}
	}
	if o.CancelledBy != "" {
		a["cancelled_by"], a["cancel_reason"] = o.CancelledBy, o.CancelReason
	}
	if o.CompletedBy != "" {
		a["completed_by"] = o.CompletedBy
	}
	return a
}

// conflictConstraints are the unique constraints a racing save loses on.
var conflictConstraints = map[string]bool{
	"deal_moves_request_key": true, "orders_open_per_deal": true, "orders_shipped_per_listing": true,
}

func (s pgDeals) Save(ctx context.Context, d *domain.Deal, writeID, key uuid.UUID, evs ...events.Event) error {
	st := d.State()
	a := dealArgs(st)
	a["read_write_id"], a["write_id"] = st.WriteID, writeID
	for _, k := range []string{"conversation_id", "listing_id", "buyer_id", "seller_id", "created_at"} {
		delete(a, k)
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(saveDeal, a).QueryRow(func(row pgx.Row) error {
			var saved bool
			err := row.Scan(&saved)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrConflict
			}
			if err != nil {
				return fmt.Errorf("update deal: %w", err)
			}
			if saved {
				return errSaved
			}
			return nil
		})
		o := st.Order
		if takesSlot(d) {
			// The count decides whether the save may go on, so the batch
			// breaks here. A deal holds one slot at most, so its own is
			// left out.
			var n int
			postgres.QueueLock(b, "buyer_orders", st.BuyerID)
			b.Queue(countSlots, pgx.StrictNamedArgs{"buyer": st.BuyerID, "deal": st.ID, "open": domain.OpenStatuses}).
				QueryRow(func(row pgx.Row) error {
					if err := row.Scan(&n); err != nil {
						return fmt.Errorf("count the buyer's slots: %w", err)
					}
					return nil
				})
			if err := tx.SendBatch(ctx, b).Close(); err != nil {
				return err //nolint:wrapcheck // Each statement wraps its own error.
			}
			if n >= domain.MaxOpenOrders {
				return domain.ErrCodLimit
			}
			b = &pgx.Batch{}
		}
		if o != nil && ships(d) {
			// The seller's unlink or relink takes the same lock, so neither
			// lands between this check and the shipped order.
			sh := o.Shipment
			postgres.QueueLock(b, "carrier_account", st.SellerID, sh.Carrier)
			b.Queue(linkedShop, pgx.StrictNamedArgs{"seller": st.SellerID, "carrier": sh.Carrier, "shop": sh.ShopCode}).
				Fn = postgres.ExecAs("check the carrier account", ErrAccountChanged)
		}
		if o != nil {
			b.Queue(upsertOrder, orderArgs(st, *o)).Fn = postgres.ExecAs("write order", nil)
		}
		// A move's ID is the write ID with the move's place in the save as
		// its 12 random_a bits, so a retried save writes the same moves and
		// they still sort by time.
		moves := d.Pending()
		ids := make([]uuid.UUID, len(moves))
		for i := range moves {
			ids[i] = writeID
			ids[i][6], ids[i][7] = 0x70|byte(i>>8)&0x0f, byte(i)
		}
		if len(moves) > 0 {
			kinds := make([]string, len(moves))
			parties := make([]string, len(moves))
			amounts := make([]*int64, len(moves))
			at := make([]time.Time, len(moves))
			orders := make([]*uuid.UUID, len(moves))
			for i, m := range moves {
				kinds[i], parties[i], at[i], orders[i] = string(m.Kind), string(m.By), m.At, m.OrderID
				if m.Amount != 0 {
					amounts[i] = &m.Amount
				}
			}
			b.Queue(insertMoves, pgx.StrictNamedArgs{
				"deal_id": st.ID, "ids": ids, "kinds": kinds, "by_parties": parties, "amounts": amounts,
				"moved_at": at, "order_ids": orders, "request_key": orNullID(key),
			}).Fn = postgres.ExecAs("insert moves", nil)
		}
		// The moves' IDs ride on deal.moved, so a subscriber reads exactly
		// the moves of this save. The copy leaves the caller's events alone.
		out := slices.Clone(evs)
		for i := range out {
			if out[i].Kind == events.DealMoved {
				names := make([]string, len(ids))
				for j, id := range ids {
					names[j] = id.String()
				}
				out[i].Payload = map[string]any{"moves": names}
			}
		}
		if len(moves) == 0 {
			// A save without moves, such as a newer step of the same status,
			// tells no one.
			out = slices.DeleteFunc(out, func(e events.Event) bool { return e.Kind == events.DealMoved })
		}
		events.Queue(b, out...)
		stream.Queue(b, []uuid.UUID{st.BuyerID, st.SellerID}, stream.Hint{Kind: stream.KindDeal, DealID: &st.ID})
		return tx.SendBatch(ctx, b).Close()
	})
	// A lost race: the key on another move of the party's, a second open
	// order on the deal, or another shipped order on the listing.
	if e, ok := errors.AsType[*pgconn.PgError](err); ok && e.Code == "23505" && conflictConstraints[e.ConstraintName] {
		return ErrConflict
	}
	if err != nil && !errors.Is(err, errSaved) {
		return fmt.Errorf("save deal: %w", err)
	}
	d.Saved(writeID)
	return nil
}

func (s pgDeals) Between(ctx context.Context, a, b uuid.UUID) ([]domain.Deal, error) {
	return s.many(ctx, selectDeal+`WHERE (d.buyer_id = @a AND d.seller_id = @b) OR (d.buyer_id = @b AND d.seller_id = @a)
ORDER BY d.id DESC`, pgx.StrictNamedArgs{"a": a, "b": b})
}

// dealsOfPairs ranks each pair's deals by last move, a UUIDv7 as the deal
// ID is, and keeps the active ones and the newest.
const dealsOfPairs = selectDeal + `JOIN (
    SELECT id, status, last_move, row_number() OVER (PARTITION BY other ORDER BY last_move DESC) AS nth
    FROM (
        SELECT d.id, d.status, CASE WHEN d.buyer_id = @viewer THEN d.seller_id ELSE d.buyer_id END AS other,
               coalesce((SELECT m.id FROM deal.moves m WHERE m.deal_id = d.id ORDER BY m.id DESC LIMIT 1), d.id)
                   AS last_move
        FROM deal.deals d
        WHERE (d.buyer_id = @viewer AND d.seller_id = ANY(@others))
           OR (d.seller_id = @viewer AND d.buyer_id = ANY(@others))
    ) pair
) ranked ON ranked.id = d.id AND (ranked.status IN ('negotiating', 'agreed') OR ranked.nth = 1)
ORDER BY ranked.last_move DESC`

func (s pgDeals) OfPairs(ctx context.Context, viewer uuid.UUID, others []uuid.UUID) ([]domain.Deal, error) {
	return s.many(ctx, dealsOfPairs, pgx.StrictNamedArgs{"viewer": viewer, "others": others})
}

func (s pgDeals) OnListings(ctx context.Context, seller uuid.UUID, ids []uuid.UUID) ([]ListingDeal, error) {
	// orders_open_per_deal holds a deal to one open order; LIMIT 1 keeps
	// one row per deal whatever the index, picking as ListingActivity does.
	rows, err := s.db.Query(ctx, `SELECT d.id, d.listing_id, d.buyer_id, d.created_at, o.id, o.status, o.requested_at
FROM deal.deals d
LEFT JOIN LATERAL (
    SELECT o.id, o.status, o.requested_at FROM deal.orders o
    WHERE o.deal_id = d.id AND o.status = ANY(@open)
    ORDER BY o.status = @shipped DESC, o.requested_at, o.id
    LIMIT 1
) o ON true
WHERE d.seller_id = @seller AND d.listing_id = ANY(@ids) ORDER BY d.id`,
		pgx.StrictNamedArgs{"seller": seller, "ids": ids, "open": domain.OpenStatuses, "shipped": domain.OrderShipped})
	if err != nil {
		return nil, fmt.Errorf("select deals on listings: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ListingDeal, error) {
		var (
			d           ListingDeal
			orderID     *uuid.UUID
			status      *domain.OrderStatus
			requestedAt *time.Time
		)
		if scanErr := row.Scan(&d.DealID, &d.ListingID, &d.BuyerID, &d.OpenedAt, &orderID, &status, &requestedAt); scanErr != nil {
			return ListingDeal{}, fmt.Errorf("scan deal on listing: %w", scanErr)
		}
		if orderID != nil {
			d.OpenOrder = &ListingOrder{ID: *orderID, Status: *status, RequestedAt: *requestedAt}
		}
		return d, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read deals on listings: %w", err)
	}
	return out, nil
}

func (s pgDeals) OfListing(ctx context.Context, listingID uuid.UUID) ([]domain.Deal, error) {
	return s.many(ctx, selectDeal+`WHERE d.listing_id = @listing_id ORDER BY d.id`, pgx.StrictNamedArgs{"listing_id": listingID})
}

const (
	dealsOfBuyer  = selectDeal + `WHERE d.buyer_id = @account AND d.id < @before ORDER BY d.id DESC LIMIT @limit`
	dealsOfSeller = selectDeal + `WHERE d.seller_id = @account AND d.id < @before ORDER BY d.id DESC LIMIT @limit`
)

func (s pgDeals) ListByParty(ctx context.Context, account uuid.UUID, as domain.Party, p page.Request) ([]domain.Deal, error) {
	q := dealsOfBuyer
	if as == domain.Seller {
		q = dealsOfSeller
	}
	return s.many(ctx, q, pgx.StrictNamedArgs{"account": account, "before": p.Before(), "limit": p.Fetch()})
}

// openOffer is a deal negotiating with the buyer's price open, as the
// partial index deals_open_offers holds them.
const openOffer = `d.seller_id = @seller AND d.status = 'negotiating' AND d.open_by = 'buyer'`

// openOffers keys the page on the cursor deal's offer when it still is
// one; without it the page starts from the newest offer.
const openOffers = `WITH after AS (SELECT d.open_at, d.id FROM deal.deals d WHERE d.id = @cursor AND ` + openOffer + `)
` + selectDeal + `WHERE ` + openOffer + `
  AND (NOT EXISTS (SELECT 1 FROM after) OR (d.open_at, d.id) < (SELECT a.open_at, a.id FROM after a))
ORDER BY d.open_at DESC, d.id DESC LIMIT @limit`

func (s pgDeals) OpenOffers(ctx context.Context, seller uuid.UUID, p page.Request) ([]domain.Deal, error) {
	return s.many(ctx, openOffers, pgx.StrictNamedArgs{"seller": seller, "cursor": p.Before(), "limit": p.Fetch()})
}

func (s pgDeals) CountOpenOffers(ctx context.Context, seller uuid.UUID) (int, error) {
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM deal.deals d WHERE `+openOffer, pgx.StrictNamedArgs{"seller": seller}).Scan(&n); err != nil {
		return 0, fmt.Errorf("count open offers: %w", err)
	}
	return n, nil
}

// many reads every deal query q finds.
func (s pgDeals) many(ctx context.Context, q string, a pgx.StrictNamedArgs) ([]domain.Deal, error) {
	rows, err := s.db.Query(ctx, q, a)
	if err != nil {
		return nil, fmt.Errorf("select deals: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanDeal)
	if err != nil {
		return nil, fmt.Errorf("read deals: %w", err)
	}
	return out, nil
}

// dealMove is a move with its deal, as Moves scans it.
// moveColumns are the columns of domain.Move, in its order.
const moveColumns = `id, kind, by_party, coalesce(amount, 0), moved_at, order_id`

type dealMove struct {
	domain.Move

	DealID uuid.UUID
}

func (s pgDeals) Moves(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]domain.Move, error) {
	rows, err := s.db.Query(ctx, `SELECT `+moveColumns+`, deal_id FROM deal.moves
WHERE deal_id = ANY(@ids) ORDER BY id`, pgx.StrictNamedArgs{"ids": ids})
	if err != nil {
		return nil, fmt.Errorf("select moves: %w", err)
	}
	moves, err := pgx.CollectRows(rows, pgx.RowToStructByPos[dealMove])
	if err != nil {
		return nil, fmt.Errorf("read moves: %w", err)
	}
	out := map[uuid.UUID][]domain.Move{}
	for _, m := range moves {
		out[m.DealID] = append(out[m.DealID], m.Move)
	}
	return out, nil
}

func (s pgDeals) MovesOf(ctx context.Context, deal uuid.UUID, ids []uuid.UUID) ([]domain.Move, error) {
	rows, err := s.db.Query(ctx, `SELECT `+moveColumns+` FROM deal.moves
WHERE deal_id = @deal AND id = ANY(@ids) ORDER BY id`, pgx.StrictNamedArgs{"deal": deal, "ids": ids})
	if err != nil {
		return nil, fmt.Errorf("select moves: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Move])
	if err != nil {
		return nil, fmt.Errorf("read moves: %w", err)
	}
	return out, nil
}

// selectOrder reads orders as o with their deals.
const selectOrder = `SELECT o.deal_id, o.listing_id, o.buyer_id, o.seller_id, ` + orderColumns + `
FROM deal.orders o
`

const (
	ordersOfBuyer  = selectOrder + `WHERE o.buyer_id = @account AND o.id < @before ORDER BY o.id DESC LIMIT @limit`
	ordersOfSeller = selectOrder + `WHERE o.seller_id = @account AND o.id < @before ORDER BY o.id DESC LIMIT @limit`
)

func scanOrder(row pgx.CollectableRow) (OrderRow, error) {
	var (
		r OrderRow
		o orderScan
	)
	if err := row.Scan(append([]any{&r.DealID, &r.ListingID, &r.BuyerID, &r.SellerID}, o.dest()...)...); err != nil {
		return OrderRow{}, fmt.Errorf("scan order: %w", err)
	}
	r.Order = *o.order()
	return r, nil
}

func (s pgDeals) ListOrders(ctx context.Context, account uuid.UUID, as domain.Party, p page.Request) ([]OrderRow, error) {
	q := ordersOfBuyer
	if as == domain.Seller {
		q = ordersOfSeller
	}
	rows, err := s.db.Query(ctx, q, pgx.StrictNamedArgs{"account": account, "before": p.Before(), "limit": p.Fetch()})
	if err != nil {
		return nil, fmt.Errorf("select orders: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanOrder)
	if err != nil {
		return nil, fmt.Errorf("read orders: %w", err)
	}
	return out, nil
}

func (s pgDeals) Order(ctx context.Context, id uuid.UUID) (OrderRow, error) {
	rows, err := s.db.Query(ctx, selectOrder+`WHERE o.id = @id`, pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return OrderRow{}, fmt.Errorf("select order: %w", err)
	}
	r, err := pgx.CollectOneRow(rows, scanOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrderRow{}, ErrNotFound
	}
	if err != nil {
		return OrderRow{}, fmt.Errorf("read order: %w", err)
	}
	return r, nil
}

func (s pgDeals) Moved(ctx context.Context, deal uuid.UUID, by domain.Party, key uuid.UUID) (bool, error) {
	var moved bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (
    SELECT 1 FROM deal.moves WHERE deal_id = @deal AND by_party = @by AND request_key = @key)`,
		pgx.StrictNamedArgs{"deal": deal, "by": string(by), "key": key}).Scan(&moved); err != nil {
		return false, fmt.Errorf("find the key's move: %w", err)
	}
	return moved, nil
}

func (s pgDeals) OrdersWithCode(ctx context.Context, c, code string) ([]OrderRow, error) {
	rows, err := s.db.Query(ctx, selectOrder+`WHERE o.carrier = @carrier AND o.tracking_code = @code ORDER BY o.id`,
		pgx.StrictNamedArgs{"carrier": c, "code": code})
	if err != nil {
		return nil, fmt.Errorf("select orders: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanOrder)
	if err != nil {
		return nil, fmt.Errorf("read orders: %w", err)
	}
	return out, nil
}

func (s pgDeals) HasShipment(ctx context.Context, c, code string) (bool, error) {
	var has bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deal.orders WHERE carrier = @carrier AND tracking_code = @code)`,
		pgx.StrictNamedArgs{"carrier": c, "code": code}).Scan(&has); err != nil {
		return false, fmt.Errorf("find the shipment: %w", err)
	}
	return has, nil
}
