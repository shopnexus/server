package repository

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/boost/domain"
	"github.com/shopnexus/server/internal/platform/postgres"
)

const termColumns = `id, seller_id, request_key, plan_code, run_days, price, boosts, boosts_used, status, payment_id,
       created_at, starts_at, ends_at, closed_at, write_id`

func scanTerm(row pgx.CollectableRow) (domain.Term, error) {
	var st domain.TermState
	if err := row.Scan(&st.ID, &st.SellerID, &st.RequestKey, &st.Plan, &st.Days, &st.Price, &st.Boosts, &st.BoostsUsed,
		&st.Status, &st.PaymentID, &st.CreatedAt, &st.StartsAt, &st.EndsAt, &st.ClosedAt, &st.WriteID); err != nil {
		return domain.Term{}, fmt.Errorf("scan plan term: %w", err)
	}
	return domain.RestoreTerm(st), nil
}

func readTerms(ctx context.Context, q querier, where string, args pgx.StrictNamedArgs) ([]domain.Term, error) {
	rows, err := q.Query(ctx, `SELECT `+termColumns+` FROM boost.plan_terms `+where, args)
	if err != nil {
		return nil, fmt.Errorf("select plan terms: %w", err)
	}
	ts, err := pgx.CollectRows(rows, scanTerm)
	if err != nil {
		return nil, fmt.Errorf("read plan terms: %w", err)
	}
	return ts, nil
}

func oneTerm(ctx context.Context, q querier, where string, args pgx.StrictNamedArgs) (domain.Term, error) {
	ts, err := readTerms(ctx, q, where, args)
	if err != nil {
		return domain.Term{}, err
	}
	if len(ts) == 0 {
		return domain.Term{}, domain.ErrTermNotFound
	}
	return ts[0], nil
}

func (s pgStore) InsertTerm(ctx context.Context, t domain.Term) (domain.Term, bool, error) {
	st := t.State()
	var (
		out     domain.Term
		existed bool
	)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		lock := &pgx.Batch{}
		postgres.QueueLockLiving(lock, st.SellerID, accountdomain.ErrSessionRevoked)
		postgres.QueueLock(lock, "plan", st.SellerID)
		if err := tx.SendBatch(ctx, lock).Close(); err != nil {
			return fmt.Errorf("lock seller's plans: %w", err)
		}
		current, err := readTerms(ctx, tx, `WHERE seller_id = @seller AND (request_key = @key OR status = 'awaiting_payment'
    OR (status = 'active' AND ends_at > @at)) ORDER BY request_key = @key DESC`,
			pgx.StrictNamedArgs{"seller": st.SellerID, "key": st.RequestKey, "at": st.CreatedAt})
		if err != nil {
			return err
		}
		for i := range current {
			c := current[i]
			cs := c.State()
			switch {
			case cs.RequestKey == st.RequestKey:
				out, existed = c, true
				return nil
			case c.Status() == domain.StatusActive && c.Plan() != st.Plan:
				return domain.ErrPlanActive
			case c.Status() == domain.StatusAwaiting && c.Plan() == st.Plan:
				out, existed = c, true
				return nil
			case c.Status() == domain.StatusAwaiting:
				return domain.ErrPlanPending
			default:
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO boost.plan_terms (id, seller_id, request_key, plan_code, run_days, price, boosts,
    status, payment_id, created_at, write_id)
VALUES (@id, @seller, @key, @plan, @days, @price, @boosts, @status, @payment, @created_at, @write_id)`, pgx.StrictNamedArgs{
			"id": st.ID, "seller": st.SellerID, "key": st.RequestKey, "plan": st.Plan, "days": st.Days, "price": st.Price,
			"boosts": st.Boosts, "status": st.Status, "payment": st.PaymentID, "created_at": st.CreatedAt, "write_id": st.WriteID,
		}); err != nil {
			return fmt.Errorf("insert plan term: %w", err)
		}
		out = t
		return nil
	})
	if err != nil {
		return domain.Term{}, false, fmt.Errorf("buy plan: %w", err)
	}
	return out, existed, nil
}

func (s pgStore) TermByKey(ctx context.Context, seller, key uuid.UUID) (domain.Term, error) {
	return oneTerm(ctx, s.db, `WHERE seller_id = @seller AND request_key = @key`, pgx.StrictNamedArgs{"seller": seller, "key": key})
}

func (s pgStore) Term(ctx context.Context, id uuid.UUID) (domain.Term, error) {
	return oneTerm(ctx, s.db, `WHERE id = @id`, pgx.StrictNamedArgs{"id": id})
}

func (s pgStore) TermByPayment(ctx context.Context, payment uuid.UUID) (domain.Term, error) {
	return oneTerm(ctx, s.db, `WHERE payment_id = @payment`, pgx.StrictNamedArgs{"payment": payment})
}

func (s pgStore) Terms(ctx context.Context, seller uuid.UUID, at time.Time) ([]domain.Term, error) {
	return readTerms(ctx, s.db, `WHERE seller_id = @seller AND (status = 'awaiting_payment' OR (status = 'active' AND ends_at > @at))
ORDER BY starts_at NULLS LAST, id`, pgx.StrictNamedArgs{"seller": seller, "at": at})
}

func (s pgStore) SaveTerm(ctx context.Context, t *domain.Term, writeID uuid.UUID) error {
	st := t.State()
	tag, err := s.db.Exec(ctx, `UPDATE boost.plan_terms SET status = @status, starts_at = @starts_at, ends_at = @ends_at,
    closed_at = @closed_at, write_id = @write_id
WHERE id = @id AND write_id = @read_write_id`, pgx.StrictNamedArgs{
		"id": st.ID, "status": st.Status, "starts_at": st.StartsAt, "ends_at": st.EndsAt, "closed_at": st.ClosedAt,
		"write_id": writeID, "read_write_id": st.WriteID,
	})
	if err != nil {
		return fmt.Errorf("save plan term: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	t.Saved(writeID)
	return nil
}

// spend takes one boost of term, which must run at at; domain.ErrNoCredit
// when it does not or has none left.
func spend(ctx context.Context, tx pgx.Tx, term uuid.UUID, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE boost.plan_terms SET boosts_used = boosts_used + 1
WHERE id = @id AND status = 'active' AND starts_at <= @at AND ends_at > @at AND boosts_used < boosts`,
		pgx.StrictNamedArgs{"id": term, "at": at})
	if err != nil {
		return fmt.Errorf("spend a plan boost: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNoCredit
	}
	return nil
}
