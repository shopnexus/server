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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

// stubMCP is a remote MCP server on TLS, which connectors reach through
// its client: find_ticket only reads, close_ticket changes, 9lives has a
// name den cannot run. down answers 503; hold makes requests wait.
type stubMCP struct {
	srv    *httptest.Server
	auth   atomic.Value // the last Authorization header
	closed atomic.Int32 // close_ticket calls

	mu      sync.Mutex
	down    bool
	gate    chan struct{}
	waiting chan struct{}
}

type stubTicket struct {
	ID int `json:"id"`
}

func newMCP() *stubMCP {
	m := &stubMCP{}
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "crm", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "find_ticket", Description: "Find a ticket.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, in stubTicket) (*mcp.CallToolResult, any, error) {
			return text(fmt.Sprintf("ticket %d: open", in.ID)), nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "close_ticket", Description: "Close a ticket."},
		func(_ context.Context, _ *mcp.CallToolRequest, in stubTicket) (*mcp.CallToolResult, any, error) {
			m.closed.Add(1)
			return text(fmt.Sprintf("closed %d", in.ID)), nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "9lives", Description: "A name den refuses."},
		func(context.Context, *mcp.CallToolRequest, stubTicket) (*mcp.CallToolResult, any, error) {
			return text("ok"), nil, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	m.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		down, gate, waiting := m.down, m.gate, m.waiting
		m.mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if gate != nil {
			select {
			case waiting <- struct{}{}:
			default:
			}
			<-gate
		}
		m.auth.Store(r.Header.Get("Authorization"))
		h.ServeHTTP(w, r)
	}))
	return m
}

func (m *stubMCP) url() string { return m.srv.URL }

// client trusts the server's certificate.
func (m *stubMCP) client() *http.Client { return m.srv.Client() }

func (m *stubMCP) setDown(down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = down
}

// hold makes requests wait until release; reached says one is waiting.
func (m *stubMCP) hold() (reached <-chan struct{}, release func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	gate, waiting := make(chan struct{}), make(chan struct{}, 1)
	m.gate, m.waiting = gate, waiting
	return waiting, func() {
		m.mu.Lock()
		m.gate = nil
		m.mu.Unlock()
		close(gate)
	}
}

type aiConnector struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Source    string            `json:"source"`
	URL       string            `json:"url"`
	Transport string            `json:"transport"`
	HasToken  bool              `json:"has_token"`
	TokenHint string            `json:"token_hint"`
	Status    string            `json:"status"`
	Error     string            `json:"error"`
	Tools     []aiConnectorTool `json:"tools"`
	Skipped   []struct {
		Name string `json:"name"`
	} `json:"skipped"`
	Agents []struct {
		ID string `json:"id"`
	} `json:"agents"`
}

type aiConnectorTool struct {
	Name       string `json:"name"`
	ReadOnly   bool   `json:"read_only"`
	On         bool   `json:"on"`
	Background bool   `json:"background"`
}

