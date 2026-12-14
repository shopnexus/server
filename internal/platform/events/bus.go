package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"github.com/shopnexus/server/internal/platform/postgres"
)

const (
	batchSize = 100
	pollEvery = time.Second
	// sendTimeout bounds one send, so a Restate that stops answering ends
	// the round.
	sendTimeout = 5 * time.Second
	// sendsAtOnce bounds the sends of one round in flight.
	sendsAtOnce = 16
	// holdFor is how long a round holds the events it claimed: longer than
	// its sends can take, so a bus that died mid-round frees them by then.
	holdFor     = time.Minute
	keepFor     = 7 * 24 * time.Hour
	cleanEvery  = time.Hour
	deleteBatch = 10_000
)

// subscription hands every event of Kind to a Restate handler.
type subscription struct {
	Kind    Kind
	Service string // with the service prefix
	Handler string
}

// Bus delivers events to the handlers subscribed to their kind. It sends
// each event once to its Restate service Events, whose Deliver hands it to
// every subscriber; each subscriber then runs as an invocation of its own,
// so a failing handler blocks no other.
type Bus struct {
	db      *pgxpool.Pool
	ingress *ingress.Client
	prefix  string
	now     func() time.Time
	log     *slog.Logger
	mu      sync.Mutex
	subs    map[Kind][]subscription
	running bool
}

// NewBus builds a bus whose Events service carries prefix, the process's
// Restate service prefix.
func NewBus(db *pgxpool.Pool, in *ingress.Client, prefix string, now func() time.Time, log *slog.Logger) *Bus {
	return &Bus{db: db, ingress: in, prefix: prefix, now: now, log: log, subs: map[Kind][]subscription{}}
}

// Definition is the bus's Restate service, Events, which app serves with
// the modules' services.
func (b *Bus) Definition() restate.ServiceDefinition { return restate.Reflect(deliverer{bus: b}) }

func (b *Bus) service() string { return b.prefix + deliverService }

// subscribers returns the subscriptions of kind.
func (b *Bus) subscribers(kind Kind) []subscription {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subs[kind]
}

// Subscribe hands every event of kind to service's handler, a Restate
// handler func(restate.Context, events.Event) error; service carries the
// prefix. Modules subscribe in Mount, before Run starts, and Subscribe
// panics after.
func (b *Bus) Subscribe(kind Kind, service, handler string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		panic("events: Subscribe after Run")
	}
	b.subs[kind] = append(b.subs[kind], subscription{Kind: kind, Service: service, Handler: handler})
}

