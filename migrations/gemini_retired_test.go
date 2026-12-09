package migrations_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// 0124 moves the agents off the retired google/gemini-2.5-flash, as a model
// and as a fallback, with its price and tags.
func TestGeminiRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.Empty(t)
	if _, err := postgres.Migrate(ctx, db, before(t, "0124_gemini_retired.sql")); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(ctx, `UPDATE ai_agents SET fallbacks = '{openrouter/google/gemini-2.5-flash,upstream/claude-sonnet-5-5}'
WHERE slug = 'listing-read'`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = postgres.Migrate(ctx, db, before(t, "0125")); err != nil {
		t.Fatal(err)
	}
	var model string
	if err = db.QueryRow(ctx, `SELECT model_id FROM ai_agents WHERE slug = 'search'`).Scan(&model); err != nil ||
		model != "google/gemini-3.6-flash" {
		t.Errorf("search's model %q %v", model, err)
	}
	var fallbacks []string
	err = db.QueryRow(ctx, `SELECT fallbacks FROM ai_agents WHERE slug = 'listing-read'`).Scan(&fallbacks)
	if err != nil || !slices.Equal(fallbacks, []string{"openrouter/google/gemini-3.6-flash", "upstream/claude-sonnet-5-5"}) {
		t.Errorf("listing-read's fallbacks %v %v", fallbacks, err)
	}
	var input, output float64
	err = db.QueryRow(ctx, `SELECT input_usd_per_token, output_usd_per_token FROM ai_model_prices WHERE model_id = @m`,
		pgx.StrictNamedArgs{"m": "google/gemini-3.6-flash"}).Scan(&input, &output)
	if err != nil || input != 7.5e-7 || output != 3.75e-6 {
		t.Errorf("the new price %v %v %v", input, output, err)
	}
	var tags []string
	err = db.QueryRow(ctx, `SELECT array_agg(tag_name ORDER BY tag_name) FROM ai_model_tags WHERE model_id = @m`,
		pgx.StrictNamedArgs{"m": "google/gemini-3.6-flash"}).Scan(&tags)
	if err != nil || !slices.Contains(tags, "Structured output") || !slices.Contains(tags, "Vision") || len(tags) != 7 {
		t.Errorf("the new tags %v %v", tags, err)
	}
	var left int
	err = db.QueryRow(ctx, `SELECT (SELECT count(*) FROM ai_model_prices WHERE model_id = @m)
    + (SELECT count(*) FROM ai_model_tags WHERE model_id = @m)
    + (SELECT count(*) FROM ai_agents WHERE model_id = @m OR 'openrouter/' || @m = ANY(fallbacks))`,
		pgx.StrictNamedArgs{"m": "google/gemini-2.5-flash"}).Scan(&left)
	if err != nil || left != 0 {
		t.Errorf("%d rows still name the retired model %v", left, err)
	}
}
