package repository

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/den-agent/den/agent"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/platform/postgres"
)

type pgMemory struct{ db *pgxpool.Pool }

// NewMemory keeps the members' memory notes on db.
func NewMemory(db *pgxpool.Pool) Memory { return pgMemory{db: db} }

const selectKept = `SELECT id, body, created_at, deleted_at FROM agent_memory_notes
WHERE member_id = @member AND deleted_at IS NULL ORDER BY created_at, id`

func scanNote(r pgx.CollectableRow) (Note, error) {
	var n Note
	return n, scanned(r.Scan(&n.ID, &n.Text, &n.CreatedAt, &n.DeletedAt))
}

// collectNotes reads a batch result's notes into out.
func collectNotes(what string, out *[]Note) func(pgx.BatchResults) error {
	return func(br pgx.BatchResults) error {
		rows, err := br.Query()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if *out, err = pgx.CollectRows(rows, scanNote); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
}

// memoryBytes is what notes take of the runtime's budget.
func memoryBytes(notes ...[]Note) int {
	var all []agent.Note
	for _, list := range notes {
		for _, n := range list {
			all = append(all, agent.Note{ID: n.ID, Text: n.Text})
		}
	}
	return agent.MemoryBytes(all)
}

func (s pgMemory) Notes(ctx context.Context, member uuid.UUID) ([]Note, error) {
	rows, err := s.db.Query(ctx, selectKept, pgx.StrictNamedArgs{"member": member})
	if err != nil {
		return nil, fmt.Errorf("select memory notes: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanNote)
	if err != nil {
		return nil, fmt.Errorf("read memory notes: %w", err)
	}
	return out, nil
}

func (s pgMemory) UpdateNotes(ctx context.Context, member uuid.UUID, forget []string, add []Note, budget int,
	at time.Time,
) ([]Note, error) {
	var forgot []Note
	err := inTx(ctx, s.db, "update memory notes", func(tx pgx.Tx) error {
		var kept []Note
		b := &pgx.Batch{}
		postgres.QueueLock(b, "agent_memory", member)
		b.Queue(`UPDATE agent_memory_notes SET deleted_at = @at
WHERE member_id = @member AND id = ANY(@ids) AND deleted_at IS NULL
RETURNING id, body, created_at, deleted_at`, pgx.StrictNamedArgs{
			"member": member, "ids": forget, "at": at,
		}).Fn = collectNotes("forget memory notes", &forgot)
		b.Queue(selectKept, pgx.StrictNamedArgs{"member": member}).Fn = collectNotes("read memory notes", &kept)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return fmt.Errorf("forget memory notes: %w", err)
		}
		if need := memoryBytes(kept, add); need > budget {
			return &FullError{Need: need}
		}
		if len(add) == 0 {
			return nil
		}
		ids, bodies, times := make([]string, len(add)), make([]string, len(add)), make([]time.Time, len(add))
		for i, n := range add {
			ids[i], bodies[i], times[i] = n.ID, n.Text, n.CreatedAt
		}
		tag, err := tx.Exec(ctx, `INSERT INTO agent_memory_notes (member_id, id, body, created_at)
SELECT @member, n.id, n.body, n.created_at
FROM unnest(@ids::text[], @bodies::text[], @times::timestamptz[]) AS n (id, body, created_at)
ON CONFLICT DO NOTHING`, pgx.StrictNamedArgs{"member": member, "ids": ids, "bodies": bodies, "times": times})
		if err != nil {
			return fmt.Errorf("insert memory notes: %w", err)
		}
		if int(tag.RowsAffected()) != len(add) {
			return ErrTaken
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return forgot, nil
}

func (s pgMemory) ForgetNote(ctx context.Context, member uuid.UUID, id string, at time.Time) error {
	args := pgx.StrictNamedArgs{"member": member, "id": id, "at": at}
	tag, err := s.db.Exec(ctx, `UPDATE agent_memory_notes SET deleted_at = @at
WHERE member_id = @member AND id = @id AND deleted_at IS NULL`, args)
	if err != nil {
		return fmt.Errorf("forget memory note: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var found bool
	if err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_memory_notes WHERE member_id = @member AND id = @id)`,
		pgx.StrictNamedArgs{"member": member, "id": id}).Scan(&found); err != nil {
		return fmt.Errorf("find memory note: %w", err)
	}
	if !found {
		return ErrNotFound
	}
	return nil
}

func (s pgMemory) ForgetNotes(ctx context.Context, member uuid.UUID, at time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE agent_memory_notes SET deleted_at = @at WHERE member_id = @member AND deleted_at IS NULL`,
		pgx.StrictNamedArgs{"member": member, "at": at}); err != nil {
		return fmt.Errorf("forget memory notes: %w", err)
	}
	return nil
}

func (s pgMemory) RestoreNote(ctx context.Context, member uuid.UUID, id string, since time.Time, budget int) (Note, error) {
	var n Note
	err := inTx(ctx, s.db, "restore memory note", func(tx pgx.Tx) error {
		var kept []Note
		b := &pgx.Batch{}
		postgres.QueueLock(b, "agent_memory", member)
		b.Queue(selectKept, pgx.StrictNamedArgs{"member": member}).Fn = collectNotes("read memory notes", &kept)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return fmt.Errorf("read memory notes: %w", err)
		}
		rows, err := tx.Query(ctx, `SELECT id, body, created_at, deleted_at FROM agent_memory_notes
WHERE member_id = @member AND id = @id`, pgx.StrictNamedArgs{"member": member, "id": id})
		if err != nil {
			return fmt.Errorf("select memory note: %w", err)
		}
		n, err = pgx.CollectExactlyOneRow(rows, scanNote)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("read memory note: %w", err)
		case n.DeletedAt == nil:
			return nil
		case n.DeletedAt.Before(since):
			return ErrNotFound
		}
		if need := memoryBytes(kept, []Note{n}); need > budget {
			return &FullError{Need: need}
		}
		if _, err = tx.Exec(ctx, `UPDATE agent_memory_notes SET deleted_at = NULL WHERE member_id = @member AND id = @id`,
			pgx.StrictNamedArgs{"member": member, "id": id}); err != nil {
			return fmt.Errorf("restore memory note: %w", err)
		}
		n.DeletedAt = nil
		return nil
	})
	if err != nil {
		return Note{}, err
	}
	return n, nil
}

func (s pgMemory) PurgeNotes(ctx context.Context, before time.Time, limit int) (int, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM agent_memory_notes WHERE (member_id, id) IN (
    SELECT member_id, id FROM agent_memory_notes WHERE deleted_at < @before LIMIT @limit)`,
		pgx.StrictNamedArgs{"before": before, "limit": limit})
	if err != nil {
		return 0, fmt.Errorf("purge memory notes: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
