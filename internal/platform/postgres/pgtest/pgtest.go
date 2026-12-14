// Package pgtest gives each test its own migrated Postgres database, cloned
// from a template in milliseconds, on the test stack only. Under
// `go test -short` tests that need Postgres skip; without -short a missing
// TEST_DATABASE_URL fails them, so a broken setup is never mistaken for a pass.
package pgtest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/platform/testenv"
	"github.com/shopnexus/server/migrations"
)

const (
	testPort = "56433"
	testName = "server_test"
	// cloneLock serialises template builds and clones across the test
	// binaries `go test ./...` runs in parallel.
	cloneLock = 7_301_002
)

// guard refuses any database but the test stack's, so a test run can never
// drop development data.
func guard(adminURL string) error {
	u, err := url.Parse(adminURL)
	if err != nil {
		return fmt.Errorf("refusing: unparsable TEST_DATABASE_URL: %w", err)
	}
	if u.Port() != testPort || u.Path != "/"+testName {
		return fmt.Errorf("refusing to create test databases on %s%s: want port %s and database %s (make test)",
			u.Host, u.Path, testPort, testName)
	}
	return nil
}

// AdminURL is TEST_DATABASE_URL, from the environment or .env.test.
func AdminURL() (string, error) {
	u, err := testenv.Get("TEST_DATABASE_URL")
	if err != nil {
		return "", fmt.Errorf("test database: %w", err)
	}
	return u, nil
}

// URL returns AdminURL, and skips the test under -short.
func URL(tb testing.TB) string {
	tb.Helper()
	if testing.Short() {
		tb.Skip("needs Postgres; skipped under -short")
	}
	u, err := AdminURL()
	if err != nil {
		tb.Fatal(err)
	}
	return u
}

// New returns a pool on a fresh database with every migration applied. The
// database is dropped when the test ends.
func New(tb testing.TB) *pgxpool.Pool {
	tb.Helper()
	pool, drop, err := NewForMain(URL(tb))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(drop)
	return pool
}

// Empty returns a pool on a fresh database with no migrations applied.
func Empty(tb testing.TB) *pgxpool.Pool {
	tb.Helper()
	pool, drop, err := create(URL(tb), "template0")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(drop)
	return pool
}

// EventKinds lists the kinds of the events about subject, oldest first.
func EventKinds(tb testing.TB, db *pgxpool.Pool, subject uuid.UUID) []string {
	tb.Helper()
	rows, err := db.Query(context.Background(), `SELECT kind FROM platform.events WHERE subject_id = @id ORDER BY id`, pgx.StrictNamedArgs{"id": subject})
	if err != nil {
		tb.Fatal(err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		tb.Fatal(err)
	}
	return kinds
}

// NewForMain is New for TestMain, where no [testing.TB] exists.
func NewForMain(adminURL string) (*pgxpool.Pool, func(), error) {
	tpl, err := template(adminURL)
	if err != nil {
		return nil, nil, err
	}
	return create(adminURL, tpl)
}

// holdContract reads PGTEST_HOLD_CONTRACT: the first contract version the
// template leaves out, so tests see the schema an old build drains on.
func holdContract() (int, error) {
	v := os.Getenv("PGTEST_HOLD_CONTRACT")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimLeft(v, "0"))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("PGTEST_HOLD_CONTRACT %q: want a migration version", v)
	}
	return n, nil
}

// held holds back every contract from version hold on; 0 holds none.
func held(hold int) postgres.Gate {
	if hold == 0 {
		return nil
	}
	return func(_ context.Context, _ *pgx.Conn, m postgres.Migration) error {
		if m.Version >= hold {
			return fmt.Errorf("%w: PGTEST_HOLD_CONTRACT", postgres.ErrHeld)
		}
		return nil
	}
}

