package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

// stubSearch is SearXNG's JSON API, and keeps the queries it got. A query
// holding "down" answers 500; "only <host>" one result on host; any other
// gets eleven results: the first holding an email, one that is no web
// page, one on port 8443.
type stubSearch struct {
	srv     *httptest.Server
	mu      sync.Mutex
	queries []string
}

func newSearch() *stubSearch {
	s := &stubSearch{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		s.mu.Lock()
		s.queries = append(s.queries, q)
		s.mu.Unlock()
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" || strings.Contains(q, "down") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		var results []map[string]string
		if host, ok := strings.CutPrefix(q, "only "); ok {
			results = append(results, map[string]string{"url": "https://" + host + "/page", "title": host, "content": ""})
		} else {
			results = append(results,
				map[string]string{"url": "https://ghtk.vn/tin-tuc/nghi-tet", "title": "GHTK nghỉ Tết", "content": "Lấy hàng đến 23/01. Liên hệ lan.khach@example.com."},
				map[string]string{"url": "ftp://files.example.net/tet.txt", "title": "Not a page", "content": ""},
				map[string]string{"url": "https://ports.example.net:8443/tet", "title": "Another port", "content": ""},
			)
			for i := range 8 {
				results = append(results, map[string]string{"url": fmt.Sprintf("https://site%d.example.org/tet", i), "title": fmt.Sprint("Trang ", i), "content": q})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"query": q, "results": results})
	}))
	return s
}

func (s *stubSearch) url() string { return s.srv.URL }

// got says whether a query holding part reached the search engine.
func (s *stubSearch) got(part string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.queries, func(q string) bool { return strings.Contains(q, part) })
}

type webResults struct {
	Results []struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Snippet string `json:"snippet"`
	} `json:"results"`
}

// webSearch is a web search of turn's model, and its results.
func webSearch(t *testing.T, turn, query string) webResults {
	t.Helper()
	res, ok := agentStub.callOf(turn, "web", "search", map[string]string{"query": query})
	if !ok || res.Error != "" || len(res.Secrets) > 0 {
		t.Fatalf("web search %q: %+v", query, res)
	}
	var got webResults
	if err := json.Unmarshal(res.Output, &got); err != nil {
		t.Fatalf("the results %s: %v", res.Output, err)
	}
	return got
}

// askHostWith is askHost from a turn that holds secrets.
func askHostWith(turn, host string, port int, secrets ...string) chan egressAsked {
	ch := make(chan egressAsked, 1)
	go func() {
		res, ok := agentStub.callOf(turn, "egress", "ask", map[string]any{"host": host, "port": port, "commands": []string{"fetch https://" + host}, "secrets": secrets})
		ch <- egressAsked{res, ok}
	}()
	return ch
}

