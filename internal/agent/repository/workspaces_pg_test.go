package repository_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A conversation keeps its newest versions; the sweep deletes those of a
// conversation gone or idle, and leaves an active one's.
func TestWorkspacesKeepAndSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	member := uuid.NewV7()
	if _, err := db.Exec(ctx, `
INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
                           credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@id, @email, 'Lan', 'moderator', 'active', 'x', false, 1, 0, @at, @at, @id)`,
		pgx.StrictNamedArgs{"id": member, "email": member.String() + "@console.test", "at": now}); err != nil {
		t.Fatal(err)
	}
	conversation := func() uuid.UUID {
		id := uuid.NewV7()
		if _, err := db.Exec(ctx, `INSERT INTO agent_conversations (id, member_id, created_at, updated_at, last_activity_at)
VALUES (@id, @member, @at, @at, @at)`, pgx.StrictNamedArgs{"id": id, "member": member, "at": now}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	s := repository.NewWorkspaces(db)
	save := func(c uuid.UUID, at time.Time) (repository.Workspace, []string) {
		w := repository.Workspace{Version: uuid.NewV7(), ConversationID: &c, Bytes: 10, SavedAt: at}
		w.ObjectKey = "agent/workspaces/" + c.String() + "/" + w.Version.String()
		old, err := s.AddWorkspace(ctx, w, 2)
		if err != nil {
			t.Fatal(err)
		}
		return w, old
	}
	active, idle, gone := conversation(), conversation(), conversation()
	if _, err := s.LatestWorkspace(ctx, active); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("a conversation with no workspace: %v", err)
	}
	first, _ := save(active, now.Add(-3*time.Hour))
	second, _ := save(active, now.Add(-2*time.Hour))
	third, old := save(active, now.Add(-time.Hour))
	if !slices.Equal(old, []string{first.ObjectKey}) {
		t.Fatalf("the third save deleted %v, want the first", old)
	}
	if latest, err := s.LatestWorkspace(ctx, active); err != nil || latest.Version != third.Version {
		t.Fatalf("latest %v %v, want %v", latest.Version, err, third.Version)
	}
	idleOne, _ := save(idle, now.Add(-40*24*time.Hour))
	goneOne, _ := save(gone, now)
	if _, err := db.Exec(ctx, `DELETE FROM agent_conversations WHERE id = @id`, pgx.StrictNamedArgs{"id": gone}); err != nil {
		t.Fatal(err)
	}
	keys, err := s.DeleteLooseWorkspaces(ctx, now.Add(-30*24*time.Hour), 10)
	slices.Sort(keys)
	want := []string{idleOne.ObjectKey, goneOne.ObjectKey}
	slices.Sort(want)
	if err != nil || !slices.Equal(keys, want) {
		t.Fatalf("swept %v %v, want %v", keys, err, want)
	}
	if latest, err := s.LatestWorkspace(ctx, active); err != nil || latest.Version != third.Version || second.Version == third.Version {
		t.Fatalf("the active conversation's workspace after the sweep: %v %v", latest.Version, err)
	}
}