// template returns the name of a template database holding the current
// migrations, expand then contract, building it when it does not exist. The
// name carries a hash of each migration's file name and content, so adding,
// changing or renumbering one produces a new template.
func template(adminURL string) (string, error) {
	h := sha256.New()
	for i, fsys := range []fs.FS{migrations.FS, migrations.ContractFS} {
		migs, loadErr := postgres.LoadMigrations(fsys)
		if loadErr != nil {
			return "", fmt.Errorf("load migrations: %w", loadErr)
		}
		h.Write([]byte{byte(i)})
		for _, m := range migs {
			h.Write([]byte(m.File()))
			h.Write(m.Checksum[:])
		}
	}
	hold, holdErr := holdContract()
	if holdErr != nil {
		return "", holdErr
	}
	h.Write([]byte("hold " + strconv.Itoa(hold)))
	name := "server_tpl_" + hex.EncodeToString(h.Sum(nil))[:12]

	err := withAdmin(adminURL, func(ctx context.Context, conn *pgx.Conn) error {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = @name)",
			pgx.StrictNamedArgs{"name": name}).Scan(&exists); err != nil {
			return fmt.Errorf("look up template: %w", err)
		}
		if exists {
			return nil
		}
		// Build under a temporary name and rename when done, so a run that
		// dies half way never leaves a broken template behind.
		building := name + "_building"
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+building+" WITH (FORCE)"); err != nil {
			return fmt.Errorf("drop half-built template: %w", err)
		}
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+building+" TEMPLATE template0"); err != nil {
			return fmt.Errorf("create template: %w", err)
		}
		pool, err := pgxpool.New(ctx, withDatabase(adminURL, building))
		if err != nil {
			return fmt.Errorf("connect to template: %w", err)
		}
		_, err = postgres.Migrate(ctx, pool, migrations.FS)
		if err == nil {
			_, err = postgres.Contract(ctx, pool, migrations.ContractFS, held(hold))
			if errors.Is(err, postgres.ErrHeld) {
				err = nil
			}
		}
		// CREATE DATABASE ... TEMPLATE fails while anyone is connected to
		// the template, so close before renaming and cloning.
		pool.Close()
		if err != nil {
			return fmt.Errorf("build template: %w", err)
		}
		if _, err := conn.Exec(ctx, "ALTER DATABASE "+building+" RENAME TO "+name); err != nil {
			return fmt.Errorf("rename template: %w", err)
		}
		return nil
	})
	return name, err
}

// create clones tpl into a new database and returns a pool on it and a
// function that drops it.
func create(adminURL, tpl string) (*pgxpool.Pool, func(), error) {
	// Database names cannot be bind parameters. rand.Text is base32
	// (A-Z, 2-7), so the lower-cased name needs no quoting.
	name := "t_" + strings.ToLower(rand.Text()[:16])
	err := withAdmin(adminURL, func(ctx context.Context, conn *pgx.Conn) error {
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+tpl); err != nil {
			return fmt.Errorf("clone template: %w", err)
		}
		return copySettings(ctx, conn, tpl, name)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create test database: %w", err)
	}
	cfg, err := pgxpool.ParseConfig(withDatabase(adminURL, name))
	if err != nil {
		return nil, nil, fmt.Errorf("parse test database URL: %w", err)
	}
	// Tests run in parallel, and pgxpool's default of one connection per CPU
	// would exhaust the test server's max_connections.
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to test database: %w", err)
	}
	drop := func() {
		pool.Close()
		err := withAdmin(adminURL, func(ctx context.Context, conn *pgx.Conn) error {
			if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
				return fmt.Errorf("drop test database: %w", err)
			}
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "pgtest: drop %s: %v\n", name, err)
		}
	}
	return pool, drop, nil
}

// copySettings gives clone the template's ALTER DATABASE ... SET settings,
// which CREATE DATABASE ... TEMPLATE leaves behind.
func copySettings(ctx context.Context, conn *pgx.Conn, tpl, clone string) error {
	var settings []string
	err := conn.QueryRow(ctx, `SELECT coalesce((SELECT s.setconfig FROM pg_db_role_setting s
    JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname = @tpl AND s.setrole = 0), '{}')`,
		pgx.StrictNamedArgs{"tpl": tpl}).Scan(&settings)
	if err != nil {
		return fmt.Errorf("read template settings: %w", err)
	}
	for _, kv := range settings {
		k, v, _ := strings.Cut(kv, "=")
		// A list such as search_path is stored as SQL already; a value
		// goes in as a literal, as pg_dumpall writes them.
		if k != "search_path" {
			v = "'" + strings.ReplaceAll(v, "'", "''") + "'"
		}
		if _, err := conn.Exec(ctx, "ALTER DATABASE "+clone+" SET "+k+" = "+v); err != nil {
			return fmt.Errorf("copy setting %s: %w", k, err)
		}
	}
	return nil
}

// withAdmin runs fn on one admin connection holding cloneLock.
func withAdmin(adminURL string, fn func(context.Context, *pgx.Conn) error) (err error) {
	if err = guard(adminURL); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return fmt.Errorf("connect as admin: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close(ctx)) }()
	if _, err = conn.Exec(ctx, "SELECT pg_advisory_lock(@lock)", pgx.StrictNamedArgs{"lock": cloneLock}); err != nil {
		return fmt.Errorf("take clone lock: %w", err)
	}
	defer func() {
		_, uerr := conn.Exec(ctx, "SELECT pg_advisory_unlock(@lock)", pgx.StrictNamedArgs{"lock": cloneLock})
		err = errors.Join(err, uerr)
	}()
	return fn(ctx, conn)
}

func withDatabase(adminURL, name string) string {
	u, _ := url.Parse(adminURL)
	u.Path = "/" + name
	return u.String()
}
