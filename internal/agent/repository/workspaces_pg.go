package repository

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgWorkspaces struct{ db *pgxpool.Pool }

// NewWorkspaces keeps the conversations' saved workspaces on db.
func NewWorkspaces(db *pgxpool.Pool) Workspaces { return pgWorkspaces{db: db} }

func (s pgWorkspaces) LatestWorkspace(ctx context.Context, conversation uuid.UUID) (Workspace, error) {
	var w Workspace
	err := s.db.QueryRow(ctx, `SELECT version, conversation_id, object_key, bytes, saved_at FROM agent_workspaces
WHERE conversation_id = @conversation ORDER BY saved_at DESC, version DESC LIMIT 1`,
		pgx.StrictNamedArgs{"conversation": conversation}).Scan(&w.Version, &w.ConversationID, &w.ObjectKey, &w.Bytes, &w.SavedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("read the latest agent workspace: %w", err)
	}
	return w, nil
}

func (s pgWorkspaces) AddWorkspace(ctx context.Context, w Workspace, keep int) ([]string, error) {
	var keys []string
	err := inTx(ctx, s.db, "add agent workspace", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO agent_workspaces (version, conversation_id, object_key, bytes, saved_at)
VALUES (@version, @conversation, @key, @bytes, @at)`, pgx.StrictNamedArgs{
			"version": w.Version, "conversation": w.ConversationID, "key": w.ObjectKey, "bytes": w.Bytes, "at": w.SavedAt,
		}); err != nil {
			return fmt.Errorf("insert agent workspace: %w", err)
		}
		rows, err := tx.Query(ctx, `DELETE FROM agent_workspaces WHERE version IN (
    SELECT version FROM agent_workspaces WHERE conversation_id = @conversation
    ORDER BY saved_at DESC, version DESC OFFSET @keep)
RETURNING object_key`, pgx.StrictNamedArgs{"conversation": w.ConversationID, "keep": keep})
		if err != nil {
			return fmt.Errorf("delete old agent workspaces: %w", err)
		}
		keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read old agent workspaces: %w", err)
		}
		return nil
	})
	return keys, err
}

func (s pgWorkspaces) DeleteLooseWorkspaces(ctx context.Context, idleBefore time.Time, limit int) ([]string, error) {
	rows, err := s.db.Query(ctx, `DELETE FROM agent_workspaces WHERE version IN (
    SELECT w.version FROM agent_workspaces AS w
    WHERE w.conversation_id IS NULL
        OR w.conversation_id IN (
            SELECT conversation_id FROM agent_workspaces WHERE conversation_id IS NOT NULL
            GROUP BY conversation_id HAVING max(saved_at) < @before)
    LIMIT @limit)
RETURNING object_key`, pgx.StrictNamedArgs{"before": idleBefore, "limit": limit})
	if err != nil {
		return nil, fmt.Errorf("delete loose agent workspaces: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read loose agent workspaces: %w", err)
	}
	return keys, nil
}