// Check reports a subscription to a service or handler that defs, the
// Restate services this process serves, do not have, and defs without the
// bus's own Events service. Deliver would retry such a send forever.
func (b *Bus) Check(defs []restate.ServiceDefinition) error {
	handlers := map[string]map[string]bool{}
	for _, d := range defs {
		hs := map[string]bool{}
		for name := range d.Handlers() {
			hs[name] = true
		}
		handlers[d.Name()] = hs
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var errs []error
	if !handlers[b.service()][deliverHandler] {
		errs = append(errs, fmt.Errorf("events: %s/%s is not served; add Bus.Definition to the Restate services", b.service(), deliverHandler))
	}
	for _, subs := range b.subs {
		for _, s := range subs {
			if !handlers[s.Service][s.Handler] {
				errs = append(errs, fmt.Errorf("events: %s subscribes %s/%s, which this process does not serve", s.Kind, s.Service, s.Handler))
			}
		}
	}
	return errors.Join(errs...)
}

// Run delivers pending events, then waits for a notification or the next
// poll, until ctx is done; it returns nil then, after its listen connection
// has closed. While Restate cannot be reached, events stay pending and Run
// keeps trying.
func (b *Bus) Run(ctx context.Context) error {
	b.mu.Lock()
	b.running = true
	b.mu.Unlock()
	wake := make(chan struct{}, 1)
	var listening sync.WaitGroup
	// A lost listen connection costs nothing: the poll covers the gap.
	listening.Go(func() {
		postgres.Listen(ctx, b.db, "events", b.log, func() {}, func(string) {
			select {
			case wake <- struct{}{}:
			default:
			}
		})
	})
	defer listening.Wait()
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	clean := time.NewTicker(cleanEvery)
	defer clean.Stop()
	b.deleteDispatched(ctx)
	for {
		for {
			marked, err := b.dispatch(ctx)
			if err != nil {
				if ctx.Err() == nil {
					b.log.WarnContext(ctx, "events: dispatch", "err", err)
				}
				break
			}
			if marked < batchSize {
				break
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-clean.C:
			b.deleteDispatched(ctx)
		case <-tick.C:
		case <-wake:
		}
	}
}

// deleteDispatched deletes events dispatched more than keepFor ago, in
// batches, so the first run after a long stop does not lock the table.
func (b *Bus) deleteDispatched(ctx context.Context) {
	for {
		tag, err := b.db.Exec(ctx, `
DELETE FROM platform.events WHERE id IN (
    SELECT id FROM platform.events WHERE dispatched_at < @before LIMIT @limit)`,
			pgx.StrictNamedArgs{"before": b.now().Add(-keepFor), "limit": deleteBatch})
		if err != nil {
			if ctx.Err() == nil {
				b.log.WarnContext(ctx, "events: delete dispatched", "err", err)
			}
			return
		}
		if tag.RowsAffected() < deleteBatch {
			return
		}
	}
}

// claimPending takes up to @limit pending events for one round by
// pushing their next try to @until, so no other bus takes them while the
// round sends them outside any transaction.
const claimPending = `
UPDATE platform.events SET next_attempt_at = @until
WHERE id IN (
    SELECT id FROM platform.events
    WHERE dispatched_at IS NULL AND (next_attempt_at IS NULL OR next_attempt_at <= @now)
    ORDER BY id LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING id, kind, subject_id, payload, occurred_at`

// backOff makes refused events wait 1 s, 2 s, 4 s and so on, up to an hour.
const backOff = `
UPDATE platform.events SET attempts = attempts + 1,
       next_attempt_at = @now::timestamptz + least(interval '1 second' * power(2, attempts), interval '1 hour')
WHERE id = ANY(@ids)`

// dispatch claims one batch, sends it to Events.Deliver sendsAtOnce at a
// time with no transaction open, then marks what Restate took; it returns
// how many it marked. Every event is sent, subscribed or not: Deliver runs
// on the newest version, which alone knows the subscribers, so a draining
// version drops no new kind. When the ingress refuses an event (4xx), the
// event backs off. Any other failed send (Restate unreachable, silent past
// sendTimeout, 5xx) stops the sends not started yet and is returned; the
// events not sent are freed for the next round. A bus that dies mid-round
// frees nothing, and its events wait holdFor. An event sent again goes
// under the same key; subscribers do not depend on the order.
func (b *Bus) dispatch(ctx context.Context) (int, error) {
	now := b.now()
	rows, err := b.db.Query(ctx, claimPending,
		pgx.StrictNamedArgs{"now": now, "until": now.Add(holdFor), "limit": batchSize})
	if err != nil {
		return 0, fmt.Errorf("claim pending events: %w", err)
	}
	claimed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
	if err != nil {
		return 0, fmt.Errorf("read claimed events: %w", err)
	}
	if len(claimed) == 0 {
		return 0, nil
	}
	var (
		mu            sync.Mutex
		sent, refused []uuid.UUID
	)
	sends, sendsCtx := errgroup.WithContext(ctx)
	sends.SetLimit(sendsAtOnce)
	for _, e := range claimed {
		sends.Go(func() error {
			sendCtx, cancel := context.WithTimeout(sendsCtx, sendTimeout)
			_, callErr := ingress.ServiceSend[Event](b.ingress, b.service(), deliverHandler).
				Send(sendCtx, e, restate.WithIdempotencyKey(e.ID.String()))
			cancel()
			mu.Lock()
			defer mu.Unlock()
			if ie, ok := errors.AsType[ingress.Error](callErr); ok && ie.Code() >= 400 && ie.Code() < 500 {
				b.log.ErrorContext(ctx, "events: Restate refused an event", "event_id", e.ID, "kind", e.Kind, "err", callErr)
				refused = append(refused, e.ID)
				return nil
			}
			if callErr != nil {
				return fmt.Errorf("send %s: %w", e.ID, callErr)
			}
			dispatched.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", string(e.Kind))))
			sent = append(sent, e.ID)
			return nil
		})
	}
	sendErr := sends.Wait()
	free := make([]uuid.UUID, 0, len(claimed)-len(sent)-len(refused))
	for _, e := range claimed {
		if !slices.Contains(sent, e.ID) && !slices.Contains(refused, e.ID) {
			free = append(free, e.ID)
		}
	}
	// The marks outlive a stopping bus, so its claims do not wait holdFor.
	markCtx := context.WithoutCancel(ctx)
	at := b.now()
	marks := &pgx.Batch{}
	if len(sent) > 0 {
		marks.Queue(`UPDATE platform.events SET dispatched_at = @at WHERE id = ANY(@ids)`,
			pgx.StrictNamedArgs{"at": at, "ids": sent})
	}
	if len(refused) > 0 {
		marks.Queue(backOff, pgx.StrictNamedArgs{"now": at, "ids": refused})
	}
	if len(free) > 0 {
		marks.Queue(`UPDATE platform.events SET next_attempt_at = NULL WHERE id = ANY(@ids)`,
			pgx.StrictNamedArgs{"ids": free})
	}
	if err = b.db.SendBatch(markCtx, marks).Close(); err != nil {
		return 0, fmt.Errorf("mark events: %w", err)
	}
	if sendErr != nil {
		return len(sent), fmt.Errorf("send event: %w", sendErr)
	}
	return len(sent), nil
}
