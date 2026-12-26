package repository_test

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/account/accounttest"
	chatdomain "github.com/shopnexus/server/internal/chat/domain"
	chatrepo "github.com/shopnexus/server/internal/chat/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
	"github.com/shopnexus/server/internal/trust/domain"
	"github.com/shopnexus/server/internal/trust/repository"
)

// A number is known by the other accounts that sent it, and by a scam case
// staff acted on, until the case is reopened. The one who repeats what the
// other wrote does not own it.
func TestScamMarks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	marks, reports, cases := repository.NewScamMarks(db), repository.NewReports(db), repository.NewCases(db)
	hash := domain.Contact{Kind: domain.MarkBank, Value: "0071000123456"}.Hash([]byte("key"))
	now := time.Now().UTC().Truncate(time.Microsecond)
	send := func(account uuid.UUID, c chatdomain.Conversation, at time.Time) (reported bool, others int) {
		t.Helper()
		m := domain.Mark{Hash: hash, Kind: domain.MarkBank, AccountID: account, ConversationID: c.ID, SeenAt: at}
		own, err := marks.Save(ctx, []domain.Mark{m, m}, now.Add(-domain.MarkRetention))
		if err != nil {
			t.Fatal(err)
		}
		reported, others, err = marks.Known(ctx, account, own)
		if err != nil {
			t.Fatal(err)
		}
		return reported, others
	}
	scam, next := conversation(t, db), conversation(t, db)
	if reported, others := send(scam.AccountA, scam, now); reported || others != 0 {
		t.Fatalf("first sent: %v %d", reported, others)
	}
	if reported, others := send(next.AccountA, next, now); reported || others != 1 {
		t.Fatalf("sent by another: %v %d", reported, others)
	}
	// The victim repeats the number: it stays the scammer's.
	if reported, others := send(scam.AccountB, scam, now); reported || others != 0 {
		t.Fatalf("repeated: %v %d", reported, others)
	}
	// The same account in another conversation is no other account.
	again, err := chatrepo.NewChats(db).OpenPair(ctx, chatdomain.NewConversation(uuid.NewV7(), next.AccountA, accounttest.New(t, db), now))
	if err != nil {
		t.Fatal(err)
	}
	if _, others := send(next.AccountA, again, now); others != 1 {
		t.Fatalf("the same account twice: %d", others)
	}

	r, err := domain.NewReport(uuid.NewV7(), scam.AccountB, scam.AccountA, uuid.UUID{}, uuid.UUID{}, domain.ReasonScam, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = reports.Open(ctx, r); err != nil {
		t.Fatal(err)
	}
	if reported, _ := send(next.AccountA, next, now); reported {
		t.Fatal("an open report is no verdict")
	}
	lan := member(t, db, "Minh")
	by := audit.Actor{MemberID: lan, Kind: audit.ActorMember}
	if err = cases.Resolve(ctx, scam.AccountA, repository.Resolution{ID: uuid.NewV7(), Outcome: domain.OutcomeActioned, MemberID: lan, At: now},
		audit.Entry{Actor: by, Action: audit.ReportResolve, Target: audit.Account(scam.AccountA), At: now}); err != nil {
		t.Fatal(err)
	}
	if reported, _ := send(next.AccountA, next, now); !reported {
		t.Fatal("staff acted on the scam")
	}
	if reported, _ := send(scam.AccountA, scam, now); reported {
		t.Fatal("an account's own case is no news about its number")
	}
	if err = cases.Reopen(ctx, scam.AccountA, now, audit.Entry{Actor: by, Action: audit.ReportReopen, Target: audit.Account(scam.AccountA), At: now}); err != nil {
		t.Fatal(err)
	}
	if reported, _ := send(next.AccountA, next, now); reported {
		t.Fatal("a reopened case still counts")
	}

	// A save prunes the marks past retention.
	if _, err = db.Exec(ctx, `UPDATE trust.scam_marks SET seen_at = @at WHERE account_id = @a`,
		pgx.StrictNamedArgs{"at": now.Add(-domain.MarkRetention - time.Hour), "a": scam.AccountA}); err != nil {
		t.Fatal(err)
	}
	send(next.AccountA, next, now)
	if _, others := send(next.AccountA, next, now); others != 0 {
		t.Fatalf("after the prune: %d", others)
	}
}
