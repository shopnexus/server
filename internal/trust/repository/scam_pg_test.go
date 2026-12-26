package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/account/accounttest"
	chatdomain "github.com/shopnexus/server/internal/chat/domain"
	chatrepo "github.com/shopnexus/server/internal/chat/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
	"github.com/shopnexus/server/internal/trust/domain"
	"github.com/shopnexus/server/internal/trust/repository"
)

// conversation opens the conversation of two new accounts.
func conversation(t *testing.T, db *pgxpool.Pool) (c chatdomain.Conversation) {
	t.Helper()
	c, err := chatrepo.NewChats(db).OpenPair(context.Background(),
		chatdomain.NewConversation(uuid.NewV7(), accounttest.New(t, db), accounttest.New(t, db), time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// raised saves account's warning with codes and returns it.
func raised(t *testing.T, s repository.ScamWarnings, c chatdomain.Conversation, account uuid.UUID, at time.Time, codes ...domain.Code) domain.Warning {
	t.Helper()
	w := domain.NewWarning(c.ID, account)
	w.Raise(codes, nil, at, nil)
	if err := s.Raise(context.Background(), repository.WarningWrite{Warning: &w, WriteID: uuid.NewV7()}); err != nil {
		t.Fatal(err)
	}
	return w
}

func updates(t *testing.T, db *pgxpool.Pool, account uuid.UUID) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM platform.account_updates WHERE account_id = @a AND kind = 'scam_warning'`,
		pgx.StrictNamedArgs{"a": account}).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestScamWarnings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewScamWarnings(db)
	c := conversation(t, db)
	at := time.Now().UTC().Truncate(time.Microsecond)

	w := raised(t, s, c, c.AccountB, at, domain.CodePrepayment)
	got, err := s.Get(ctx, c.ID, c.AccountB)
	if err != nil || got.AccountID() != c.AccountB || len(got.Signals()) != 1 || got.Signals()[0].Code != domain.CodePrepayment ||
		!got.Signals()[0].FirstSeenAt.Equal(at) || got.WriteID() != w.WriteID() {
		t.Fatalf("get: %+v %v", got.State(), err)
	}
	if updates(t, db, c.AccountB) != 1 || updates(t, db, c.AccountA) != 0 {
		t.Fatal("only the warned member hears of it")
	}
	if _, err = s.Get(ctx, c.ID, c.AccountA); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("the suspect has none: %v", err)
	}
	many, err := s.Of(ctx, c.AccountB, []uuid.UUID{c.ID, uuid.NewV7()})
	if mw := many[c.ID]; err != nil || len(many) != 1 || mw.AccountID() != c.AccountB {
		t.Fatalf("of: %v %v", many, err)
	}

	if _, err = s.Dismiss(ctx, c.ID, c.AccountB, at.Add(time.Minute), uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Get(ctx, c.ID, c.AccountB); !again.Dismissed() || updates(t, db, c.AccountB) != 2 {
		t.Fatalf("dismissed: %+v", again.State())
	}
}

// A write over a stale write ID is ErrConflict and changes nothing.
func TestScamWarningsConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewScamWarnings(db)
	c := conversation(t, db)
	at := time.Now().UTC().Truncate(time.Microsecond)
	w := domain.NewWarning(c.ID, c.AccountB)
	w.Raise([]domain.Code{domain.CodePrepayment}, nil, at, nil)
	replay, first := w, uuid.NewV7()
	// A retry of the same write finds its own write ID.
	for _, again := range []*domain.Warning{&w, &replay} {
		if err := s.Raise(ctx, repository.WarningWrite{Warning: again, WriteID: first}); err != nil {
			t.Fatal(err)
		}
	}
	stale, _ := s.Get(ctx, c.ID, c.AccountB)
	if _, err := s.Dismiss(ctx, c.ID, c.AccountB, at.Add(time.Minute), uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	stale.Raise([]domain.Code{domain.CodeSensitive}, nil, at.Add(2*time.Minute), nil)
	err := s.Raise(ctx, repository.WarningWrite{Warning: &stale, WriteID: uuid.NewV7()})
	if !errors.Is(err, repository.ErrConflict) {
		t.Fatalf("a stale write: %v", err)
	}
	if got, _ := s.Get(ctx, c.ID, c.AccountB); len(got.Signals()) != 1 {
		t.Fatalf("the conflict wrote %+v", got.Signals())
	}
	// A new warning where a row exists is a conflict too.
	dup := domain.NewWarning(c.ID, c.AccountB)
	dup.Raise([]domain.Code{domain.CodeImpersonation}, nil, at, nil)
	err = s.Raise(ctx, repository.WarningWrite{Warning: &dup, WriteID: uuid.NewV7()})
	if !errors.Is(err, repository.ErrConflict) {
		t.Fatalf("duplicate insert: %v", err)
	}
}

// Deleting an account deletes its own warnings; those about it stay.
func TestScamWarningsDeleteAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewScamWarnings(db)
	c := conversation(t, db)
	at := time.Now().UTC().Truncate(time.Microsecond)
	raised(t, s, c, c.AccountB, at, domain.CodePrepayment)
	raised(t, s, c, c.AccountA, at, domain.CodeFakeProof)
	for range 2 {
		if err := s.DeleteAccount(ctx, c.AccountA); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Get(ctx, c.ID, c.AccountA); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("A's own warning: %v", err)
	}
	if _, err := s.Get(ctx, c.ID, c.AccountB); err != nil {
		t.Fatalf("B's warning about A: %v", err)
	}
}

// Dismiss locks the row, so it never loses a race: it dismisses once,
// changes nothing again, and finds nothing for a member without a warning.
func TestScamWarningsDismiss(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewScamWarnings(db)
	c := conversation(t, db)
	at := time.Now().UTC().Truncate(time.Microsecond)
	raised(t, s, c, c.AccountB, at, domain.CodePrepayment)
	if changed, err := s.Dismiss(ctx, c.ID, c.AccountB, at.Add(time.Minute), uuid.NewV7()); err != nil || !changed {
		t.Fatalf("dismiss: %v %v", changed, err)
	}
	if changed, err := s.Dismiss(ctx, c.ID, c.AccountB, at.Add(2*time.Minute), uuid.NewV7()); err != nil || changed {
		t.Fatalf("again: %v %v", changed, err)
	}
	if got, _ := s.Get(ctx, c.ID, c.AccountB); !got.Dismissed() || !got.DismissedAt().Equal(at.Add(time.Minute)) || updates(t, db, c.AccountB) != 2 {
		t.Fatalf("%+v, %d updates", got.State(), updates(t, db, c.AccountB))
	}
	if changed, err := s.Dismiss(ctx, c.ID, c.AccountA, at, uuid.NewV7()); err != nil || changed {
		t.Fatalf("no warning: %v %v", changed, err)
	}
}
