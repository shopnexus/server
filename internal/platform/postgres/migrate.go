package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrChecksumMismatch means a migration file changed after it was applied.
// Fix forward with a new migration instead.
var ErrChecksumMismatch = errors.New("applied migration was modified")

// ErrHeld means a gate holds a contract back for now.
var ErrHeld = errors.New("contract held")

// Migration is one numbered SQL file.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum [32]byte
}

// File is the migration's file name, as people see it.
func (m Migration) File() string { return fmt.Sprintf("%04d_%s.sql", m.Version, m.Name) }

// NoTransaction reports whether the file asks to run outside a transaction,
// for CREATE INDEX CONCURRENTLY or a DO block that commits per batch.
func (m Migration) NoTransaction() bool { return strings.HasPrefix(m.SQL, noTxMark) }

const noTxMark = "-- migrate: no-transaction"

// migrateLock is the advisory lock key that keeps two processes from
// migrating one database at once, expand or contract.
const migrateLock = 7_301_001

// The tables that record applied expand and contract files.
const (
	expandTable   = "public.schema_migrations"
	contractTable = "public.schema_contracts"
)

// A statement waits this long for a lock and the file is retried, so a
// migration never queues every query behind it for long.
const (
	lockTimeout  = 3 * time.Second
	lockAttempts = 5
	lockBackoff  = 2 * time.Second
)

var fileName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)

// LoadMigrations reads every NNNN_name.sql file at the root of fsys, sorted by
// version. Other files are ignored.
func LoadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}
	var migs []Migration
	seen := map[int]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		m := fileName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration %s: name must look like 0001_create_things.sql", e.Name())
		}
		version, _ := strconv.Atoi(m[1])
		if prev, dup := seen[version]; dup {
			return nil, fmt.Errorf("migrations %s and %s share version %d", prev, e.Name(), version)
		}
		seen[version] = e.Name()
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration: %w", err)
		}
		migs = append(migs, Migration{Version: version, Name: m[2], SQL: string(body), Checksum: sha256.Sum256(body)})
	}
	slices.SortFunc(migs, func(a, b Migration) int { return a.Version - b.Version })
	return migs, nil
}

func createTable(table string) string {
	return `CREATE TABLE IF NOT EXISTS ` + table + ` (
	version    int PRIMARY KEY,
	name       text NOT NULL,
	checksum   bytea NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
)`
}

// Migrate applies the pending expand files in fsys, each in its own
// transaction, and returns the ones it applied. It stops with
// ErrChecksumMismatch when an applied file changed.
func Migrate(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]Migration, error) {
	return apply(ctx, pool, fsys, expandTable, nil)
}

// Gate returns an error wrapping ErrHeld while contract m may not run yet.
type Gate func(ctx context.Context, conn *pgx.Conn, m Migration) error

// Contract applies the pending contract files in fsys in version order, as
// Migrate does, and stops at the first one gate holds back. A nil gate holds
// none back.
func Contract(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS, gate Gate) ([]Migration, error) {
	return apply(ctx, pool, fsys, contractTable, gate)
}

func apply(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS, table string, gate Gate) (_ []Migration, err error) {
	migs, err := LoadMigrations(fsys)
	if err != nil {
		return nil, err
	}

	// A session-level advisory lock belongs to one connection, so lock,
	// migrate and unlock on the same acquired connection.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Release()
	if _, err = conn.Exec(ctx, "SELECT pg_advisory_lock(@lock)", pgx.StrictNamedArgs{"lock": migrateLock}); err != nil {
		return nil, fmt.Errorf("take migration lock: %w", err)
	}
	defer func() {
		_, uerr := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock(@lock)", pgx.StrictNamedArgs{"lock": migrateLock})
		err = errors.Join(err, uerr)
	}()

	if _, err = conn.Exec(ctx, createTable(table)); err != nil {
		return nil, fmt.Errorf("create %s: %w", table, err)
	}
	pending, err := unapplied(ctx, conn.Conn(), table, migs)
	if err != nil {
		return nil, err
	}
	for i, m := range pending {
		if gate != nil {
			if err := gate(ctx, conn.Conn(), m); err != nil {
				return pending[:i], fmt.Errorf("migration %s: %w", m.File(), err)
			}
		}
		if err := applyOne(ctx, conn.Conn(), table, m); err != nil {
			return pending[:i], fmt.Errorf("migration %s: %w", m.File(), err)
		}
	}
	return pending, nil
}

