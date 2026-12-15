package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

func exists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), "SELECT to_regclass(@name) IS NOT NULL", pgx.StrictNamedArgs{"name": name}).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// A table another transaction holds past the lock timeout is migrated on a
// later attempt, without the migration queueing other queries meanwhile.
func TestMigrateRetriesAfterLockTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := pgtest.Empty(t)
	if _, err := pool.Exec(ctx, "CREATE TABLE a (id int)"); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "LOCK TABLE a IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(4 * time.Second)
		_ = holder.Rollback(ctx)
	}()
	if _, err := postgres.Migrate(ctx, pool, files(map[string]string{"0001_a.sql": "ALTER TABLE a ADD COLUMN b int;"})); err != nil {
		t.Fatal(err)
	}
}

// A no-transaction file builds an index concurrently, after dropping the
// INVALID one an earlier failed build left.
func TestMigrateNoTransactionDropsInvalidIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := pgtest.Empty(t)
	if _, err := pool.Exec(ctx, "CREATE TABLE a (id int); INSERT INTO a VALUES (1), (1);"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "CREATE UNIQUE INDEX CONCURRENTLY a_id ON a (id)"); err == nil {
		t.Fatal("a unique index on duplicates was built")
	}
	_, err := postgres.Migrate(ctx, pool, files(map[string]string{
		"0001_a_id.sql": "-- migrate: no-transaction\nCREATE INDEX CONCURRENTLY IF NOT EXISTS a_id ON a (id);",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var valid bool
	if err := pool.QueryRow(ctx, "SELECT indisvalid FROM pg_index WHERE indexrelid = 'a_id'::regclass").Scan(&valid); err != nil || !valid {
		t.Fatalf("a_id valid %v, err %v", valid, err)
	}
}

func TestContractStopsAtTheHeldFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := pgtest.Empty(t)
	fsys := files(map[string]string{"0001_a.sql": "CREATE TABLE a (id int);", "0002_b.sql": "CREATE TABLE b (id int);"})
	hold2 := func(_ context.Context, _ *pgx.Conn, m postgres.Migration) error {
		if m.Version == 2 {
			return fmt.Errorf("%w: test", postgres.ErrHeld)
		}
		return nil
	}
	applied, err := postgres.Contract(ctx, pool, fsys, hold2)
	if !errors.Is(err, postgres.ErrHeld) || len(applied) != 1 || !exists(t, pool, "a") || exists(t, pool, "b") {
		t.Fatalf("applied %v, err %v", applied, err)
	}
	if applied, err = postgres.Contract(ctx, pool, fsys, nil); err != nil || len(applied) != 1 || !exists(t, pool, "b") {
		t.Fatalf("applied %v, err %v", applied, err)
	}
}

// A contract waits while a live process's binary lacks it, and runs once
// that process stops beating.
func TestContractsWaitForOldProcesses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := pgtest.New(t)
	if _, err := pool.Exec(ctx, `CREATE TABLE scratch (id int);
INSERT INTO platform.server_processes (id, contracts) VALUES ('0190f000-0000-7000-8000-000000000001', '{}')`); err != nil {
		t.Fatal(err)
	}
	c, err := postgres.NewContracts(pool, files(map[string]string{"9001_drop_scratch.sql": "DROP TABLE scratch;"}), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	c.Tick(ctx)
	if !exists(t, pool, "scratch") {
		t.Fatal("the contract ran while an old process was live")
	}
	if pending, holding, err := c.State(ctx); err != nil || pending != 1 || holding != 1 {
		t.Fatalf("held: pending %d, holding %d, err %v", pending, holding, err)
	}
	var mine int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM platform.server_processes WHERE 9001 = ANY (contracts)").Scan(&mine); err != nil || mine != 1 {
		t.Fatalf("own row %d, err %v", mine, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE platform.server_processes SET seen_at = now() - interval '3 minutes' WHERE contracts = '{}'"); err != nil {
		t.Fatal(err)
	}
	c.Tick(ctx)
	if exists(t, pool, "scratch") {
		t.Fatal("the contract did not run once the old process went silent")
	}
	if pending, holding, err := c.State(ctx); err != nil || pending != 0 || holding != 0 {
		t.Fatalf("applied: pending %d, holding %d, err %v", pending, holding, err)
	}
}
