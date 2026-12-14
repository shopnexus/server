package repository

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/platform/postgres"
)

type pgAccounts struct{ db *pgxpool.Pool }

// NewAccounts returns the Postgres Accounts.
func NewAccounts(db *pgxpool.Pool) Accounts { return pgAccounts{db} }

func (s pgAccounts) Create(ctx context.Context, a domain.Account) error {
	b := &pgx.Batch{}
	queueInsertAccount(b, a)
	return s.db.SendBatch(ctx, b).Close() //nolint:wrapcheck // the statement wraps its own error.
}

// queueInsertAccount inserts a; the same id again does nothing. Create and
// Credentials.SignUp call it.
func queueInsertAccount(b *pgx.Batch, a domain.Account) {
	queue(b, "insert account", `
INSERT INTO account.accounts (id, display_name, status, write_id, created_at, updated_at)
VALUES (@id, NULLIF(@display_name, ''), @status, @write_id, @now, @now)
ON CONFLICT (id) DO NOTHING`, pgx.StrictNamedArgs{
		"id": a.ID(), "display_name": a.DisplayName(), "status": a.StoredStatus(), "write_id": a.WriteID(), "now": a.CreatedAt(),
	}, nil)
	// Only a quick account names the column, so the migration tests'
	// older schemas still take every other insert.
	if a.Quick() {
		queue(b, "mark quick", `UPDATE account.accounts SET quick = true WHERE id = @id AND created_at = @now`,
			pgx.StrictNamedArgs{"id": a.ID(), "now": a.CreatedAt()}, nil)
	}
}

// accountColumns are the columns scanAccount reads.
const accountColumns = `id, coalesce(display_name, ''), coalesce(bio, ''), coalesce(avatar_key, ''), status, suspended_until,
       coalesce(suspend_reason, ''), write_id, created_at, updated_at, last_active_at, deleted_at, away_until, quick`

// scanAccount reads accountColumns.
func scanAccount(row pgx.CollectableRow) (domain.Account, error) {
	var st domain.AccountState
	if err := row.Scan(&st.ID, &st.DisplayName, &st.Bio, &st.AvatarKey, &st.Status, &st.SuspendedUntil, &st.SuspendReason,
		&st.WriteID, &st.CreatedAt, &st.UpdatedAt, &st.LastActiveAt, &st.DeletedAt, &st.AwayUntil, &st.Quick); err != nil {
		return domain.Account{}, fmt.Errorf("scan account: %w", err)
	}
	return domain.RestoreAccount(st), nil
}

func (s pgAccounts) Get(ctx context.Context, id uuid.UUID) (domain.Account, error) {
	rows, err := s.db.Query(ctx, `SELECT `+accountColumns+` FROM account.accounts WHERE id = @id`, pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return domain.Account{}, fmt.Errorf("select account: %w", err)
	}
	a, err := pgx.CollectExactlyOneRow(rows, scanAccount)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Account{}, ErrNotFound
	}
	if err != nil {
		return domain.Account{}, fmt.Errorf("select account: %w", err)
	}
	return a, nil
}

const saveAccount = `
UPDATE account.accounts
SET display_name = NULLIF(@display_name, ''), bio = NULLIF(@bio, ''), avatar_key = NULLIF(@avatar_key, ''), status = @status, suspended_until = @suspended_until,
    suspend_reason = NULLIF(@suspend_reason, ''), updated_at = @updated_at, deleted_at = @deleted_at, away_until = @away_until,
    write_id = @write_id
WHERE id = @id AND (write_id = @read_write_id OR write_id = @write_id)`

// queueSaveAccount queues a's update under writeID; no row is ErrConflict,
// so the batch runs in a tx.
func queueSaveAccount(b *pgx.Batch, a *domain.Account, writeID uuid.UUID) {
	queue(b, "update account", saveAccount, pgx.StrictNamedArgs{
		"id": a.ID(), "read_write_id": a.WriteID(), "write_id": writeID,
		"display_name": a.DisplayName(), "bio": a.Bio(), "avatar_key": a.AvatarKey(), "status": a.StoredStatus(),
		"suspended_until": a.SuspendedUntil(), "suspend_reason": a.SuspendReason(), "updated_at": a.UpdatedAt(),
		"deleted_at": a.DeletedAt(), "away_until": a.StoredAwayUntil(),
	}, ErrConflict)
}

