package pgtest_test

import (
	"context"
	"testing"

	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A clone keeps the template's database settings, such as 0114's.
func TestCloneKeepsDatabaseSettings(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	var v string
	if err := db.QueryRow(context.Background(), `SHOW paradedb.planner_warnings`).Scan(&v); err != nil || v != "Off" {
		t.Fatalf("planner_warnings %q, %v", v, err)
	}
}
