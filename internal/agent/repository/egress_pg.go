package repository

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/agent/domain"
)

type pgEgress struct{ db *pgxpool.Pool }

// NewEgress is Egress over Postgres.
func NewEgress(db *pgxpool.Pool) Egress { return pgEgress{db: db} }

const egressAskColumns = `id, turn_id, conversation_id, host, port, commands, secrets, status, coalesce(scope, ''), reason,
answered_by, created_at, answered_at`

func scanEgressAsk(row pgx.Row) (EgressAsk, error) {
	var a EgressAsk
	err := row.Scan(&a.ID, &a.TurnID, &a.ConversationID, &a.Host, &a.Port, &a.Commands, &a.Secrets, &a.Status, &a.Scope,
		&a.Reason, &a.AnsweredBy, &a.CreatedAt, &a.AnsweredAt)
	return a, scanned(err)
}

func (e pgEgress) AddEgressAsk(ctx context.Context, a EgressAsk) error {
	commands, secrets := a.Commands, a.Secrets
	if commands == nil {
		commands = []string{}
	}
	if secrets == nil {
		secrets = []string{}
	}
	var scope *string
	if a.Scope != "" {
		scope = &a.Scope
	}
	if _, err := e.db.Exec(ctx, `INSERT INTO agent_egress_asks
(id, turn_id, conversation_id, host, port, commands, secrets, status, scope, reason, created_at, answered_at)
VALUES (@id, @turn, @conversation, @host, @port, @commands, @secrets, @status, @scope, @reason, @at, @answered)`, pgx.StrictNamedArgs{
		"id": a.ID, "turn": a.TurnID, "conversation": a.ConversationID, "host": a.Host, "port": a.Port,
		"commands": commands, "secrets": secrets, "status": a.Status, "scope": scope, "reason": a.Reason,
		"at": a.CreatedAt, "answered": a.AnsweredAt,
	}); err != nil {
		return fmt.Errorf("insert agent egress ask: %w", err)
	}
	return nil
}

func (e pgEgress) EgressAsk(ctx context.Context, id uuid.UUID) (EgressAsk, error) {
	a, err := scanEgressAsk(e.db.QueryRow(ctx, `SELECT `+egressAskColumns+` FROM agent_egress_asks WHERE id = @id`,
		pgx.StrictNamedArgs{"id": id}))
	if errors.Is(err, pgx.ErrNoRows) {
		return EgressAsk{}, ErrNotFound
	}
	if err != nil {
		return EgressAsk{}, fmt.Errorf("select agent egress ask: %w", err)
	}
	return a, nil
}

func (e pgEgress) AnswerEgressAsk(ctx context.Context, id uuid.UUID, ans EgressAnswer) (EgressAsk, error) {
	var out EgressAsk
	err := inTx(ctx, e.db, "answer agent egress ask", func(tx pgx.Tx) error {
		var scope *string
		if ans.Scope != "" {
			scope = &ans.Scope
		}
		a, err := scanEgressAsk(tx.QueryRow(ctx, `UPDATE agent_egress_asks
SET status = @status, scope = @scope, reason = @reason, answered_by = @by, answered_at = @at
WHERE id = @id AND status = 'asked'
RETURNING `+egressAskColumns, pgx.StrictNamedArgs{
			"id": id, "status": ans.Status, "scope": scope, "reason": ans.Reason, "by": ans.By, "at": ans.At,
		}))
		if errors.Is(err, pgx.ErrNoRows) {
			if _, readErr := e.EgressAsk(ctx, id); readErr != nil {
				return readErr
			}
			return ErrState
		}
		if err != nil {
			return fmt.Errorf("update agent egress ask: %w", err)
		}
		if a.Scope == domain.EgressConversation && ans.By != nil {
			if _, err = tx.Exec(ctx, `INSERT INTO agent_conversation_hosts (conversation_id, host, created_by, created_at)
VALUES (@conversation, @host, @by, @at) ON CONFLICT DO NOTHING`, pgx.StrictNamedArgs{
				"conversation": a.ConversationID, "host": domain.EgressHost(a.Host, a.Port), "by": *ans.By, "at": ans.At,
			}); err != nil {
				return fmt.Errorf("insert agent conversation host: %w", err)
			}
		}
		out = a
		return nil
	})
	return out, err
}

func (e pgEgress) Hosts(ctx context.Context, conversation uuid.UUID) ([]Host, error) {
	rows, err := e.db.Query(ctx, `SELECT conversation_id, host, created_by, created_at FROM agent_conversation_hosts
WHERE conversation_id = @conversation ORDER BY created_at, host`, pgx.StrictNamedArgs{"conversation": conversation})
	if err != nil {
		return nil, fmt.Errorf("select agent conversation hosts: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Host, error) {
		var h Host
		return h, scanned(r.Scan(&h.ConversationID, &h.Host, &h.CreatedBy, &h.CreatedAt))
	})
	if err != nil {
		return nil, fmt.Errorf("read agent conversation hosts: %w", err)
	}
	return out, nil
}

func (e pgEgress) DeleteHost(ctx context.Context, conversation uuid.UUID, host string) error {
	tag, err := e.db.Exec(ctx, `DELETE FROM agent_conversation_hosts WHERE conversation_id = @conversation AND host = @host`,
		pgx.StrictNamedArgs{"conversation": conversation, "host": host})
	if err != nil {
		return fmt.Errorf("delete agent conversation host: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
