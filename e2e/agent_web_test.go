package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

// stubSearch is SearXNG's JSON API. A query holding "down" answers 500;
// any other gets ten results, the first holding an email, and one that is
// no web page.
type stubSearch struct{ srv *httptest.Server }

func newSearch() *stubSearch {
	s := &stubSearch{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" || strings.Contains(q, "down") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		results := []map[string]string{
			{"url": "https://ghtk.vn/tin-tuc/nghi-tet", "title": "GHTK nghỉ Tết", "content": "Lấy hàng đến 23/01. Liên hệ lan.khach@example.com."},
			{"url": "ftp://files.example.net/tet.txt", "title": "Not a page", "content": ""},
		}
		for i := range 9 {
			results = append(results, map[string]string{"url": fmt.Sprintf("https://site%d.example.org/tet", i), "title": fmt.Sprint("Trang ", i), "content": q})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"query": q, "results": results})
	}))
	return s
}

func (s *stubSearch) url() string { return s.srv.URL }

type webResults struct {
	Results []struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Snippet string `json:"snippet"`
	} `json:"results"`
}

// A console agent with web search gets the web source; a search gives the
// top results with personal data hidden, and the hosts of its results are
// reached without asking. Web search needs the internet.
func TestConsoleAgentWebSearch(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	suffix := strings.ToLower(newID()[:8])
	check(t, "web search without the internet", consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Offline " + suffix, "slug": "offline-" + suffix, "model": haiku, "runtime": map[string]any{"web_search": true},
	}), 422, "ai_agent_invalid")
	web := expect[aiAgent](t, consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Searcher " + suffix, "slug": "searcher-" + suffix, "model": haiku, "instructions": "Search.",
		"capabilities": []string{"accounts.read"}, "runtime": map[string]any{"egress": true, "web_search": true},
	}), 201)
	if !web.Runtime.WebSearch {
		t.Fatalf("the agent's runtime %+v", web.Runtime)
	}

	held := hold(t, lan, newConversation(t, lan).ID, web.ID)
	if sent := agentStub.ran(held.TurnID); !sent.Sources["web"] || !sent.ReadOnly["web search"] {
		t.Fatalf("the turn's sources %v, read-only %v", sent.Sources, sent.ReadOnly)
	}
	res, ok := agentStub.callOf(held.TurnID, "web", "search", map[string]string{"query": "lịch nghỉ Tết GHTK"})
	if !ok || res.Error != "" {
		t.Fatalf("web search: %+v", res)
	}
	var got webResults
	if err := json.Unmarshal(res.Output, &got); err != nil {
		t.Fatalf("the results %s: %v", res.Output, err)
	}
	if len(got.Results) != 8 || got.Results[0].URL != "https://ghtk.vn/tin-tuc/nghi-tet" || got.Results[1].URL != "https://site0.example.org/tet" {
		t.Fatalf("the results %+v", got.Results)
	}
	if s := got.Results[0].Snippet; strings.Contains(s, "lan.khach@example.com") || !strings.Contains(s, "[hidden: EMAIL_1]") {
		t.Fatalf("the snippet %q", s)
	}
	if secrets := secretsOf(res.Secrets); secrets["EMAIL_1"] != "lan.khach@example.com" {
		t.Fatalf("the result's secrets %+v", res.Secrets)
	}

	// A result's host goes without an ask; another host is asked as before.
	if r := <-askHost(held.TurnID, "ghtk.vn", 443); !r.ok || r.res.Error != "" || r.res.Declined != nil {
		t.Fatalf("a result's host: %+v", r)
	}
	other := askHost(held.TurnID, "ghn.vn", 443)
	id := egressAskOf(t, held.TurnID, "ghn.vn", "asked")
	expectStatus(t, consoleCall(t, lan, "POST", agentPath+"/egress-asks/"+id+"/answer", map[string]any{"allow": true, "scope": "once"}), http.StatusOK)
	if r := <-other; !r.ok || r.res.Declined != nil {
		t.Fatalf("an asked host: %+v", r)
	}
	var asked int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM agent_egress_asks WHERE turn_id = @turn`,
		pgx.StrictNamedArgs{"turn": held.TurnID}).Scan(&asked); err != nil || asked != 1 {
		t.Fatalf("the turn's asks: %d %v", asked, err)
	}

	// The model reads why a search failed, and the turn goes on.
	if res, ok = agentStub.callOf(held.TurnID, "web", "search", map[string]string{"query": "down"}); !ok || !strings.Contains(res.Error, "did not answer") {
		t.Fatalf("a search SearXNG fails: %+v", res)
	}
	if res, ok = agentStub.callOf(held.TurnID, "web", "search", map[string]string{"query": "  "}); !ok || res.Error == "" {
		t.Fatalf("an empty query: %+v", res)
	}
	expectStatus(t, control(t, lan, held.TurnID, "stop", nil), http.StatusAccepted)
	waitTurn(t, lan, held.TurnID)

	// An agent without web search gets no web source.
	plain := ask(t, lan, newConversation(t, lan).ID, "Xin chào")
	waitTurn(t, lan, plain.TurnID)
	if agentStub.ran(plain.TurnID).Sources["web"] {
		t.Fatal("the Console assistant has a web source")
	}
}