func (s pgAccounts) Save(ctx context.Context, a *domain.Account, writeID uuid.UUID, entry *audit.Entry, evs ...events.Event) error {
	b := &pgx.Batch{}
	queueSaveAccount(b, a, writeID)
	if entry != nil {
		audit.Queue(b, *entry)
	}
	events.Queue(b, evs...)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("save account: %w", err)
	}
	a.Saved(writeID)
	return nil
}

// eraseAccount is what Erase deletes beside the row, in order; identities
// go with their credentials (ON DELETE CASCADE). The email codes go first,
// while the identities still name the account's address.
var eraseAccount = []string{
	`DELETE FROM account.otp_challenges WHERE account_id = @id
OR destination IN (SELECT identifier FROM account.identities WHERE account_id = @id AND kind = 'email')`,
	`DELETE FROM account.otp_quotas
WHERE subject IN (SELECT 'dest:' || identifier FROM account.identities WHERE account_id = @id AND kind = 'email')`,
	`DELETE FROM account.credentials WHERE account_id = @id`,
	`DELETE FROM account.addresses WHERE account_id = @id`,
	`DELETE FROM account.blocks WHERE blocker_id = @id OR blocked_id = @id`,
	`DELETE FROM account.follows WHERE follower_id = @id OR followed_id = @id`,
}

func (s pgAccounts) Erase(ctx context.Context, a *domain.Account, writeID uuid.UUID, evs ...events.Event) error {
	b := &pgx.Batch{}
	queueSaveAccount(b, a, writeID)
	for _, q := range eraseAccount {
		queue(b, "erase", q, pgx.StrictNamedArgs{"id": a.ID()}, nil)
	}
	queue(b, "revoke sessions", `UPDATE account.sessions SET revoked_at = @now, revoke_reason = @reason, write_id = @write_id
WHERE account_id = @id AND revoked_at IS NULL`,
		pgx.StrictNamedArgs{"id": a.ID(), "now": a.UpdatedAt(), "reason": string(domain.RevokedDeleted), "write_id": writeID}, nil)
	events.Queue(b, evs...)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("erase account: %w", err)
	}
	a.Saved(writeID)
	return nil
}

func (s pgAccounts) GetMany(ctx context.Context, ids []uuid.UUID) ([]domain.Account, error) {
	rows, err := s.db.Query(ctx, `SELECT `+accountColumns+` FROM account.accounts WHERE id = ANY(@ids)`, pgx.StrictNamedArgs{"ids": ids})
	if err != nil {
		return nil, fmt.Errorf("select accounts: %w", err)
	}
	accounts, err := pgx.CollectRows(rows, scanAccount)
	if err != nil {
		return nil, fmt.Errorf("read accounts: %w", err)
	}
	return accounts, nil
}

// listAccounts leaves out the ShopNexus system account, which is no
// customer's; Get still reads it.
const listAccounts = `SELECT ` + accountColumns + ` FROM account.accounts WHERE id < @before AND id <> @system
ORDER BY id DESC LIMIT @limit`

func (s pgAccounts) List(ctx context.Context, p page.Request) ([]domain.Account, error) {
	rows, err := s.db.Query(ctx, listAccounts, pgx.StrictNamedArgs{"before": p.Before(), "limit": p.Fetch(), "system": domain.ShopNexusID})
	if err != nil {
		return nil, fmt.Errorf("select accounts: %w", err)
	}
	accounts, err := pgx.CollectRows(rows, scanAccount)
	if err != nil {
		return nil, fmt.Errorf("read accounts: %w", err)
	}
	return accounts, nil
}

// suspendedNow are the accounts whose suspension is in force at @now: a
// lapsed one reads as active, as domain.Account.Status says.
const suspendedNow = `status = 'suspended' AND (suspended_until IS NULL OR suspended_until > @now) AND id <> @system`