// applyOne runs m and records it, again after a lock timeout.
func applyOne(ctx context.Context, conn *pgx.Conn, table string, m Migration) error {
	for attempt := 1; ; attempt++ {
		var err error
		if m.NoTransaction() {
			err = runOutsideTx(ctx, conn, table, m)
		} else {
			err = runInTx(ctx, conn, table, m)
		}
		if e, ok := errors.AsType[*pgconn.PgError](err); !ok || e.Code != "55P03" || attempt == lockAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(lockBackoff):
		}
	}
}

func runInTx(ctx context.Context, conn *pgx.Conn, table string, m Migration) error {
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		set := fmt.Sprintf("SET LOCAL lock_timeout = %d; SET LOCAL statement_timeout = 0", lockTimeout.Milliseconds())
		if _, err := tx.Exec(ctx, set); err != nil {
			return fmt.Errorf("set timeouts: %w", err)
		}
		if _, err := tx.Exec(ctx, m.SQL); err != nil {
			return fmt.Errorf("apply: %w", err)
		}
		return record(ctx, tx, table, m)
	})
	if err != nil {
		return fmt.Errorf("transaction: %w", err)
	}
	return nil
}

// runOutsideTx runs a file that must hold a single statement and be safe to
// run again. An index a failed CONCURRENTLY build left INVALID is dropped
// first, since IF NOT EXISTS would keep it.
func runOutsideTx(ctx context.Context, conn *pgx.Conn, table string, m Migration) error {
	rows, err := conn.Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname)
FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE NOT i.indisvalid AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'`)
	if err != nil {
		return fmt.Errorf("list invalid indexes: %w", err)
	}
	invalid, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list invalid indexes: %w", err)
	}
	for _, name := range invalid {
		if _, err = conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+name); err != nil {
			return fmt.Errorf("drop invalid index %s: %w", name, err)
		}
	}
	if _, err = conn.Exec(ctx, "SET statement_timeout = 0"); err != nil {
		return fmt.Errorf("set timeout: %w", err)
	}
	_, err = conn.Exec(ctx, m.SQL)
	if _, rerr := conn.Exec(context.WithoutCancel(ctx), "RESET statement_timeout"); rerr != nil {
		err = errors.Join(err, rerr)
	}
	if err != nil {
		return fmt.Errorf("apply: %w", err)
	}
	return record(ctx, conn, table, m)
}

func record(ctx context.Context, db Execer, table string, m Migration) error {
	if _, err := db.Exec(ctx, "INSERT INTO "+table+" (version, name, checksum) VALUES (@version, @name, @checksum)",
		pgx.StrictNamedArgs{"version": m.Version, "name": m.Name, "checksum": m.Checksum[:]}); err != nil {
		return fmt.Errorf("record: %w", err)
	}
	return nil
}

// Pending returns the expand files in fsys that the database has not applied.
func Pending(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]Migration, error) {
	migs, err := LoadMigrations(fsys)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Release()
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass('"+expandTable+"') IS NOT NULL").Scan(&exists); err != nil {
		return nil, fmt.Errorf("look up %s: %w", expandTable, err)
	}
	if !exists {
		return migs, nil
	}
	return unapplied(ctx, conn.Conn(), expandTable, migs)
}

func unapplied(ctx context.Context, conn *pgx.Conn, table string, migs []Migration) ([]Migration, error) {
	rows, err := conn.Query(ctx, "SELECT version, checksum FROM "+table)
	if err != nil {
		return nil, fmt.Errorf("select applied migrations: %w", err)
	}
	applied := map[int][]byte{}
	for rows.Next() {
		var v int
		var sum []byte
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, fmt.Errorf("scan applied migration: %w", err)
		}
		applied[v] = sum
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}

	var out []Migration
	for _, m := range migs {
		sum, ok := applied[m.Version]
		if !ok {
			out = append(out, m)
			continue
		}
		if !bytes.Equal(sum, m.Checksum[:]) {
			return nil, fmt.Errorf("%w: %s", ErrChecksumMismatch, m.File())
		}
	}
	return out, nil
}
