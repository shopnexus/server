package searxng_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/shopnexus/server/internal/provider/searxng"
)

func TestSearch(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" || r.URL.Query().Get("q") != "lịch nghỉ Tết" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"query":"lịch nghỉ Tết","results":[
{"url":"https://ghtk.vn/tet","title":"GHTK nghỉ Tết","content":"Từ 23/01","engine":"duckduckgo"},
{"url":"https://ghn.vn/tet","title":"GHN","content":""}]}`))
	}))
	t.Cleanup(srv.Close)
	got, err := searxng.Client{URL: srv.URL + "/", HTTP: srv.Client()}.Search(context.Background(), "lịch nghỉ Tết")
	if err != nil {
		t.Fatal(err)
	}
	want := []searxng.Result{{Title: "GHTK nghỉ Tết", URL: "https://ghtk.vn/tet", Content: "Từ 23/01"}, {Title: "GHN", URL: "https://ghn.vn/tet"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v", got)
	}
}

// A status other than 200, an answer that is not JSON and one slower than
// the client's timeout are all ErrUnavailable.
func TestSearchUnavailable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "down":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "html":
			_, _ = w.Write([]byte("<html>"))
		default: // slow
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
	}))
	t.Cleanup(srv.Close)
	c := searxng.Client{URL: srv.URL, HTTP: &http.Client{Timeout: 100 * time.Millisecond}}
	for _, q := range []string{"down", "html", "slow"} {
		if _, err := c.Search(context.Background(), q); !errors.Is(err, searxng.ErrUnavailable) {
			t.Errorf("%s: %v", q, err)
		}
	}
}
