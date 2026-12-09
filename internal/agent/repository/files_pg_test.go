package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A call sends its file once: a second run of the call, also one racing
// the first, keeps the row the first stored. The conversation lists what its turns sent, and a
// deleted conversation leaves the files to the sweep.
func TestSentFilesOncePerCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	member, conversation, turn := uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
	for _, q := range []struct {
		sql  string
		args pgx.StrictNamedArgs
	}{
		{
			`INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
    credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Lan', 'moderator', 'active', 'x', false, 1, 0, @at, @at, @m)`,
			pgx.StrictNamedArgs{"m": member, "email": member.String() + "@console.test", "at": now},
		},
		{
			`INSERT INTO agent_conversations (id, member_id, created_at, updated_at, last_activity_at) VALUES (@c, @m, @at, @at, @at)`,
			pgx.StrictNamedArgs{"c": conversation, "m": member, "at": now},
		},
		{
			`INSERT INTO agent_turns (id, conversation_id, member_id, agent_id, agent_name, model, capabilities, member_role, status,
    started_at, run_started_at, deadline_at)
VALUES (@t, @c, @m, uuidv7(), 'Console assistant', 'm', '{}', 'moderator', 'succeeded', @at, @at, @at)`,
			pgx.StrictNamedArgs{"t": turn, "c": conversation, "m": member, "at": now},
		},
	} {
		if _, err := db.Exec(ctx, q.sql, q.args); err != nil {
			t.Fatal(err)
		}
	}
	s := repository.NewFiles(db)
	file := func(call string) repository.File {
		id := uuid.NewV7()
		return repository.File{
			ID: id, MemberID: member, ConversationID: &conversation, Name: "report.csv", ContentType: "text/csv", Size: 3,
			SHA256: make([]byte, 32), ObjectKey: "agent-files/" + id.String(), CreatedAt: now, TurnID: &turn, CallID: call,
		}
	}
	first := file("call-1")
	if got, err := s.AddSentFile(ctx, first); err != nil || got.ID != first.ID || got.SentAt == nil || got.CallID != "call-1" {
		t.Fatalf("the first send %+v %v", got, err)
	}
	if got, err := s.AddSentFile(ctx, file("call-1")); err != nil || got.ID != first.ID {
		t.Fatalf("the call run again %+v %v, want %v", got, err, first.ID)
	}
	if got, err := s.SentFile(ctx, turn, "call-1"); err != nil || got.ID != first.ID {
		t.Fatalf("the call's file %+v %v, want %v", got, err, first.ID)
	}
	if _, err := s.SentFile(ctx, turn, "call-2"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("a call that sent nothing: %v, want ErrNotFound", err)
	}
	second := file("call-2")
	if _, err := s.AddSentFile(ctx, second); err != nil {
		t.Fatal(err)
	}

	// A run racing another's uncommitted insert waits, then returns that row.
	racer := file("call-3")
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `INSERT INTO agent_files (id, member_id, conversation_id, name, content_type, size, sha256,
    object_key, created_at, sent_at, turn_id, call_id)
VALUES (@id, @m, @c, 'report.csv', 'text/csv', 3, @sha, @key, @at, @at, @t, 'call-3')`, pgx.StrictNamedArgs{
		"id": racer.ID, "m": member, "c": conversation, "sha": racer.SHA256, "key": racer.ObjectKey, "at": now, "t": turn,
	}); err != nil {
		t.Fatal(err)
	}
	raced := make(chan repository.File, 1)
	go func() {
		got, addErr := s.AddSentFile(ctx, file("call-3"))
		if addErr != nil {
			t.Error(addErr)
		}
		raced <- got
	}()
	waitForLock(ctx, t, db)
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-raced; got.ID != racer.ID {
		t.Fatalf("the racing run got %+v, want %v", got, racer.ID)
	}
	if sent, err := s.SentFiles(ctx, conversation, nil); err != nil || len(sent) != 3 || sent[0].ID != first.ID || sent[1].ID != second.ID {
		t.Fatalf("the conversation's files %+v %v", sent, err)
	}
	other := uuid.NewV7()
	if sent, err := s.SentFiles(ctx, conversation, &other); err != nil || len(sent) != 0 {
		t.Fatalf("another turn's files %+v %v", sent, err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM agent_conversations WHERE id = @c`, pgx.StrictNamedArgs{"c": conversation}); err != nil {
		t.Fatal(err)
	}
	if keys, err := s.DeleteLooseFiles(ctx, now, 10); err != nil || len(keys) != 3 {
		t.Fatalf("swept %v %v", keys, err)
	}
}

// waitForLock returns once a query of the test's database waits on a lock.
func waitForLock(ctx context.Context, t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
	}
	t.Fatal("no query waited on the lock")
}
