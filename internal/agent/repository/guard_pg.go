package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres"
)

type pgGuard struct{ db *pgxpool.Pool }

// NewGuard keeps the guard's hidden values and settings on db.
func NewGuard(db *pgxpool.Pool) Guard { return pgGuard{db: db} }

func (g pgGuard) NameHidden(ctx context.Context, conversation uuid.UUID, list []ToHide, at time.Time) ([]string, error) {
	names := make([]string, len(list))
	if len(list) == 0 {
		return names, nil
	}
	err := inTx(ctx, g.db, "name hidden values", func(tx pgx.Tx) error {
		// Two checks of one conversation take turns, so a value gets one
		// name and a name one value.
		b := &pgx.Batch{}
		postgres.QueueLock(b, "agent_hidden_values", conversation)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return fmt.Errorf("lock the conversation's hidden values: %w", err)
		}
		digests := make([][]byte, len(list))
		for i := range list {
			digests[i] = list[i].Digest
		}
		rows, err := tx.Query(ctx, `UPDATE agent.hidden_values SET seen_at = greatest(seen_at, @at)
WHERE conversation_id = @conversation AND digest = ANY(@digests) RETURNING digest, name`,
			pgx.StrictNamedArgs{"conversation": conversation, "digests": digests, "at": at})
		if err != nil {
			return fmt.Errorf("mark hidden values seen: %w", err)
		}
		known := map[string]string{}
		var digest []byte
		var name string
		if _, err = pgx.ForEachRow(rows, []any{&digest, &name}, func() error {
			known[string(digest)] = name
			return nil
		}); err != nil {
			return fmt.Errorf("read hidden values: %w", err)
		}
		next, err := lastNumbers(ctx, tx, conversation)
		if err != nil {
			return err
		}
		taken, err := memberNames(ctx, tx, conversation)
		if err != nil {
			return err
		}
		for i, v := range list {
			if n, ok := known[string(v.Digest)]; ok {
				names[i] = n
				continue
			}
			var n string
			for n == "" || taken[n] {
				next[v.Kind]++
				n = v.Kind.Prefix() + "_" + strconv.Itoa(next[v.Kind])
			}
			if _, err = tx.Exec(ctx, `INSERT INTO agent.hidden_values (conversation_id, name, kind, digest, value, created_at, seen_at)
VALUES (@conversation, @name, @kind, @digest, @value, @at, @at)`, pgx.StrictNamedArgs{
				"conversation": conversation, "name": n, "kind": v.Kind, "digest": v.Digest, "value": v.Value, "at": at,
			}); err != nil {
				return fmt.Errorf("insert hidden value: %w", err)
			}
			known[string(v.Digest)], names[i] = n, n
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

// memberNames are the names of the conversation's member secrets, which a
// hidden value's name must not take.
func memberNames(ctx context.Context, tx pgx.Tx, conversation uuid.UUID) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT name FROM agent.conversation_secrets WHERE conversation_id = @conversation`,
		pgx.StrictNamedArgs{"conversation": conversation})
	if err != nil {
		return nil, fmt.Errorf("select secret names: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read secret names: %w", err)
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out, nil
}

// lastNumbers is each kind's highest number in the conversation's names.
func lastNumbers(ctx context.Context, tx pgx.Tx, conversation uuid.UUID) (map[domain.PersonalKind]int, error) {
	rows, err := tx.Query(ctx, `SELECT kind, name FROM agent.hidden_values WHERE conversation_id = @conversation`,
		pgx.StrictNamedArgs{"conversation": conversation})
	if err != nil {
		return nil, fmt.Errorf("select hidden names: %w", err)
	}
	out := map[domain.PersonalKind]int{}
	var kind domain.PersonalKind
	var name string
	if _, err = pgx.ForEachRow(rows, []any{&kind, &name}, func() error {
		n, _ := strconv.Atoi(name[strings.LastIndexByte(name, '_')+1:])
		out[kind] = max(out[kind], n)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read hidden names: %w", err)
	}
	return out, nil
}

const hiddenColumns = `conversation_id, name, kind, digest, value, created_at, seen_at`

func scanHidden(r pgx.CollectableRow) (Hidden, error) {
	var h Hidden
	return h, scanned(r.Scan(&h.ConversationID, &h.Name, &h.Kind, &h.Digest, &h.Value, &h.CreatedAt, &h.SeenAt))
}

func (g pgGuard) Hidden(ctx context.Context, conversation uuid.UUID) ([]Hidden, error) {
	rows, err := g.db.Query(ctx, `SELECT `+hiddenColumns+` FROM agent.hidden_values
WHERE conversation_id = @conversation AND value IS NOT NULL ORDER BY seen_at DESC, name`,
		pgx.StrictNamedArgs{"conversation": conversation})
	if err != nil {
		return nil, fmt.Errorf("select hidden values: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanHidden)
	if err != nil {
		return nil, fmt.Errorf("read hidden values: %w", err)
	}
	return out, nil
}

func (g pgGuard) HiddenValue(ctx context.Context, conversation uuid.UUID, name string) (Hidden, error) {
	rows, err := g.db.Query(ctx, `SELECT `+hiddenColumns+` FROM agent.hidden_values
WHERE conversation_id = @conversation AND name = @name AND value IS NOT NULL`,
		pgx.StrictNamedArgs{"conversation": conversation, "name": name})
	if err != nil {
		return Hidden{}, fmt.Errorf("select hidden value: %w", err)
	}
	h, err := pgx.CollectExactlyOneRow(rows, scanHidden)
	if errors.Is(err, pgx.ErrNoRows) {
		return Hidden{}, ErrNotFound
	}
	if err != nil {
		return Hidden{}, fmt.Errorf("read hidden value: %w", err)
	}
	return h, nil
}

func (g pgGuard) CountHidden(ctx context.Context, from time.Time) (map[domain.PersonalKind]int, error) {
	rows, err := g.db.Query(ctx, `SELECT kind, count(*) FROM agent.hidden_values WHERE created_at >= @from GROUP BY kind`,
		pgx.StrictNamedArgs{"from": from})
	if err != nil {
		return nil, fmt.Errorf("count hidden values: %w", err)
	}
	out := map[domain.PersonalKind]int{}
	var kind domain.PersonalKind
	var n int
	if _, err = pgx.ForEachRow(rows, []any{&kind, &n}, func() error {
		out[kind] = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read hidden counts: %w", err)
	}
	return out, nil
}

func (g pgGuard) EraseHiddenBefore(ctx context.Context, before time.Time, limit int) (int, error) {
	tag, err := g.db.Exec(ctx, `UPDATE agent.hidden_values SET digest = NULL, value = NULL
WHERE (conversation_id, name) IN (SELECT conversation_id, name FROM agent.hidden_values
    WHERE seen_at < @before AND value IS NOT NULL LIMIT @limit)`, pgx.StrictNamedArgs{"before": before, "limit": limit})
	if err != nil {
		return 0, fmt.Errorf("erase old hidden values: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func (g pgGuard) EraseAccountHidden(ctx context.Context, account uuid.UUID) error {
	if _, err := g.db.Exec(ctx, `UPDATE agent.hidden_values SET digest = NULL, value = NULL
WHERE conversation_id IN (SELECT id FROM agent.agent_conversations WHERE subject_kind = 'account' AND subject_id = @account)
    AND value IS NOT NULL`, pgx.StrictNamedArgs{"account": account}); err != nil {
		return fmt.Errorf("erase the account's hidden values: %w", err)
	}
	return nil
}

func (g pgGuard) EraseHiddenDigests(ctx context.Context, digests [][]byte) error {
	if _, err := g.db.Exec(ctx, `UPDATE agent.hidden_values SET digest = NULL, value = NULL WHERE digest = ANY(@digests)`,
		pgx.StrictNamedArgs{"digests": digests}); err != nil {
		return fmt.Errorf("erase hidden values by digest: %w", err)
	}
	return nil
}

func (g pgGuard) Guardrails(ctx context.Context) (Guardrails, bool, error) {
	var x Guardrails
	err := g.db.QueryRow(ctx, `SELECT hide_personal_data, updated_by, updated_at FROM agent.guardrails`).
		Scan(&x.HidePersonalData, &x.UpdatedBy, &x.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Guardrails{}, false, nil
	}
	if err != nil {
		return Guardrails{}, false, fmt.Errorf("select agent guardrails: %w", err)
	}
	return x, true, nil
}

func (g pgGuard) SetGuardrails(ctx context.Context, x Guardrails, e audit.Entry) error {
	b := &pgx.Batch{}
	b.Queue(`INSERT INTO agent.guardrails (singleton, hide_personal_data, updated_by, updated_at)
VALUES (TRUE, @hide, @by, @at)
ON CONFLICT (singleton) DO UPDATE SET hide_personal_data = excluded.hide_personal_data,
    updated_by = excluded.updated_by, updated_at = excluded.updated_at`, pgx.StrictNamedArgs{
		"hide": x.HidePersonalData, "by": x.UpdatedBy, "at": x.UpdatedAt,
	}).Fn = postgres.ExecAs("upsert agent guardrails", nil)
	audit.Queue(b, e)
	if err := pgx.BeginFunc(ctx, g.db, func(tx pgx.Tx) error { return tx.SendBatch(ctx, b).Close() }); err != nil {
		return fmt.Errorf("set agent guardrails: %w", err)
	}
	return nil
}
