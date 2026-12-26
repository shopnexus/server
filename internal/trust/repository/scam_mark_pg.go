package repository

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/trust/domain"
)

// pruneBatch caps the marks one Save deletes.
const pruneBatch = 1000

type pgScamMarks struct{ db *pgxpool.Pool }

func NewScamMarks(db *pgxpool.Pool) ScamMarks { return pgScamMarks{db} }

func (s pgScamMarks) Save(ctx context.Context, ms []domain.Mark, pruneBefore time.Time) (own [][]byte, err error) {
	if len(ms) == 0 {
		return nil, nil
	}
	hashes, kinds := make([][]byte, len(ms)), make([]string, len(ms))
	accounts, conversations := make([]uuid.UUID, len(ms)), make([]uuid.UUID, len(ms))
	seen := make([]time.Time, len(ms))
	for i, m := range ms {
		hashes[i], kinds[i], accounts[i], conversations[i], seen[i] = m.Hash, string(m.Kind), m.AccountID, m.ConversationID, m.SeenAt
	}
	b := &pgx.Batch{}
	// The other member's row is there only when they sent it first.
	b.Queue(`INSERT INTO trust.scam_marks (mark_hash, account_id, conversation_id, kind, seen_at)
SELECT DISTINCT ON (u.mark_hash, u.account_id, u.conversation_id) u.mark_hash, u.account_id, u.conversation_id, u.kind, u.seen_at
FROM unnest(@hashes::bytea[], @accounts::uuid[], @conversations::uuid[], @kinds::text[], @seen::timestamptz[])
    AS u (mark_hash, account_id, conversation_id, kind, seen_at)
WHERE NOT EXISTS (
    SELECT 1 FROM trust.scam_marks o
    WHERE o.mark_hash = u.mark_hash AND o.conversation_id = u.conversation_id AND o.account_id <> u.account_id)
ORDER BY u.mark_hash, u.account_id, u.conversation_id
ON CONFLICT (mark_hash, account_id, conversation_id) DO UPDATE SET seen_at = greatest(scam_marks.seen_at, EXCLUDED.seen_at)
RETURNING mark_hash`,
		pgx.StrictNamedArgs{"hashes": hashes, "accounts": accounts, "conversations": conversations, "kinds": kinds, "seen": seen},
	).Query(func(rows pgx.Rows) error {
		var scanErr error
		if own, scanErr = pgx.CollectRows(rows, pgx.RowTo[[]byte]); scanErr != nil {
			return fmt.Errorf("upsert scam marks: %w", scanErr)
		}
		return nil
	})
	b.Queue(`DELETE FROM trust.scam_marks WHERE (mark_hash, account_id, conversation_id) IN (
    SELECT mark_hash, account_id, conversation_id FROM trust.scam_marks WHERE seen_at < @before ORDER BY seen_at LIMIT @limit)`,
		pgx.StrictNamedArgs{"before": pruneBefore, "limit": pruneBatch}).Fn = postgres.ExecAs("prune scam marks", nil)
	if err = s.db.SendBatch(ctx, b).Close(); err != nil {
		return nil, fmt.Errorf("save scam marks: %w", err)
	}
	return own, nil
}

func (s pgScamMarks) Known(ctx context.Context, account uuid.UUID, hashes [][]byte) (reported bool, others int, err error) {
	if len(hashes) == 0 {
		return false, 0, nil
	}
	// A case's reports carry its resolution, and a reopened case's lose it.
	if err = s.db.QueryRow(ctx, `WITH seen AS (
    SELECT mark_hash, account_id FROM trust.scam_marks WHERE mark_hash = ANY(@hashes) AND account_id <> @account)
SELECT
    EXISTS (SELECT 1 FROM seen
        JOIN trust.reports r ON r.account_id = seen.account_id AND r.reason = 'scam' AND r.withdrawn_at IS NULL
        JOIN trust.report_resolutions d ON d.id = r.resolution_id AND d.outcome = 'actioned' AND d.reopened_at IS NULL),
    coalesce((SELECT max(n) FROM (SELECT count(DISTINCT account_id) AS n FROM seen GROUP BY mark_hash) AS per_hash), 0)`,
		pgx.StrictNamedArgs{"hashes": hashes, "account": account}).Scan(&reported, &others); err != nil {
		return false, 0, fmt.Errorf("read scam marks: %w", err)
	}
	return reported, others, nil
}
