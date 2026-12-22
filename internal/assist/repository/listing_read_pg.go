package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/assist/domain"
	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/platform/stream"
)

type pgListingReads struct{ db *pgxpool.Pool }

func NewListingReads(db *pgxpool.Pool) ListingReads { return pgListingReads{db} }

// insertRead takes in the seller's words waiting under the read's account
// and request key. The columns keep their first name, transcript.
const insertRead = `
INSERT INTO assist.listing_reads (id, account_id, source, media_id, transcript,
    status, failure, failure_reason, photos, draft, created_at, expires_at, write_id, request_key)
VALUES (@id, @account_id, @source, @media_id,
    (SELECT text FROM assist.listing_read_transcripts
     WHERE account_id = @account_id AND request_key = @words_key),
    @status, NULLIF(@failure, ''), NULLIF(@failure_reason, ''), @photos, @draft, @created_at,
    @expires_at, @write_id, @request_key)`

const saveRead = `
UPDATE assist.listing_reads SET status = @status, failure = NULLIF(@failure, ''),
    failure_reason = NULLIF(@failure_reason, ''), photos = @photos,
    draft = @draft, write_id = @write_id,
    transcript = CASE WHEN @status::text = 'reading' THEN transcript END
WHERE id = @id AND (write_id = @read_write_id OR write_id = @write_id)
RETURNING old.write_id = @write_id`

// errSaved aborts a save whose row is at its write ID already.
var errSaved = errors.New("assist: saved already")

// readArgs are a read's columns. A step not reached yet is NULL, which a
// nil []byte encodes.
func readArgs(st domain.ListingReadState) (pgx.StrictNamedArgs, error) {
	var (
		photos, draft []byte
		err           error
	)
	if st.Photos != nil {
		if photos, err = json.Marshal(st.Photos); err != nil {
			return nil, fmt.Errorf("encode photos: %w", err)
		}
	}
	if st.Draft != nil {
		if draft, err = json.Marshal(st.Draft); err != nil {
			return nil, fmt.Errorf("encode draft: %w", err)
		}
	}
	return pgx.StrictNamedArgs{
		"id": st.ID, "account_id": st.AccountID, "source": st.Source, "media_id": st.Media,
		"status": st.Status, "failure": st.Failure, "failure_reason": st.FailureReason, "photos": photos, "draft": draft,
		"created_at": st.CreatedAt, "expires_at": st.ExpiresAt, "write_id": st.WriteID,
	}, nil
}

func (s pgListingReads) Insert(ctx context.Context, r domain.ListingRead, key uuid.UUID) (uuid.UUID, error) {
	st := r.State()
	a, err := readArgs(st)
	if err != nil {
		return uuid.Nil(), err
	}
	a["request_key"], a["words_key"] = nil, key.String()
	if key != uuid.Nil() {
		a["request_key"] = key
	}
	// Stale waits go outside the transaction, so a refused insert prunes them too.
	if _, err = s.db.Exec(ctx, `DELETE FROM assist.listing_read_transcripts WHERE created_at < @stale`,
		pgx.StrictNamedArgs{"stale": st.CreatedAt.Add(-domain.WordsWait)}); err != nil {
		return uuid.Nil(), fmt.Errorf("delete stale words: %w", err)
	}
	id := st.ID
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var (
			stored *uuid.UUID
			n      int
		)
		b := &pgx.Batch{}
		// A share lock on the account's row: an insert that commits after
		// Erase waits for it and sees the tombstone.
		postgres.QueueLockLiving(b, st.AccountID, accountdomain.ErrSessionRevoked)
		postgres.QueueLock(b, "listing_reads", st.Source, st.AccountID)
		b.Queue(`SELECT (SELECT id FROM assist.listing_reads WHERE id = @id OR (account_id = @account AND request_key = @key) LIMIT 1),
       (SELECT count(*) FROM assist.listing_reads WHERE account_id = @account AND source = @source AND created_at > @since)`,
			pgx.StrictNamedArgs{
				"id": st.ID, "account": st.AccountID, "key": a["request_key"], "source": string(st.Source),
				"since": st.CreatedAt.Add(-domain.ReadWindow),
			}).
			QueryRow(func(row pgx.Row) error {
				if scanErr := row.Scan(&stored, &n); scanErr != nil {
					return fmt.Errorf("count reads: %w", scanErr)
				}
				return nil
			})
		if txErr := tx.SendBatch(ctx, b).Close(); txErr != nil {
			return txErr //nolint:wrapcheck // wrapped below
		}
		// The row of a retried step, or of this key's first request.
		if stored != nil {
			id = *stored
			return nil
		}
		if n >= st.Source.Cap() {
			return domain.ErrReadLimit
		}
		b = &pgx.Batch{}
		b.Queue(insertRead, a)
		b.Queue(`DELETE FROM assist.listing_read_transcripts WHERE account_id = @account AND request_key = @key`,
			pgx.StrictNamedArgs{"account": st.AccountID, "key": key.String()})
		stream.Queue(b, []uuid.UUID{st.AccountID}, stream.Hint{Kind: stream.KindListingRead, ListingReadID: &id})
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return uuid.Nil(), fmt.Errorf("insert listing read: %w", err)
	}
	return id, nil
}

