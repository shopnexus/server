package repository_test

import (
	"context"
	"testing"

	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// The search migration leaves one ParadeDB index on listings and the
// understanding cache.
func TestSearchIndex(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	var am string
	if err := db.QueryRow(ctx, `SELECT am.amname FROM pg_class c
JOIN pg_am am ON am.oid = c.relam WHERE c.relname = 'listings_bm25'`).Scan(&am); err != nil || (am != "paradedb" && am != "bm25") {
		t.Fatalf("index: %q %v", am, err)
	}
	// Every search would index the buffered rows again.
	var unbuffered bool
	if err := db.QueryRow(ctx, `SELECT coalesce('mutable_segment_rows=0' = ANY(reloptions), false)
FROM pg_class WHERE relname = 'listings_bm25'`).Scan(&unbuffered); err != nil || !unbuffered {
		t.Fatalf("the index buffers new rows: %v", err)
	}
}
