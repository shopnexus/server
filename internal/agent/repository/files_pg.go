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

type pgFiles struct{ db *pgxpool.Pool }

// NewFiles keeps the files members attach to messages on db.
func NewFiles(db *pgxpool.Pool) Files { return pgFiles{db: db} }

const fileColumns = `id, member_id, conversation_id, name, content_type, size, sha256, object_key, created_at, sent_at, turn_id,
    coalesce(call_id, '') AS call_id`

func scanFile(row pgx.CollectableRow) (File, error) {
	var f File
	err := row.Scan(&f.ID, &f.MemberID, &f.ConversationID, &f.Name, &f.ContentType, &f.Size, &f.SHA256, &f.ObjectKey,
		&f.CreatedAt, &f.SentAt, &f.TurnID, &f.CallID)
	return f, scanned(err)
}

func (s pgFiles) AddFile(ctx context.Context, f File) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO agent_files (id, member_id, name, content_type, size, sha256, object_key, created_at)
VALUES (@id, @member, @name, @type, @size, @sha256, @key, @at)`, pgx.StrictNamedArgs{
		"id": f.ID, "member": f.MemberID, "name": f.Name, "type": f.ContentType, "size": f.Size, "sha256": f.SHA256,
		"key": f.ObjectKey, "at": f.CreatedAt,
	}); err != nil {
		return fmt.Errorf("insert agent file: %w", err)
	}
	return nil
}

func (s pgFiles) AddResultFile(ctx context.Context, f File) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO agent_files (id, member_id, conversation_id, name, content_type, size, sha256,
    object_key, created_at, sent_at)
VALUES (@id, @member, @conversation, @name, @type, @size, @digest, @key, @at, @at) ON CONFLICT (id) DO NOTHING`,
		pgx.StrictNamedArgs{
			"id": f.ID, "member": f.MemberID, "conversation": f.ConversationID, "name": f.Name, "type": f.ContentType,
			"size": f.Size, "digest": f.SHA256, "key": f.ObjectKey, "at": f.CreatedAt,
		}); err != nil {
		return fmt.Errorf("insert a result's agent file: %w", err)
	}
	return nil
}

func (s pgFiles) File(ctx context.Context, id uuid.UUID) (File, error) {
	rows, err := s.db.Query(ctx, `SELECT `+fileColumns+` FROM agent_files WHERE id = @id`, pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return File{}, fmt.Errorf("read agent file: %w", err)
	}
	f, err := pgx.CollectExactlyOneRow(rows, scanFile)
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, ErrNotFound
	}
	if err != nil {
		return File{}, fmt.Errorf("read agent file: %w", err)
	}
	return f, nil
}