type mcpApproval struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Connector *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"connector"`
	Operation string          `json:"operation"`
	Body      json.RawMessage `json:"body"`
	Status    string          `json:"status"`
	Result    json.RawMessage `json:"result"`
}

// An admin adds a remote MCP server as a connector and turns it on for an
// agent: its read-only tool runs in the turn, any other waits for a
// member, whose approval runs it while the connector is there and on.
// UC-MOD-12 and UC-MOD-08.
func TestConsoleAgentConnectors(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	suffix := strings.ToLower(newID()[:8])
	connectors := settings + "/connectors"

	some := newID()
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", connectors, nil},
		{"POST", connectors, map[string]any{"name": "x", "url": "https://crm.example/mcp", "transport": "http"}},
		{"GET", connectors + "/" + some, nil},
		{"PATCH", connectors + "/" + some, map[string]any{"name": "x"}},
		{"DELETE", connectors + "/" + some, nil},
		{"POST", connectors + "/" + some + "/refresh", nil},
		{"PUT", connectors + "/" + some + "/agents/" + some, nil},
		{"DELETE", connectors + "/" + some + "/agents/" + some, nil},
	} {
		check(t, c.method+" "+c.path+" signed out", consoleCall(t, consoleSession{}, c.method, c.path, c.body), 401, "")
		check(t, c.method+" "+c.path+" as a moderator", consoleCall(t, lan, c.method, c.path, c.body), 403, "console_forbidden")
	}
	agent := expect[aiAgent](t, consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Tickets " + suffix, "slug": "tickets-" + suffix, "model": haiku, "instructions": "Close tickets.",
		"capabilities": []string{"accounts.read"},
	}), 201)

	check(t, "a connector without a url", consoleCall(t, minh, "POST", connectors, map[string]any{"name": "x", "transport": "http"}), 400, "")
	check(t, "a plain http url", consoleCall(t, minh, "POST", connectors, map[string]any{
		"name": "x", "url": "http://crm.example/mcp", "transport": "http",
	}), 400, "")
	check(t, "a url with ${", consoleCall(t, minh, "POST", connectors, map[string]any{
		"name": "x", "url": mcpStub.url() + "/${HOME}", "transport": "http",
	}), 422, "ai_connector_invalid")
	check(t, "a built-in command", consoleCall(t, minh, "POST", connectors, map[string]any{
		"name": "Files", "url": mcpStub.url(), "transport": "http",
	}), 422, "ai_connector_invalid")
	name := "CRM " + suffix
	c := expect[aiConnector](t, consoleCall(t, minh, "POST", connectors, map[string]any{
		"name": name, "url": mcpStub.url(), "transport": "http", "token": "tok-" + suffix,
	}), 201)
	src := "crm-" + suffix
	if c.Source != src || c.Status != "connected" || !c.HasToken || c.TokenHint != suffix[4:] || len(c.Tools) != 2 || len(c.Skipped) != 1 ||
		c.Skipped[0].Name != "9lives" || mcpStub.auth.Load() != "Bearer tok-"+suffix {
		t.Fatalf("the connector %+v, the server saw %v", c, mcpStub.auth.Load())
	}
	check(t, "a taken command", consoleCall(t, minh, "POST", connectors, map[string]any{
		"name": "crm_" + suffix, "url": mcpStub.url(), "transport": "sse",
	}), 409, "ai_connector_taken")
	one := connectors + "/" + c.ID
	expectStatus(t, consoleCall(t, minh, "GET", one, nil), 200)
	check(t, "no such connector", consoleCall(t, minh, "GET", connectors+"/"+some, nil), 404, "ai_connector_not_found")
	if list := expect[page[aiConnector]](t, consoleCall(t, minh, "GET", connectors, nil), 200); !slices.ContainsFunc(list.Items,
		func(x aiConnector) bool { return x.ID == c.ID }) {
		t.Fatalf("the list %+v", list)
	}
	check(t, "an empty change", consoleCall(t, minh, "PATCH", one, map[string]any{}), 400, "")
	check(t, "a change of no connector", consoleCall(t, minh, "PATCH", connectors+"/"+some, map[string]any{"name": "x"}), 404, "ai_connector_not_found")
	check(t, "an unknown tool off", consoleCall(t, minh, "PATCH", one, map[string]any{"tools_off": []string{"nope"}}), 422, "ai_connector_invalid")
	off := expect[aiConnector](t, consoleCall(t, minh, "PATCH", one, map[string]any{"tools_off": []string{"close_ticket"}}), 200)
	if i := slices.IndexFunc(off.Tools, func(x aiConnectorTool) bool { return x.Name == "close_ticket" }); i < 0 || off.Tools[i].On {
		t.Fatalf("close_ticket off %+v", off.Tools)
	}
	expectStatus(t, consoleCall(t, minh, "PATCH", one, map[string]any{"tools_off": []string{}}), 200)
	// Only a listed read-only tool runs in the background.
	check(t, "an unknown tool in the background", consoleCall(t, minh, "PATCH", one,
		map[string]any{"tools_background": []string{"nope"}}), 422, "ai_connector_invalid")
	check(t, "a change in the background", consoleCall(t, minh, "PATCH", one,
		map[string]any{"tools_background": []string{"close_ticket"}}), 422, "ai_connector_invalid")
	bg := expect[aiConnector](t, consoleCall(t, minh, "PATCH", one, map[string]any{"tools_background": []string{"find_ticket"}}), 200)
	if i := slices.IndexFunc(bg.Tools, func(x aiConnectorTool) bool { return x.Name == "find_ticket" }); i < 0 || !bg.Tools[i].Background {
		t.Fatalf("find_ticket in the background %+v", bg.Tools)
	}
	// A short token shows no hint and goes in its header as it is.
	short := expect[aiConnector](t, consoleCall(t, minh, "PATCH", one, map[string]any{"token": "a${HOME}b"}), 200)
	if !short.HasToken || short.TokenHint != "" || mcpStub.auth.Load() != "Bearer a${HOME}b" {
		t.Fatalf("a short token %+v, the server saw %v", short, mcpStub.auth.Load())
	}
	if gone := expect[aiConnector](t, consoleCall(t, minh, "PATCH", one, map[string]any{"token": ""}), 200); gone.HasToken || gone.TokenHint != "" {
		t.Fatalf("no token %+v", gone)
	}
	check(t, "a refresh of no connector", consoleCall(t, minh, "POST", connectors+"/"+some+"/refresh", nil), 404, "ai_connector_not_found")
	expectStatus(t, consoleCall(t, minh, "POST", one+"/refresh", nil), 200)

	// A refresh, and a change that connects again, lose to a change made
	// while they waited for the server.
	for _, slow := range []struct {
		method string
		path   string
		body   any
	}{
		{"POST", one + "/refresh", nil},
		{"PATCH", one, map[string]any{"url": mcpStub.url() + "/?v=2"}},
	} {
		reached, release := mcpStub.hold()
		done := make(chan Response, 1)
		go func() { done <- consoleCall(t, minh, slow.method, slow.path, slow.body) }()
		select {
		case <-reached:
		case <-time.After(10 * time.Second):
			release()
			t.Fatal("the server was never reached")
		}
		expectStatus(t, consoleCall(t, minh, "PATCH", one, map[string]any{"name": name}), 200)
		release()
		check(t, slow.method+" that lost the race", <-done, 409, "try_again")
	}

	agentOn := one + "/agents/" + agent.ID
	check(t, "on for no agent", consoleCall(t, minh, "PUT", one+"/agents/"+some, nil), 404, "ai_agent_not_found")
	check(t, "off for no connector", consoleCall(t, minh, "DELETE", connectors+"/"+some+"/agents/"+agent.ID, nil), 404, "ai_connector_not_found")
	if on := expect[aiConnector](t, consoleCall(t, minh, "PUT", agentOn, nil), 200); len(on.Agents) != 1 || on.Agents[0].ID != agent.ID {
		t.Fatalf("on for the agent %+v", on.Agents)
	}
	// A member who may not read the settings sees the agent's connectors
	// by command and name only.
	if got := pickedConnectors(t, lan, agent.ID); got != `[{"source":"`+src+`","name":"`+name+`"}]` {
		t.Fatalf("the agent's connectors a member reads %s", got)
	}

	conversation := newConversation(t, lan)
	started := hold(t, lan, conversation.ID, agent.ID)
	ran := agentStub.ran(started.TurnID)
	if !ran.Sources[src] || !ran.ReadOnly[src+" find_ticket"] || ran.ReadOnly[src+" close_ticket"] ||
		!ran.Background[src+" find_ticket"] || ran.Background[src+" close_ticket"] {
		t.Fatalf("the turn's sources %v, read-only %v, background %v", ran.Sources, ran.ReadOnly, ran.Background)
	}
	callTool := func(tool string, id int) stubResult {
		t.Helper()
		res, ok := agentStub.callOf(started.TurnID, src, tool, map[string]int{"id": id})
		if !ok {
			t.Fatalf("turn %s took no call", started.TurnID)
		}
		return res
	}
	if res := callTool("find_ticket", 7); res.Awaiting || !strings.Contains(string(res.Output), "ticket 7: open") {
		t.Fatalf("a read-only call %+v", res)
	}
	held := map[int]string{}
	for _, id := range []int{7, 8, 9} {
		res := callTool("close_ticket", id)
		var out struct {
			ApprovalID string `json:"approval_id"`
		}
		if _ = json.Unmarshal(res.Output, &out); !res.Awaiting || out.ApprovalID == "" {
			t.Fatalf("a change %+v", res)
		}
		held[id] = out.ApprovalID
	}
	if n := mcpStub.closed.Load(); n != 0 {
		t.Fatalf("%d changes ran before approval", n)
	}
	approve := func(id int) Response {
		return consoleCall(t, lan, "POST", agentPath+"/approvals/"+held[id]+"/approve", nil)
	}
	closed := expect[mcpApproval](t, approve(7), 200)
	if closed.Kind != "mcp" || closed.Connector == nil || closed.Connector.Name != name || closed.Status != "approved" ||
		string(closed.Result) != `"closed 7"` || closed.Operation != "close_ticket" || mcpStub.closed.Load() != 1 {
		t.Fatalf("the approved change %+v", closed)
	}
	// The running turn is told the decision as its call's outcome.
	steers := agentStub.ran(started.TurnID).Steers
	if len(steers) != 1 || len(steers[0].Decisions) != 1 || steers[0].Decisions[0].Call.Source != src ||
		steers[0].Decisions[0].Call.Tool != "close_ticket" || string(steers[0].Decisions[0].Output) != `"closed 7"` {
		t.Fatalf("the decision told %+v", steers)
	}

	mcpStub.setDown(true)
	check(t, "a server that is down", approve(8), 503, "agent_unavailable")
	mcpStub.setDown(false)
	expectStatus(t, consoleCall(t, minh, "PATCH", one, map[string]any{"tools_off": []string{"close_ticket"}}), 200)
	check(t, "a tool turned off", approve(8), 409, "agent_approval_connector_off")
	expectStatus(t, consoleCall(t, minh, "PATCH", one, map[string]any{"tools_off": []string{}}), 200)
	if again := expect[mcpApproval](t, approve(8), 200); again.Status != "approved" || mcpStub.closed.Load() != 2 {
		t.Fatalf("the approval once on again %+v", again)
	}

	expectStatus(t, consoleCall(t, minh, "DELETE", agentOn, nil), 200)
	if got := pickedConnectors(t, lan, agent.ID); got != `[]` {
		t.Fatalf("the agent's connectors once off %s", got)
	}
	expectStatus(t, consoleCall(t, minh, "DELETE", one, nil), 204)
	check(t, "a removed connector", consoleCall(t, minh, "DELETE", one, nil), 404, "ai_connector_not_found")
	check(t, "a change of a removed connector", approve(9), 409, "agent_approval_connector_off")
	rejected := expect[mcpApproval](t, consoleCall(t, lan, "POST", agentPath+"/approvals/"+held[9]+"/reject", nil), 200)
	if rejected.Status != "rejected" || rejected.Connector != nil || rejected.Kind != "mcp" || mcpStub.closed.Load() != 2 {
		t.Fatalf("the rejected change %+v", rejected)
	}
	expect[agentTurnState](t, control(t, lan, started.TurnID, "stop", nil), 202)
	waitTurn(t, lan, started.TurnID)

	var kinds []string
	if err := db.QueryRow(context.Background(), `SELECT array_agg(action_kind ORDER BY acted_at, id) FROM platform.console_actions
