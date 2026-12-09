package repository_test

import (
	"context"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A call sends its file once: a second run of the call keeps the row
// the first stored. The conversation lists what its turns sent, and a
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
	second := file("call-2")
	if _, err := s.AddSentFile(ctx, second); err != nil {
		t.Fatal(err)
	}
	if sent, err := s.SentFiles(ctx, conversation, nil); err != nil || len(sent) != 2 || sent[0].ID != first.ID || sent[1].ID != second.ID {
		t.Fatalf("the conversation's files %+v %v", sent, err)
	}
	other := uuid.NewV7()
	if sent, err := s.SentFiles(ctx, conversation, &other); err != nil || len(sent) != 0 {
		t.Fatalf("another turn's files %+v %v", sent, err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM agent_conversations WHERE id = @c`, pgx.StrictNamedArgs{"c": conversation}); err != nil {
		t.Fatal(err)
	}
	if keys, err := s.DeleteLooseFiles(ctx, now, 10); err != nil || len(keys) != 2 {
		t.Fatalf("swept %v %v", keys, err)
	}
}