func (s pgFiles) ClaimFiles(ctx context.Context, member, conversation uuid.UUID, ids []uuid.UUID, at time.Time) ([]File, error) {
	var out []File
	err := inTx(ctx, s.db, "claim agent files", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE agent_files SET conversation_id = @conversation, sent_at = @at
WHERE id = ANY(@ids) AND member_id = @member AND sent_at IS NULL
RETURNING `+fileColumns, pgx.StrictNamedArgs{"conversation": conversation, "at": at, "ids": ids, "member": member})
		if err != nil {
			return fmt.Errorf("update agent files: %w", err)
		}
		got, err := pgx.CollectRows(rows, scanFile)
		if err != nil {
			return fmt.Errorf("update agent files: %w", err)
		}
		if len(got) != len(ids) {
			return ErrNotFound // rolls back the ones claimed
		}
		byID := make(map[uuid.UUID]File, len(got))
		for i := range got {
			byID[got[i].ID] = got[i]
		}
		out = make([]File, 0, len(ids))
		for _, id := range ids {
			out = append(out, byID[id])
		}
		return nil
	})
	if errors.Is(err, ErrNotFound) {
		return nil, ErrNotFound
	}
	return out, err
}

func (s pgFiles) ReleaseFiles(ctx context.Context, ids []uuid.UUID) error {
	if _, err := s.db.Exec(ctx, `UPDATE agent_files SET conversation_id = NULL, sent_at = NULL WHERE id = ANY(@ids)`,
		pgx.StrictNamedArgs{"ids": ids}); err != nil {
		return fmt.Errorf("release agent files: %w", err)
	}
	return nil
}

func (s pgFiles) DeleteUnsentFile(ctx context.Context, member, id uuid.UUID) (File, error) {
	var out File
	err := inTx(ctx, s.db, "delete agent file", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+fileColumns+` FROM agent_files WHERE id = @id AND member_id = @member FOR UPDATE`,
			pgx.StrictNamedArgs{"id": id, "member": member})
		if err != nil {
			return fmt.Errorf("lock agent file: %w", err)
		}
		f, err := pgx.CollectExactlyOneRow(rows, scanFile)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("lock agent file: %w", err)
		case f.SentAt != nil:
			return ErrSent
		}
		if _, err = tx.Exec(ctx, `DELETE FROM agent_files WHERE id = @id`, pgx.StrictNamedArgs{"id": id}); err != nil {
			return fmt.Errorf("delete agent file: %w", err)
		}
		out = f
		return nil
	})
	switch {
	case errors.Is(err, ErrNotFound):
		return File{}, ErrNotFound
	case errors.Is(err, ErrSent):
		return File{}, ErrSent
	}
	return out, err
}

func (s pgFiles) DeleteLooseFiles(ctx context.Context, before time.Time, limit int) ([]string, error) {
	rows, err := s.db.Query(ctx, `DELETE FROM agent_files WHERE id IN (
    SELECT id FROM agent_files WHERE conversation_id IS NULL AND (sent_at IS NOT NULL OR created_at < @before)
    LIMIT @limit FOR UPDATE SKIP LOCKED)
RETURNING object_key`, pgx.StrictNamedArgs{"before": before, "limit": limit})
	if err != nil {
		return nil, fmt.Errorf("delete loose agent files: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("delete loose agent files: %w", err)
	}
	return keys, nil
}

func (s pgFiles) AddSentFile(ctx context.Context, f File) (File, error) {
	// The no-op update locks and returns the row a concurrent run of the
	// call committed, which DO NOTHING would hide.
	rows, err := s.db.Query(ctx, `INSERT INTO agent_files (id, member_id, conversation_id, name, content_type, size, sha256,
    object_key, created_at, sent_at, turn_id, call_id)
VALUES (@id, @member, @conversation, @name, @type, @size, @sha256, @key, @at, @at, @turn, @call)
ON CONFLICT (turn_id, call_id) DO UPDATE SET call_id = excluded.call_id
RETURNING `+fileColumns, pgx.StrictNamedArgs{
		"id": f.ID, "member": f.MemberID, "conversation": f.ConversationID, "name": f.Name, "type": f.ContentType,
		"size": f.Size, "sha256": f.SHA256, "key": f.ObjectKey, "at": f.CreatedAt, "turn": f.TurnID, "call": f.CallID,
	})
	if err != nil {
		return File{}, fmt.Errorf("insert a sent agent file: %w", err)
	}
	got, err := pgx.CollectExactlyOneRow(rows, scanFile)
	if err != nil {
		return File{}, fmt.Errorf("insert a sent agent file: %w", err)
	}
	return got, nil
}

func (s pgFiles) SentFile(ctx context.Context, turn uuid.UUID, call string) (File, error) {
	rows, err := s.db.Query(ctx, `SELECT `+fileColumns+` FROM agent_files WHERE turn_id = @turn AND call_id = @call`,
		pgx.StrictNamedArgs{"turn": turn, "call": call})
	if err != nil {
		return File{}, fmt.Errorf("read a sent agent file: %w", err)
	}
	got, err := pgx.CollectExactlyOneRow(rows, scanFile)
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, ErrNotFound
	}
	if err != nil {
		return File{}, fmt.Errorf("read a sent agent file: %w", err)
	}
	return got, nil
}

func (s pgFiles) SentFiles(ctx context.Context, conversation uuid.UUID, turn *uuid.UUID) ([]File, error) {
	rows, err := s.db.Query(ctx, `SELECT `+fileColumns+` FROM agent_files
WHERE conversation_id = @conversation AND turn_id IS NOT NULL AND (@turn::uuid IS NULL OR turn_id = @turn)
ORDER BY created_at, id`, pgx.StrictNamedArgs{"conversation": conversation, "turn": turn})
	if err != nil {
		return nil, fmt.Errorf("read sent agent files: %w", err)
	}
	files, err := pgx.CollectRows(rows, scanFile)
	if err != nil {
		return nil, fmt.Errorf("read sent agent files: %w", err)
	}
	return files, nil
}