// listSuspended orders by the suspension's end, a missing end as infinity,
// then by ID. The cursor is the ID of the last account listed; the query
// reads that account's end to know where to go on. On the first page the
// cursor is the zero ID and @first is true.
const listSuspended = `SELECT ` + accountColumns + ` FROM account.accounts WHERE ` + suspendedNow + `
  AND (@first OR (coalesce(suspended_until, 'infinity'), id) >
      (SELECT coalesce(suspended_until, 'infinity'), id FROM account.accounts WHERE id = @cursor))
ORDER BY coalesce(suspended_until, 'infinity'), id LIMIT @limit`

func (s pgAccounts) ListSuspended(ctx context.Context, now time.Time, p page.Request) ([]domain.Account, error) {
	rows, err := s.db.Query(ctx, listSuspended, pgx.StrictNamedArgs{
		"now": now, "system": domain.ShopNexusID, "first": p.Cursor == (uuid.UUID{}), "cursor": p.Cursor, "limit": p.Fetch(),
	})
	if err != nil {
		return nil, fmt.Errorf("select suspended accounts: %w", err)
	}
	accounts, err := pgx.CollectRows(rows, scanAccount)
	if err != nil {
		return nil, fmt.Errorf("read suspended accounts: %w", err)
	}
	return accounts, nil
}

func (s pgAccounts) CountSuspended(ctx context.Context, now time.Time) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT count(*) FROM account.accounts WHERE `+suspendedNow, pgx.StrictNamedArgs{"now": now, "system": domain.ShopNexusID}).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count suspended accounts: %w", err)
	}
	return n, nil
}

func (s pgAccounts) CountByStatus(ctx context.Context, now, since time.Time) (map[domain.Status]int, error) {
	return postgres.Counts[domain.Status](s.db.Query(ctx, `SELECT CASE WHEN status = 'deleted' THEN 'deleted'
    WHEN status = 'suspended' AND (suspended_until IS NULL OR suspended_until > @now) THEN 'suspended'
    ELSE 'active' END, count(*)
FROM account.accounts WHERE id <> @system AND created_at >= @since GROUP BY 1`,
		pgx.StrictNamedArgs{"now": now, "since": since, "system": domain.ShopNexusID}))
}

func (s pgAccounts) CountWithPhone(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM account.identities i JOIN account.accounts a ON a.id = i.account_id
WHERE i.kind = 'phone' AND a.status <> 'deleted' AND a.id <> @system`, pgx.StrictNamedArgs{"system": domain.ShopNexusID}).Scan(&n); err != nil {
		return 0, fmt.Errorf("count accounts with a phone: %w", err)
	}
	return n, nil
}

// queueLockPair serialises the follows and blocks between a and b, in
// either order, so a follow written beside a block cannot outlive it.
func queueLockPair(batch *pgx.Batch, a, b uuid.UUID) {
	lo, hi := min(a.String(), b.String()), max(a.String(), b.String())
	postgres.QueueLock(batch, "pair", lo, hi)
}

func (s pgAccounts) Block(ctx context.Context, id, blocker, blocked uuid.UUID, at time.Time) error {
	b := &pgx.Batch{}
	// Both rows' share locks keep a block from outliving either erasure.
	postgres.QueueLockLiving(b, blocker, domain.ErrSessionRevoked)
	postgres.QueueLockLiving(b, blocked, domain.ErrAccountDeleted)
	queueLockPair(b, blocker, blocked)
	queue(b, "insert block", `INSERT INTO account.blocks (id, blocker_id, blocked_id, created_at)
VALUES (@id, @blocker, @blocked, @at) ON CONFLICT (blocker_id, blocked_id) DO NOTHING`,
		pgx.StrictNamedArgs{"id": id, "blocker": blocker, "blocked": blocked, "at": at}, nil)
	queue(b, "delete follows", `DELETE FROM account.follows
WHERE (follower_id = @blocker AND followed_id = @blocked) OR (follower_id = @blocked AND followed_id = @blocker)`,
		pgx.StrictNamedArgs{"blocker": blocker, "blocked": blocked}, nil)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("block: %w", err)
	}
	return nil
}

