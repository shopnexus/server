package domain_test

import (
	"testing"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/boost/domain"
)

func TestTermRuns(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	plus, ok := domain.PlanOf("plus")
	if !ok {
		t.Fatal("no plus")
	}
	term := domain.NewTerm(uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), plus, uuid.NewV7(), at)
	if term.Runs(at) || term.Paid(at) || term.Left() != 4 {
		t.Fatal("runs before it is paid")
	}
	renewal := at.Add(10 * domain.Every)
	if !term.Start(renewal) || term.Start(at) {
		t.Fatal("started twice")
	}
	if term.Runs(at) || !term.Paid(at) || !term.Runs(renewal) || term.Runs(renewal.Add(30*domain.Every)) {
		t.Fatalf("runs %+v", term.State())
	}

	closed := domain.NewTerm(uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), plus, uuid.NewV7(), at)
	if closed.Close(domain.StatusEnded, at) || !closed.Close(domain.StatusExpired, at) || closed.Close(domain.StatusFailed, at) {
		t.Fatal("closed")
	}
	// Paid money still buys the plan after the payment expired.
	if !closed.Start(at) || closed.State().ClosedAt != nil {
		t.Fatalf("late payment %+v", closed.State())
	}
}

func TestCreditBoostRunsAtOnce(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	term := uuid.NewV7()
	b := domain.NewCreditBoost(uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), domain.PackageOf(3, 15_000), term, at, &at)
	st := b.State()
	if b.Status() != domain.StatusActive || b.TermID() != term || st.Price != 0 || st.Bumps != 1 || !st.EndsAt.Equal(at.Add(3*domain.Every)) {
		t.Fatalf("credit boost %+v", st)
	}
}
