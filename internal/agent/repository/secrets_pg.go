package repository

import (
	"context"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgSecrets struct{ db *pgxpool.Pool }

// NewSecrets keeps the conversations' secrets on db.
func NewSecrets(db *pgxpool.Pool) Secrets { return pgSecrets{db: db} }

func (s pgSecrets) Secrets(ctx context.Context, conversation uuid.UUID) ([]Secret, error) {
	rows, err := s.db.Query(ctx, `SELECT conversation_id, name, value, created_by, created_at
FROM agent.conversation_secrets WHERE conversation_id = @conversation ORDER BY name`,
		pgx.StrictNamedArgs{"conversation": conversation})
	if err != nil {
		return nil, fmt.Errorf("select agent secrets: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Secret, error) {
		var x Secret
		return x, scanned(r.Scan(&x.ConversationID, &x.Name, &x.Value, &x.CreatedBy, &x.CreatedAt))
	})
	if err != nil {
		return nil, fmt.Errorf("read agent secrets: %w", err)
	}
	return out, nil
}

func (s pgSecrets) PutSecret(ctx context.Context, x Secret, limit int) error {
	return inTx(ctx, s.db, "put agent secret", func(tx pgx.Tx) error {
		// The conversation's row locks its secrets, so two puts do not
		// both pass the count.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM agent.agent_conversations WHERE id = @conversation FOR UPDATE`,
			pgx.StrictNamedArgs{"conversation": x.ConversationID}); err != nil {
			return fmt.Errorf("lock the conversation: %w", err)
		}
		var others int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent.conversation_secrets
WHERE conversation_id = @conversation AND name <> @name`, pgx.StrictNamedArgs{
			"conversation": x.ConversationID, "name": x.Name,
		}).Scan(&others); err != nil {
			return fmt.Errorf("count agent secrets: %w", err)
		}
		if others >= limit {
			return ErrFull
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent.conversation_secrets (conversation_id, name, value, created_by, created_at)
VALUES (@conversation, @name, @value, @by, @at)
ON CONFLICT (conversation_id, name) DO UPDATE SET value = excluded.value, created_by = excluded.created_by,
    created_at = excluded.created_at`, pgx.StrictNamedArgs{
			"conversation": x.ConversationID, "name": x.Name, "value": x.Value, "by": x.CreatedBy, "at": x.CreatedAt,
		}); err != nil {
			return fmt.Errorf("upsert agent secret: %w", err)
		}
		return nil
	})
}

func (s pgSecrets) DeleteSecret(ctx context.Context, conversation uuid.UUID, name string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM agent.conversation_secrets WHERE conversation_id = @conversation AND name = @name`,
		pgx.StrictNamedArgs{"conversation": conversation, "name": name})
	if err != nil {
		return fmt.Errorf("delete agent secret: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
