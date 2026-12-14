package repository_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/account/accounttest"
	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/catalog/catalogtest"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
	"github.com/shopnexus/server/internal/trust/domain"
	"github.com/shopnexus/server/internal/trust/repository"
)

func TestReports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewReports(db)
	reporter, seller := accounttest.New(t, db), accounttest.New(t, db)
	listing := catalogtest.Listing(t, db, seller)
	at := time.Now().UTC().Truncate(time.Microsecond)
	report := func(listing uuid.UUID, reason domain.Reason, note string, at time.Time) domain.Report {
		t.Helper()
		r, err := domain.NewReport(uuid.NewV7(), reporter, seller, listing, uuid.UUID{}, reason, note, at)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	first, added, err := s.Open(ctx, report(listing, domain.ReasonFake, "", at))
	if err != nil || !added || first.ListingID() != listing {
		t.Fatalf("open: %+v %v %v", first.State(), added, err)
	}
	again, added, err := s.Open(ctx, report(listing, domain.ReasonScam, "Đòi chuyển khoản trước", at.Add(time.Minute)))
	if err != nil || added || again.ID() != first.ID() || again.Reason() != domain.ReasonScam ||
		again.Note() != "Đòi chuyển khoản trước" || !again.CreatedAt().Equal(at) || !again.UpdatedAt().Equal(at.Add(time.Minute)) {
		t.Fatalf("again: %+v %v %v", again.State(), added, err)
	}
	// The account report is a target of its own.
	person, added, err := s.Open(ctx, report(uuid.UUID{}, domain.ReasonScam, "", at))
	if err != nil || !added || person.ID() == first.ID() || person.ListingID() != (uuid.UUID{}) {
		t.Fatalf("account: %+v %v %v", person.State(), added, err)
	}

	for range 2 {
		if err = s.Withdraw(ctx, first.ID(), at.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Get(ctx, first.ID())
	if err != nil || got.WithdrawnAt() == nil || !got.WithdrawnAt().Equal(at.Add(2*time.Minute)) {
		t.Fatalf("withdrawn: %+v %v", got.State(), err)
	}
	next, added, err := s.Open(ctx, report(listing, domain.ReasonFake, "", at))
	if err != nil || !added || next.ID() == first.ID() {
		t.Fatalf("after a withdrawal: %+v %v %v", next.State(), added, err)
	}
	if _, err = s.Get(ctx, uuid.NewV7()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

// Two reports of one listing at once leave one open row.
func TestReportsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewReports(db)
	reporter, seller := accounttest.New(t, db), accounttest.New(t, db)
	listing := catalogtest.Listing(t, db, seller)
	ids := make([]uuid.UUID, 2)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			r, err := domain.NewReport(uuid.NewV7(), reporter, seller, listing, uuid.UUID{}, domain.ReasonFake, "", time.Now())
			if err != nil {
				t.Error(err)
				return
			}
			got, _, err := s.Open(ctx, r)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = got.ID()
		})
	}
	wg.Wait()
	if ids[0] != ids[1] {
		t.Fatalf("two rows: %v", ids)
	}
}