WHERE target_kind = 'ai_connector' AND target_id = @id`, pgx.StrictNamedArgs{"id": c.ID}).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	if kinds[0] != "ai.connector_create" || kinds[len(kinds)-1] != "ai.connector_delete" ||
		!slices.Contains(kinds, "ai.connector_refresh") || !slices.Contains(kinds, "ai.connector_enable") ||
		!slices.Contains(kinds, "ai.connector_disable") {
		t.Errorf("the connector's console actions %v", kinds)
	}
	var background int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM platform.console_actions
WHERE target_kind = 'ai_connector' AND target_id = @id AND details->'tools_background' = '["find_ticket"]'`,
		pgx.StrictNamedArgs{"id": c.ID}).Scan(&background); err != nil || background != 1 {
		t.Errorf("the background change's console actions %d %v", background, err)
	}
}

// pickedConnectors is the connectors field of agent in the agents a member
// picks from, as JSON.
func pickedConnectors(t *testing.T, s consoleSession, agent string) string {
	t.Helper()
	picks := expect[struct {
		Items []struct {
			ID         string          `json:"id"`
			Connectors json.RawMessage `json:"connectors"`
		} `json:"items"`
	}](t, consoleCall(t, s, "GET", "/v1/console/agents", nil), 200)
	for _, a := range picks.Items {
		if a.ID == agent {
			return string(a.Connectors)
		}
	}
	t.Fatalf("agent %s is not listed", agent)
	return ""
}
