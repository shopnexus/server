package docsite_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shopnexus/server/internal/platform/httpx"
	"github.com/shopnexus/server/internal/provider/docsite"
)

const index = `# The Docs

> How the system works.

## Marketplace

- [The COD deal](/en/marketplace/cod-deal/): From a price to the door.
- [Glossary](/en/get-started/glossary/)
not an entry

## Operations

- [Monitoring](/en/operations/monitoring/): Logs and metrics.
`

func TestParseIndex(t *testing.T) {
	t.Parallel()
	x := docsite.ParseIndex([]byte(index))
	if x.Title != "The Docs" || x.Summary != "How the system works." || len(x.Sections) != 2 {
		t.Fatalf("index: %+v", x)
	}
	pages := x.Sections[0].Pages
	if len(pages) != 2 || pages[0] != (docsite.Page{Title: "The COD deal", Path: "/en/marketplace/cod-deal/", Description: "From a price to the door."}) ||
		pages[1].Description != "" {
		t.Fatalf("pages: %+v", pages)
	}
	if got := x.Sections[1].Pages[0].Path; got != "/en/operations/monitoring/" {
		t.Fatalf("second section: %s", got)
	}
}

func TestClientReadsPagesAndRefusesErrors(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/llms.txt":
			_, _ = w.Write([]byte(index))
		case "/en/marketplace/cod-deal.md":
			_, _ = w.Write([]byte("# The COD deal\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := docsite.Client{URL: srv.URL + "/", HTTP: httpx.NewClient(0)}
	ctx := context.Background()
	if x, err := c.Index(ctx); err != nil || x.Title != "The Docs" {
		t.Fatalf("index: %+v %v", x, err)
	}
	if b, err := c.Page(ctx, "/en/marketplace/cod-deal/"); err != nil || string(b) != "# The COD deal\n" {
		t.Fatalf("page: %q %v", b, err)
	}
	if _, err := c.Page(ctx, "/en/gone/"); !errors.Is(err, docsite.ErrUnavailable) {
		t.Fatalf("a missing page: %v", err)
	}
}