func (s pgAccounts) Unblock(ctx context.Context, blocker, blocked uuid.UUID) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM account.blocks WHERE blocker_id = @blocker AND blocked_id = @blocked`,
		pgx.StrictNamedArgs{"blocker": blocker, "blocked": blocked}); err != nil {
		return fmt.Errorf("delete block: %w", err)
	}
	return nil
}

func (s pgAccounts) Blocked(ctx context.Context, a, b uuid.UUID) (bool, error) {
	var blocked bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM account.blocks
WHERE (blocker_id = @a AND blocked_id = @b) OR (blocker_id = @b AND blocked_id = @a))`,
		pgx.StrictNamedArgs{"a": a, "b": b}).Scan(&blocked); err != nil {
		return false, fmt.Errorf("check block: %w", err)
	}
	return blocked, nil
}

func (s pgAccounts) BlockedWith(ctx context.Context, account uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, `SELECT blocked_id FROM account.blocks WHERE blocker_id = @a
UNION SELECT blocker_id FROM account.blocks WHERE blocked_id = @a`, pgx.StrictNamedArgs{"a": account})
	if err != nil {
		return nil, fmt.Errorf("select blocks: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("read blocks: %w", err)
	}
	return ids, nil
}

func (s pgAccounts) ListBlocks(ctx context.Context, blocker uuid.UUID, p page.Request) ([]Block, error) {
	rows, err := s.db.Query(ctx, `SELECT id, blocked_id, created_at FROM account.blocks
WHERE blocker_id = @blocker AND id < @before ORDER BY id DESC LIMIT @limit`,
		pgx.StrictNamedArgs{"blocker": blocker, "before": p.Before(), "limit": p.Fetch()})
	if err != nil {
		return nil, fmt.Errorf("select blocks: %w", err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Block])
	if err != nil {
		return nil, fmt.Errorf("read blocks: %w", err)
	}
	return blocks, nil
}

func (s pgAccounts) SetLocale(ctx context.Context, id uuid.UUID, locale string) error {
	if _, err := s.db.Exec(ctx, `UPDATE account.accounts SET locale = @locale WHERE id = @id AND locale <> @locale`,
		pgx.StrictNamedArgs{"id": id, "locale": locale}); err != nil {
		return fmt.Errorf("set locale: %w", err)
	}
	return nil
}

func (s pgAccounts) Locale(ctx context.Context, id uuid.UUID) (string, error) {
	var locale string
	err := s.db.QueryRow(ctx, `SELECT locale FROM account.accounts WHERE id = @id`, pgx.StrictNamedArgs{"id": id}).Scan(&locale)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read locale: %w", err)
	}
	return locale, nil
}

func (s pgAccounts) Mailbox(ctx context.Context, id uuid.UUID) (address, locale string, err error) {
	err = s.db.QueryRow(ctx, `
SELECT coalesce((SELECT identifier FROM account.identities WHERE account_id = a.id AND kind = 'email'), ''), a.locale
FROM account.accounts a WHERE a.id = @id`, pgx.StrictNamedArgs{"id": id}).Scan(&address, &locale)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read mailbox: %w", err)
	}
	return address, locale, nil
}

func (s pgAccounts) TouchActive(ctx context.Context, ids []uuid.UUID, at time.Time) error {
	// The rows lock in ID order, so two replicas touching their accounts
	// cannot deadlock.
	if _, err := s.db.Exec(ctx, `
UPDATE account.accounts SET last_active_at = @at
WHERE id IN (
    SELECT id FROM account.accounts
    WHERE id = ANY(@ids) AND (last_active_at IS NULL OR last_active_at < @at::timestamptz - interval '30 seconds')
    ORDER BY id FOR NO KEY UPDATE SKIP LOCKED)`,
		pgx.StrictNamedArgs{"ids": ids, "at": at}); err != nil {
		return fmt.Errorf("touch account: %w", err)
	}
	return nil
}