// An account report keeps its conversation; reporting again replaces it,
// and leaving it out clears it.
func TestReportConversation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewReports(db)
	reporter, seller := accounttest.New(t, db), accounttest.New(t, db)
	lo, hi := min(reporter.String(), seller.String()), max(reporter.String(), seller.String())
	conversation := uuid.NewV7()
	if _, err := db.Exec(ctx, `INSERT INTO chat.conversations (id, account_a, account_b, kind, created_at) VALUES (@id, @a, @b, 'pair', now())`,
		pgx.StrictNamedArgs{"id": conversation, "a": lo, "b": hi}); err != nil {
		t.Fatal(err)
	}
	open := func(c uuid.UUID) domain.Report {
		t.Helper()
		r, err := domain.NewReport(uuid.NewV7(), reporter, seller, uuid.UUID{}, c, domain.ReasonScam, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := s.Open(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := open(conversation); got.ConversationID() != conversation {
		t.Fatalf("open: %+v", got.State())
	}
	again := open(conversation)
	if got, _ := s.Get(ctx, again.ID()); got.ConversationID() != conversation {
		t.Fatalf("get: %+v", got.State())
	}
	if got := open(uuid.UUID{}); got.ConversationID() != (uuid.UUID{}) {
		t.Fatalf("again without one: %+v", got.State())
	}
}

// WithdrawAll withdraws a reporter's unresolved reports with blank notes,
// keeps an earlier withdrawal's time and leaves a resolved report alone.
func TestWithdrawAll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s, cases := repository.NewReports(db), repository.NewCases(db)
	reporter, seller, other := accounttest.New(t, db), accounttest.New(t, db), accounttest.New(t, db)
	at := time.Now().UTC().Truncate(time.Microsecond)
	open := func(account, listing uuid.UUID, note string) domain.Report {
		t.Helper()
		r, err := domain.NewReport(uuid.NewV7(), reporter, account, listing, uuid.UUID{}, domain.ReasonScam, note, at)
		if err != nil {
			t.Fatal(err)
		}
		if r, _, err = s.Open(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	resolved := open(other, uuid.UUID{}, "Giả mạo")
	lan := member(t, db, "Lan")
	if err := cases.Resolve(ctx, other, repository.Resolution{ID: uuid.NewV7(), Outcome: domain.OutcomeDismissed, MemberID: lan, At: at}, audit.Entry{
		Actor: audit.Actor{Kind: audit.ActorMember, MemberID: lan}, Action: audit.ReportDismiss, Target: audit.Account(other), At: at,
	}); err != nil {
		t.Fatal(err)
	}
	listed := open(seller, catalogtest.Listing(t, db, seller), "Đòi cọc")
	earlier := open(seller, uuid.UUID{}, "Hàng giả")
	if err := s.Withdraw(ctx, earlier.ID(), at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.WithdrawAll(ctx, reporter, at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[uuid.UUID]time.Time{listed.ID(): at.Add(time.Hour), earlier.ID(): at.Add(time.Minute)} {
		got, err := s.Get(ctx, id)
		if err != nil || got.WithdrawnAt() == nil || !got.WithdrawnAt().Equal(want) || got.Note() != "" {
			t.Errorf("%v: %+v %v", id, got.State(), err)
		}
	}
	if got, err := s.Get(ctx, resolved.ID()); err != nil || got.Status() != domain.ReportResolved || got.Note() != "Giả mạo" {
		t.Errorf("resolved: %+v %v", got.State(), err)
	}
}

// A report or a helpful mark that reaches the store after Erase finds the
// tombstone and writes nothing.
func TestDeletedAccountWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	reports, reviews := repository.NewReports(db), repository.NewReviews(db)
	seller, buyer, gone := accounttest.New(t, db), accounttest.New(t, db), accounttest.New(t, db)
	o, l := order(t, db, buyer, seller)
	rv := review(t, reviews, o, seller, buyer, l, 5)
	if _, err := db.Exec(ctx, `UPDATE account.accounts
SET status = 'deleted', deleted_at = now(), display_name = NULL, bio = NULL, avatar_key = NULL WHERE id = @id`,
		pgx.StrictNamedArgs{"id": gone}); err != nil {
		t.Fatal(err)
	}
	r, err := domain.NewReport(uuid.NewV7(), gone, seller, uuid.UUID{}, uuid.UUID{}, domain.ReasonScam, "Đòi cọc", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = reports.Open(ctx, r); !errors.Is(err, accountdomain.ErrSessionRevoked) {
		t.Errorf("report: %v", err)
	}
	if err = reviews.MarkHelpful(ctx, rv.ID(), gone); !errors.Is(err, accountdomain.ErrSessionRevoked) {
		t.Errorf("mark: %v", err)
	}
	var n int
	if err = db.QueryRow(ctx, `SELECT (SELECT count(*) FROM trust.reports WHERE reporter_id = @id) + (SELECT count(*) FROM trust.review_helpful WHERE account_id = @id)`,
		pgx.StrictNamedArgs{"id": gone}).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows: %d %v", n, err)
	}
}
