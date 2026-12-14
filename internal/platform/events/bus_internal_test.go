package events

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
	"github.com/shopnexus/server/internal/platform/restatex/restatetest"
	"github.com/shopnexus/server/internal/platform/testenv"
)

// A round that sent an event and died before marking it sends it again
// under the same key, and the subscriber still runs once.
func TestResendAfterACrashDeliversOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	p := restatetest.Prefix()
	c := NewInbox(p, "Counter")
	in := restatetest.Ingress(t)
	bus := NewBus(db, in, p, time.Now, slog.New(slog.DiscardHandler))
	bus.Subscribe(AccountUpdated, c.ServiceName(), "Handle")
	restatetest.Start(t, bus.Definition(), restate.Reflect(c))
	e := Event{ID: uuid.NewV7(), Kind: AccountUpdated, SubjectID: uuid.NewV7(), Payload: map[string]any{}, OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { b := &pgx.Batch{}; Queue(b, e); return tx.SendBatch(ctx, b).Close() }); err != nil {
		t.Fatal(err)
	}
	if _, err := ingress.ServiceSend[Event](in, bus.service(), deliverHandler).
		Send(ctx, e, restate.WithIdempotencyKey(e.ID.String())); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	testenv.Eventually(t, 10*time.Second, func() error {
		if c.Count(e.ID) == 0 {
			return errors.New("the handler has not run")
		}
		return nil
	})
	time.Sleep(time.Second) // a second run would land by now
	if n := c.Count(e.ID); n != 1 {
		t.Fatalf("handler ran %d times", n)
	}
}

// A Restate that accepts the connection and never answers ends the round
// after sendTimeout. Meanwhile the round holds no row lock, and at its end
// it frees the event for the next round.
func TestSendTimesOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	bus := NewBus(db, ingress.NewClient("http://"+ln.Addr().String()), "silent_", time.Now, slog.New(slog.DiscardHandler))
	bus.Subscribe(AccountUpdated, "Silent", "Handle")
	e := Event{ID: uuid.NewV7(), Kind: AccountUpdated, SubjectID: uuid.NewV7(), OccurredAt: time.Now()}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { b := &pgx.Batch{}; Queue(b, e); return tx.SendBatch(ctx, b).Close() }); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := bus.dispatch(ctx); done <- err }()
	testenv.Eventually(t, sendTimeout, func() error {
		var claimed bool
		if err := db.QueryRow(ctx, `SELECT coalesce(next_attempt_at > now(), false) FROM platform.events WHERE id = @id FOR UPDATE NOWAIT`,
			pgx.StrictNamedArgs{"id": e.ID}).Scan(&claimed); err != nil {
			t.Fatalf("the round holds a lock while it sends: %v", err)
		}
		if !claimed {
			return errors.New("not claimed yet")
		}
		return nil
	})
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error from a silent Restate")
		}
	case <-time.After(sendTimeout + 5*time.Second):
		t.Fatal("dispatch hangs on a silent Restate")
	}
	var free bool
	if err := db.QueryRow(ctx, `SELECT next_attempt_at IS NULL FROM platform.events WHERE id = @id`,
		pgx.StrictNamedArgs{"id": e.ID}).Scan(&free); err != nil || !free {
		t.Fatalf("the event stays claimed after the round: %v", err)
	}
}

// Events a round claimed and never marked, as when its bus died, wait
// holdFor; then another bus delivers them.
func TestClaimOfADeadRoundExpires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	p := restatetest.Prefix()
	c := NewInbox(p, "Counter")
	now := time.Now()
	clock := &now
	bus := NewBus(db, restatetest.Ingress(t), p, func() time.Time { return *clock }, slog.New(slog.DiscardHandler))
	bus.Subscribe(AccountUpdated, c.ServiceName(), "Handle")
	restatetest.Start(t, bus.Definition(), restate.Reflect(c))
	e := Event{ID: uuid.NewV7(), Kind: AccountUpdated, SubjectID: uuid.NewV7(), OccurredAt: now}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { b := &pgx.Batch{}; Queue(b, e); return tx.SendBatch(ctx, b).Close() }); err != nil {
		t.Fatal(err)
	}
	// The dead round's claim.
	if _, err := db.Exec(ctx, claimPending, pgx.StrictNamedArgs{"now": now, "until": now.Add(holdFor), "limit": batchSize}); err != nil {
		t.Fatal(err)
	}
	if n, err := bus.dispatch(ctx); err != nil || n != 0 {
		t.Fatalf("took a claimed event: %d marked, %v", n, err)
	}
	later := now.Add(holdFor + time.Second)
	clock = &later
	if n, err := bus.dispatch(ctx); err != nil || n != 1 {
		t.Fatalf("after the hold: %d marked, %v", n, err)
	}
	testenv.Eventually(t, 10*time.Second, func() error {
		if c.Count(e.ID) != 1 {
			return errors.New("not delivered")
		}
		return nil
	})
}

// When the ingress refuses the event itself (4xx), the event waits before
// the next try, longer each time, and other events go on meanwhile.
func TestRefusedEventBacksOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	// Nobody serves this bus's Events service, so the ingress answers 404.
	bus := NewBus(db, restatetest.Ingress(t), restatetest.Prefix(), time.Now, slog.New(slog.DiscardHandler))
	bus.Subscribe(AccountUpdated, "Anyone", "Handle")
	e := Event{ID: uuid.NewV7(), Kind: AccountUpdated, SubjectID: uuid.NewV7(), OccurredAt: time.Now()}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { b := &pgx.Batch{}; Queue(b, e); return tx.SendBatch(ctx, b).Close() }); err != nil {
		t.Fatal(err)
	}
	state := func() (attempts int, waits bool) {
		if err := db.QueryRow(ctx, `SELECT attempts, next_attempt_at > now() FROM platform.events WHERE id = @id`,
			pgx.StrictNamedArgs{"id": e.ID}).Scan(&attempts, &waits); err != nil {
			t.Fatal(err)
		}
		return attempts, waits
	}
	for range 2 { // the second round finds the event waiting and skips it
		if _, err := bus.dispatch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if attempts, waits := state(); attempts != 1 || !waits {
		t.Fatalf("after a refusal: %d attempts, waiting %v", attempts, waits)
	}
	if _, err := db.Exec(ctx, `UPDATE platform.events SET next_attempt_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if attempts, waits := state(); attempts != 2 || !waits {
		t.Fatalf("after a second refusal: %d attempts, waiting %v", attempts, waits)
	}
}