func (s pgListingReads) ByKey(ctx context.Context, account, key uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.db.QueryRow(ctx, `SELECT id FROM assist.listing_reads WHERE account_id = @account AND request_key = @key`,
		pgx.StrictNamedArgs{"account": account, "key": key}).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil(), domain.ErrNotFound
	}
	if err != nil {
		return uuid.Nil(), fmt.Errorf("select the key's read: %w", err)
	}
	return id, nil
}

func (s pgListingReads) Save(ctx context.Context, r *domain.ListingRead, writeID uuid.UUID) error {
	st := r.State()
	a, err := readArgs(st)
	if err != nil {
		return err
	}
	for _, k := range []string{"account_id", "source", "media_id", "created_at", "expires_at"} {
		delete(a, k)
	}
	a["read_write_id"], a["write_id"] = st.WriteID, writeID
	id := st.ID
	b := &pgx.Batch{}
	b.Queue(saveRead, a).QueryRow(func(row pgx.Row) error {
		var saved bool
		scanErr := row.Scan(&saved)
		if errors.Is(scanErr, pgx.ErrNoRows) {
			return ErrConflict
		}
		if scanErr != nil {
			return fmt.Errorf("update read: %w", scanErr)
		}
		if saved {
			return errSaved
		}
		return nil
	})
	stream.Queue(b, []uuid.UUID{st.AccountID}, stream.Hint{Kind: stream.KindListingRead, ListingReadID: &id})
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
	// A retried step finds its row at writeID, written from the same journaled
	// read: the rollback drops only its second notice.
	if err != nil && !errors.Is(err, errSaved) {
		return fmt.Errorf("save listing read: %w", err)
	}
	r.Saved(writeID)
	return nil
}

func (s pgListingReads) Get(ctx context.Context, id uuid.UUID) (domain.ListingRead, error) {
	var (
		st            domain.ListingReadState
		photos, draft []byte
	)
	err := s.db.QueryRow(ctx, `SELECT id, account_id, source, media_id,
       status, coalesce(failure, ''), coalesce(failure_reason, ''), photos, draft, created_at, expires_at, write_id
FROM assist.listing_reads WHERE id = @id`, pgx.StrictNamedArgs{"id": id}).
		Scan(&st.ID, &st.AccountID, &st.Source, &st.Media,
			&st.Status, &st.Failure, &st.FailureReason, &photos, &draft, &st.CreatedAt, &st.ExpiresAt, &st.WriteID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ListingRead{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.ListingRead{}, fmt.Errorf("select listing read: %w", err)
	}
	for _, col := range []struct {
		raw  []byte
		into any
		name string
	}{{photos, &st.Photos, "photos"}, {draft, &st.Draft, "draft"}} {
		if col.raw == nil {
			continue
		}
		if err = json.Unmarshal(col.raw, col.into); err != nil {
			return domain.ListingRead{}, fmt.Errorf("decode %s: %w", col.name, err)
		}
	}
	return domain.RestoreListingRead(st), nil
}

func (s pgListingReads) Words(ctx context.Context, id uuid.UUID) (string, error) {
	var text string
	err := s.db.QueryRow(ctx, `SELECT coalesce(transcript, '') FROM assist.listing_reads WHERE id = @id`, pgx.StrictNamedArgs{"id": id}).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("select words: %w", err)
	}
	return text, nil
}

func (s pgListingReads) SetWords(ctx context.Context, id uuid.UUID, text string) error {
	if _, err := s.db.Exec(ctx, `UPDATE assist.listing_reads SET transcript = @text WHERE id = @id AND status = 'reading'`,
		pgx.StrictNamedArgs{"id": id, "text": text}); err != nil {
		return fmt.Errorf("set words: %w", err)
	}
	return nil
}

func (s pgListingReads) PutWords(ctx context.Context, account uuid.UUID, requestKey, text string, at time.Time) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO assist.listing_read_transcripts (account_id, request_key, text, created_at)
VALUES (@account, @key, @text, @at)
ON CONFLICT (account_id, request_key) DO UPDATE SET text = excluded.text, created_at = excluded.created_at`,
		pgx.StrictNamedArgs{"account": account, "key": requestKey, "text": text, "at": at}); err != nil {
		return fmt.Errorf("keep words: %w", err)
	}
	return nil
}

func (s pgListingReads) DeleteWords(ctx context.Context, account uuid.UUID, requestKey string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM assist.listing_read_transcripts WHERE account_id = @account AND request_key = @key`,
		pgx.StrictNamedArgs{"account": account, "key": requestKey}); err != nil {
		return fmt.Errorf("delete waiting words: %w", err)
	}
	return nil
}

func (s pgListingReads) Delete(ctx context.Context, id uuid.UUID) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM assist.listing_reads WHERE id = @id`, pgx.StrictNamedArgs{"id": id}); err != nil {
		return fmt.Errorf("delete listing read: %w", err)
	}
	return nil
}

func (s pgListingReads) DeleteAccount(ctx context.Context, account uuid.UUID) error {
	b := &pgx.Batch{}
	b.Queue(`DELETE FROM assist.listing_reads WHERE account_id = @account`, pgx.StrictNamedArgs{"account": account})
	b.Queue(`DELETE FROM assist.listing_read_transcripts WHERE account_id = @account`, pgx.StrictNamedArgs{"account": account})
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("delete the account's reads: %w", err)
	}
	return nil
}
