package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/shopnexus/server/internal/platform/telemetry"
)

// A process beats this often, and one silent for deadAfter counts as gone.
const (
	beatEvery = 30 * time.Second
	deadAfter = 2 * time.Minute
	// heldLogEvery spaces the log lines of a contract that stays held.
	heldLogEvery = time.Hour
)

// Contracts is this process's part in expand/contract. It keeps a row in
// server_processes naming the contract files its binary embeds, and applies
// a contract once no live process lacks it: an old build, even one draining,
// may still use what the contract drops.
type Contracts struct {
	pool      *pgxpool.Pool
	fsys      fs.FS
	versions  []int
	id        uuid.UUID
	log       *slog.Logger
	heldSince time.Time
	// Last answers of State, for the gauges; -1 before the first.
	pending, holding atomic.Int64
}

// NewContracts reads the contract files in fsys.
func NewContracts(pool *pgxpool.Pool, fsys fs.FS, log *slog.Logger) (*Contracts, error) {
	migs, err := LoadMigrations(fsys)
	if err != nil {
		return nil, fmt.Errorf("load contracts: %w", err)
	}
	versions := make([]int, len(migs))
	for i, m := range migs {
		versions[i] = m.Version
	}
	c := &Contracts{pool: pool, fsys: fsys, versions: versions, id: uuid.NewV7(), log: log}
	c.pending.Store(-1)
	c.holding.Store(-1)
	c.registerMetrics()
	return c, nil
}

func (c *Contracts) registerMetrics() {
	m := otel.Meter("github.com/shopnexus/server/internal/platform/postgres")
	pending := telemetry.Must(m.Int64ObservableGauge("contracts.pending",
		metric.WithDescription("Contract files this binary embeds that have not run yet.")))
	holding := telemetry.Must(m.Int64ObservableGauge("contracts.holding",
		metric.WithDescription("Live processes whose binary lacks the next pending contract.")))
	telemetry.Must(m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		if n := c.pending.Load(); n >= 0 {
			o.ObserveInt64(pending, n)
		}
		if n := c.holding.Load(); n >= 0 {
			o.ObserveInt64(holding, n)
		}
		return nil
	}, pending, holding))
}

// State counts this binary's contracts that have not run, and the live
// processes that lack the first of them.
func (c *Contracts) State(ctx context.Context) (pending, holding int, err error) {
	err = c.pool.QueryRow(ctx, `WITH pending AS (
	SELECT v FROM unnest(@versions::int[]) v WHERE NOT EXISTS (SELECT 1 FROM `+contractTable+` c WHERE c.version = v))
SELECT (SELECT count(*) FROM pending), (SELECT count(*) FROM platform.server_processes
	WHERE seen_at > now() - make_interval(secs => @dead) AND NOT ((SELECT min(v) FROM pending) = ANY (contracts)))`,
		pgx.StrictNamedArgs{"versions": c.versions, "dead": deadAfter.Seconds()}).Scan(&pending, &holding)
	if err != nil {
		return 0, 0, fmt.Errorf("contract state: %w", err)
	}
	return pending, holding, nil
}

// Run beats and applies the contracts it may until ctx is done, then
// deletes the process's row.
func (c *Contracts) Run(ctx context.Context) {
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockWait)
		defer cancel()
		if _, err := c.pool.Exec(dctx, `DELETE FROM platform.server_processes WHERE id = @id`, pgx.StrictNamedArgs{"id": c.id}); err != nil {
			c.log.WarnContext(dctx, "contracts: delete process row", "err", err)
		}
	}()
	tick := time.NewTicker(beatEvery)
	defer tick.Stop()
	for {
		c.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Tick beats once and applies what the gate lets through.
func (c *Contracts) Tick(ctx context.Context) {
	if _, err := c.pool.Exec(ctx, `INSERT INTO platform.server_processes (id, contracts) VALUES (@id, @contracts)
ON CONFLICT (id) DO UPDATE SET seen_at = now()`, pgx.StrictNamedArgs{"id": c.id, "contracts": c.versions}); err != nil {
		if ctx.Err() == nil {
			c.log.WarnContext(ctx, "contracts: beat", "err", err)
		}
		return
	}
	applied, err := Contract(ctx, c.pool, c.fsys, Held)
	for _, m := range applied {
		c.log.InfoContext(ctx, "contracts: applied", "file", m.File())
	}
	switch {
	case err == nil:
		c.heldSince = time.Time{}
	case ctx.Err() != nil:
	case errors.Is(err, ErrHeld):
		if c.heldSince.IsZero() || time.Since(c.heldSince) >= heldLogEvery {
			c.heldSince = time.Now()
			c.log.InfoContext(ctx, "contracts: waiting for old processes", "err", err)
		}
	default:
		c.log.ErrorContext(ctx, "contracts: apply", "err", err)
	}
	if ctx.Err() != nil {
		return
	}
	pending, holding, err := c.State(ctx)
	if err != nil {
		c.log.WarnContext(ctx, "contracts: read state", "err", err)
		return
	}
	c.pending.Store(int64(pending))
	c.holding.Store(int64(holding))
}

// Held is the gate of Contracts: it holds contract m back while a live
// process's binary does not embed m.
func Held(ctx context.Context, conn *pgx.Conn, m Migration) error {
	rows, err := conn.Query(ctx, `SELECT id::text || ' since ' || to_char(started_at, 'YYYY-MM-DD HH24:MI') FROM platform.server_processes
WHERE seen_at > now() - make_interval(secs => @dead) AND NOT (@version = ANY (contracts))`,
		pgx.StrictNamedArgs{"dead": deadAfter.Seconds(), "version": m.Version})
	if err != nil {
		return fmt.Errorf("list live processes: %w", err)
	}
	old, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list live processes: %w", err)
	}
	if len(old) > 0 {
		return fmt.Errorf("%w: %d live processes without it (%s)", ErrHeld, len(old), strings.Join(old, ", "))
	}
	return nil
}
