package service_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/api"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/agent/service"
	consolesvc "github.com/shopnexus/server/internal/console/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A change only an admin may make, which an admin's turn asked for, is
// refused to a moderator who approves it: nothing runs and it stays
// pending. The spec has no such change yet, so the test marks one.
// UC-MOD-08 E8.
func TestApproveNeedsTheApproversRole(t *testing.T) {
	t.Parallel()
	ctx, db, admin := context.Background(), pgtest.New(t), uuid.NewV7()
	if _, err := db.Exec(ctx, `
INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
                           credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@id, @email, 'Minh', 'admin', 'active', 'x', false, 1, 0, @at, @at, @id)`,
		pgx.StrictNamedArgs{"id": admin, "email": admin.String() + "@console.test", "at": settingsNow}); err != nil {
		t.Fatal(err)
	}
	seedRuns(t, db, admin)
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	doc.Paths.Value("/v1/console/accounts/{id}/suspend").Post.Extensions["x-role"] = domain.RoleAdmin
	ops, err := domain.NewCatalog(doc)
	if err != nil {
		t.Fatal(err)
	}
	s := service.New(service.Deps{
		Conversations: repository.NewConversations(db, slog.New(slog.DiscardHandler)), Ops: ops,
		Console: members{list: []consolesvc.MemberView{{ID: admin, Role: "admin"}, {ID: moderator, Role: "moderator"}}},
		Now:     func() time.Time { return settingsNow },
	})

	var turn, conversation uuid.UUID
	if err = db.QueryRow(ctx, `SELECT id, conversation_id FROM agent_turns WHERE member_id = @admin`,
		pgx.StrictNamedArgs{"admin": admin}).Scan(&turn, &conversation); err != nil {
		t.Fatal(err)
	}
	op, _ := ops.Named("suspendAccount")
	held, err := s.Hold(ctx, authn.Turn{ID: turn, ConversationID: conversation, MemberID: admin, Role: "admin"}, op,
		service.Request{ID: uuid.NewV7(), Method: "POST", Path: "/v1/console/accounts/" + uuid.NewV7().String() + "/suspend"})
	if err != nil {
		t.Fatal(err)
	}
	lan := authn.ConsoleMember{MemberID: moderator, Role: "moderator"}
	ran := false
	_, err = s.Approve(ctx, lan, held.ID, func(service.Request) (int, []byte, error) {
		ran = true
		return 200, nil, nil
	})
	if !errors.Is(err, domain.ErrApprovalForbidden) || ran {
		t.Fatalf("a moderator approved an admin's change: %v, ran %v", err, ran)
	}
	list, err := s.Approvals(ctx, lan, nil, service.ApprovalQuery{ConversationID: &conversation})
	if err != nil || len(list) != 1 || list[0].Status != domain.ApprovalPending {
		t.Fatalf("the refused approval: %+v %v", list, err)
	}
}