// A console agent with web search gets the web source. A search hides
// personal data as marks alone, and a query holding personal data or a
// secret never leaves. A host of the model's results goes without asking,
// recorded, while the turn holds no secret and on 443 or 80 only; a
// subagent's results allow nothing. Web search needs the internet.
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
		"capabilities": []string{"accounts.read"}, "runtime": map[string]any{"egress": true, "subagents": true, "web_search": true},
	}), 201)
	if !web.Runtime.WebSearch {
		t.Fatalf("the agent's runtime %+v", web.Runtime)
	}

	conversation := newConversation(t, lan)
	held := hold(t, lan, conversation.ID, web.ID)
	sent := agentStub.ran(held.TurnID)
	if !sent.Sources["web"] || !sent.ReadOnly["web search"] || !strings.Contains(sent.Instructions, "link the page") {
		t.Fatalf("the turn's sources %v, read-only %v", sent.Sources, sent.ReadOnly)
	}
	got := webSearch(t, held.TurnID, "lịch nghỉ Tết GHTK")
	if len(got.Results) != 8 || got.Results[0].URL != "https://ghtk.vn/tin-tuc/nghi-tet" || got.Results[1].URL != "https://ports.example.net:8443/tet" {
		t.Fatalf("the results %+v", got.Results)
	}
	if s := got.Results[0].Snippet; strings.Contains(s, "lan.khach@example.com") || !strings.Contains(s, "[hidden: EMAIL]") {
		t.Fatalf("the snippet %q", s)
	}
	var hidden int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM agent_hidden_values WHERE conversation_id = @c`,
		pgx.StrictNamedArgs{"c": conversation.ID}).Scan(&hidden); err != nil || hidden != 0 {
		t.Fatalf("hidden values of a search: %d %v", hidden, err)
	}

	// A result's host on 443 goes, recorded as the server's answer; its
	// other port, and a host no result named, are asked.
	if r := <-askHost(held.TurnID, "ghtk.vn", 443); !r.ok || r.res.Error != "" || r.res.Declined != nil {
		t.Fatalf("a result's host: %+v", r)
	}
	var status, reason string
	var by *string
	if err := db.QueryRow(context.Background(), `SELECT status, reason, answered_by::text FROM agent_egress_asks WHERE turn_id = @turn AND host = 'ghtk.vn'`,
		pgx.StrictNamedArgs{"turn": held.TurnID}).Scan(&status, &reason, &by); err != nil || status != "allowed" || reason != "a web search result" || by != nil {
		t.Fatalf("the result host's row: %s %q %v %v", status, reason, by, err)
	}
	for _, h := range []struct {
		host string
		port int
	}{{"ports.example.net", 8443}, {"ghn.vn", 443}} {
		asked := askHost(held.TurnID, h.host, h.port)
		id := egressAskOf(t, held.TurnID, h.host, "asked")
		expectStatus(t, consoleCall(t, lan, "POST", agentPath+"/egress-asks/"+id+"/answer", map[string]any{"allow": false}), http.StatusOK)
		if r := <-asked; !r.ok || r.res.Declined == nil {
			t.Fatalf("%s:%d: %+v", h.host, h.port, r)
		}
	}

	// A subagent searches, but its results allow no host.
	res, ok := agentStub.callBy(held.TurnID, "subagent-1", "web", "search", map[string]string{"query": "only helper.example.org"})
	if !ok || res.Error != "" || !strings.Contains(string(res.Output), "helper.example.org") {
		t.Fatalf("a subagent's search: %+v", res)
	}
	asked := askHost(held.TurnID, "helper.example.org", 443)
	expectStatus(t, consoleCall(t, lan, "POST", agentPath+"/egress-asks/"+egressAskOf(t, held.TurnID, "helper.example.org", "asked")+"/answer",
		map[string]any{"allow": false}), http.StatusOK)
	<-asked

	// A query with personal data never reaches the search engine.
	if res, ok = agentStub.callOf(held.TurnID, "web", "search", map[string]string{"query": "khách 0912 345 678 lừa đảo"}); !ok || !strings.Contains(res.Error, "personal data") {
		t.Fatalf("a query with a phone: %+v", res)
	}
	if searchStub.got("345 678") {
		t.Fatal("a phone reached the search engine")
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
	events := string(consoleCall(t, lan, "GET", agentPath+"/turns/"+held.TurnID+"/events", nil).Body)
	if strings.Count(events, `"type":"egress.ask"`) != 3 || strings.Count(events, `"type":"egress.answered"`) != 4 {
		t.Errorf("the egress events in %s", events)
	}

	// A turn that holds a secret asks for a result's host, and a query
	// holding the secret's value never leaves.
	token := "tok-" + newID()
	other := newConversation(t, lan)
	expectStatus(t, consoleCall(t, lan, "PUT", agentPath+"/conversations/"+other.ID+"/secrets/API_TOKEN", map[string]any{"value": token}), http.StatusOK)
	held = hold(t, lan, other.ID, web.ID)
	webSearch(t, held.TurnID, "lịch nghỉ Tết GHTK")
	secret := askHostWith(held.TurnID, "ghtk.vn", 443, "API_TOKEN")
	expectStatus(t, consoleCall(t, lan, "POST", agentPath+"/egress-asks/"+egressAskOf(t, held.TurnID, "ghtk.vn", "asked")+"/answer",
		map[string]any{"allow": true, "scope": "once"}), http.StatusOK)
	if r := <-secret; !r.ok || r.res.Declined != nil {
		t.Fatalf("a result's host with a secret: %+v", r)
	}
	if res, ok = agentStub.callOf(held.TurnID, "web", "search", map[string]string{"query": "lookup " + token}); !ok || !strings.Contains(res.Error, "secret") {
		t.Fatalf("a query with a secret: %+v", res)
	}
	if searchStub.got(token) {
		t.Fatal("a secret reached the search engine")
	}
	expectStatus(t, control(t, lan, held.TurnID, "stop", nil), http.StatusAccepted)
	waitTurn(t, lan, held.TurnID)

	// An agent without web search gets no web source, nor the web's
	// sentence of the prompt.
	plain := ask(t, lan, newConversation(t, lan).ID, "Xin chào")
	waitTurn(t, lan, plain.TurnID)
	if ran := agentStub.ran(plain.TurnID); ran.Sources["web"] || strings.Contains(ran.Instructions, "link the page") {
		t.Fatal("the Console assistant has a web source")
	}
}
