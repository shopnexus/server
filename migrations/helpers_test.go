package migrations_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/catalog/catalogtest"
)

// null is s, or NULL for the empty string.
func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// listing puts an active listing of seller's in db and returns its ID.
func listing(t *testing.T, db *pgxpool.Pool, seller uuid.UUID) uuid.UUID {
	t.Helper()
	return catalogtest.Listing(t, db, seller)
}

// insertPairDeal inserts a deal in the conversation of its buyer and
// seller, which it opens when the two have none.
const insertPairDeal = `WITH pair AS (
    INSERT INTO chat.conversations (id, account_a, account_b, kind, created_at)
    VALUES (uuidv7(), LEAST(@buyer::uuid, @seller::uuid), GREATEST(@buyer::uuid, @seller::uuid), 'pair', now())
    ON CONFLICT (account_a, account_b) WHERE kind = 'pair' DO UPDATE SET kind = excluded.kind
    RETURNING id
)
INSERT INTO deal.deals (id, conversation_id, listing_id, buyer_id, seller_id, status, listed_price, write_id, created_at,
    updated_at)
SELECT @deal, pair.id, @listing, @buyer, @seller, 'negotiating', 1500000, @deal, now(), now() FROM pair`

// orderRow is an order to insert; a nil field is NULL, and a shipment's
// columns come with mode.
type orderRow struct {
	status                string
	price                 int64
	mode, by, reason, end *string
	shipped, closed       *time.Time
}

// insertOrder puts r on a new deal of buyer's on a new listing of seller's.
func insertOrder(ctx context.Context, t *testing.T, db *pgxpool.Pool, buyer, seller uuid.UUID, r orderRow) (uuid.UUID, error) {
	t.Helper()
	deal, order := uuid.NewV7(), uuid.NewV7()
	a := pgx.NamedArgs{"deal": deal, "listing": listing(t, db, seller), "buyer": buyer, "seller": seller}
	if _, err := db.Exec(ctx, insertPairDeal, a); err != nil {
		t.Fatal(err)
	}
	var carrier, code, state any
	if r.mode != nil {
		carrier, code, state = "ghtk", order.String(), "in_transit"
	}
	a["order"], a["status"], a["price"], a["mode"], a["carrier"], a["code"], a["state"] = order, r.status, r.price, r.mode, carrier, code, state
	a["by"], a["reason"], a["shipped"], a["closed"], a["end"] = r.by, r.reason, r.shipped, r.closed, r.end
	_, err := db.Exec(ctx, `INSERT INTO deal.orders (id, deal_id, listing_id, buyer_id, seller_id, status, price,
    recipient_name, recipient_phone, recipient_street, recipient_commune, recipient_kind, shipment_mode, carrier,
    tracking_code, shipment_status, cancelled_by, cancel_reason, completed_by, requested_at, shipped_at, closed_at)
VALUES (@order, @deal, @listing, @buyer, @seller, @status, @price, 'Hân', '+84912345678', '1 Lê Lợi', '00004', 'home',
    @mode, @carrier, @code, @state, @by, @reason, @end, now(), @shipped, @closed)`, a)
	return order, err
}

// broke reports whether err is a CHECK named name.
func broke(err error, name string) bool {
	e, ok := errors.AsType[*pgconn.PgError](err)
	return ok && e.Code == "23514" && e.ConstraintName == name
}
