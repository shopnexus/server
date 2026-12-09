package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/client"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	consolesvc "github.com/shopnexus/server/internal/console/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/objectstore/objectstoretest"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
	"github.com/shopnexus/server/internal/platform/secret"
)

var connectorsNow = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// mcpServer is a remote MCP server on TLS: find_ticket only reads,
// close_ticket and snapshot change things, and 9lives has a name den
// cannot run.
type mcpServer struct {
	srv    *httptest.Server
	auth   atomic.Value // the last Authorization header
	closed atomic.Int32 // close_ticket calls
}

type ticketIn struct {
	ID int `json:"id"`
}

func newMCPServer(t *testing.T) *mcpServer {
	t.Helper()
	m := &mcpServer{}
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "crm", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "find_ticket", Description: "Find a ticket.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, in ticketIn) (*mcp.CallToolResult, any, error) {
			return text(fmt.Sprintf("ticket %d: open", in.ID)), nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "close_ticket", Description: "Close a ticket.\nIt cannot be undone."},
		func(_ context.Context, _ *mcp.CallToolRequest, in ticketIn) (*mcp.CallToolResult, any, error) {
			m.closed.Add(1)
			return text(fmt.Sprintf("closed %d", in.ID)), nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "snapshot", Description: "Take a picture of a ticket."},
		func(context.Context, *mcp.CallToolRequest, ticketIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: []byte("\x89PNG fake")}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "9lives", Description: "A name den refuses."},
		func(context.Context, *mcp.CallToolRequest, ticketIn) (*mcp.CallToolResult, any, error) {
			return text("ok"), nil, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	m.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.auth.Store(r.Header.Get("Authorization"))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

// activeMembers is console's check that a member is active.
type activeMembers struct {
	consolesvc.Service

	ids []uuid.UUID
}

func (m activeMembers) ActiveMember(_ context.Context, id uuid.UUID) (consolesvc.Me, error) {
	if slices.Contains(m.ids, id) {
		return consolesvc.Me{ID: id, Role: "admin"}, nil
	}
	return consolesvc.Me{}, authn.ErrUnauthenticated
}

// connectorsOn builds the service on a migrated database, with an admin
// who has a finished turn on the Console assistant, and a server's client
// that trusts srv.
func connectorsOn(t *testing.T, srv *httptest.Server) (*Agent, *pgxpool.Pool, authn.ConsoleMember, repository.Turn) {
	t.Helper()
	ctx, db := context.Background(), pgtest.New(t)
	admin := authn.ConsoleMember{MemberID: uuid.NewV7(), SessionID: uuid.Nil(), Role: "admin"}
	turn := repository.Turn{ID: uuid.NewV7(), ConversationID: uuid.NewV7(), MemberID: admin.MemberID, AgentID: domain.ConsoleAssistant}
	for _, q := range []struct {
		sql  string
		args pgx.StrictNamedArgs
	}{
		{
			`INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
    credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Minh', 'admin', 'active', 'x', false, 1, 0, @at, @at, @m)`,
			pgx.StrictNamedArgs{"m": admin.MemberID, "email": admin.MemberID.String() + "@console.test", "at": connectorsNow},
		},
		{
			`INSERT INTO agent_conversations (id, member_id, created_at, updated_at, last_activity_at) VALUES (@c, @m, @at, @at, @at)`,
			pgx.StrictNamedArgs{"c": turn.ConversationID, "m": admin.MemberID, "at": connectorsNow},
		},
		{
			`INSERT INTO agent_turns (id, conversation_id, member_id, agent_id, agent_name, model, capabilities, member_role, status,
    started_at, run_started_at, deadline_at)
VALUES (@t, @c, @m, @a, 'Console assistant', 'm', '{}', 'admin', 'succeeded', @at, @at, @at)`,
			pgx.StrictNamedArgs{"t": turn.ID, "c": turn.ConversationID, "m": admin.MemberID, "a": domain.ConsoleAssistant, "at": connectorsNow},
		},
	} {
		if _, err := db.Exec(ctx, q.sql, q.args); err != nil {
			t.Fatal(err)
		}
	}
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := New(Deps{
		Settings: repository.NewSettings(db), Conversations: repository.NewConversations(db, slog.New(slog.DiscardHandler)),
		Connectors: repository.NewConnectors(db), MCPHTTP: srv.Client(), Files: repository.NewFiles(db),
		Objects: objectstoretest.New(t), Box: box, Console: activeMembers{ids: []uuid.UUID{admin.MemberID}},
		Now: func() time.Time { return connectorsNow },
	})
	t.Cleanup(s.pool.closeAll)
	return s, db, admin, turn
}

// An admin adds a connector: it connects with the token, lists the tools
// den takes with their read-only hints and skips the one it cannot run; a
// built-in or taken name is refused, tools_off names listed tools, and a
// server that cannot be reached is saved as failed.
func TestConnectorSettings(t *testing.T) {
	t.Parallel()
	ctx, m := context.Background(), newMCPServer(t)
	s, db, admin, _ := connectorsOn(t, m.srv)

	c, err := s.CreateConnector(ctx, admin, NewConnector{
		Name: "CRM", URL: m.srv.URL, Transport: domain.TransportHTTP, Token: "tok-12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Source != "crm" || c.Status != domain.ConnectorConnected || c.Error != "" || c.TokenHint != "5678" ||
		m.auth.Load() != "Bearer tok-12345678" {
		t.Fatalf("the connector %+v, the server saw %q", c, m.auth.Load())
	}
	want := []ConnectorTool{ // in the server's order, by name
		{Name: "close_ticket", Summary: "Close a ticket.", On: true},
		{Name: "find_ticket", Summary: "Find a ticket.", ReadOnly: true, On: true},
		{Name: "snapshot", Summary: "Take a picture of a ticket.", On: true},
	}
	if !slices.Equal(c.Tools, want) || len(c.Skipped) != 1 || c.Skipped[0].Name != "9lives" {
		t.Fatalf("the tools %+v, skipped %+v", c.Tools, c.Skipped)
	}
	if _, err = s.CreateConnector(ctx, admin, NewConnector{Name: "Files", URL: m.srv.URL, Transport: domain.TransportHTTP}); !errors.Is(err, domain.ErrConnectorInvalid) {
		t.Fatalf("a built-in source: %v", err)
	}
	if _, err = s.CreateConnector(ctx, admin, NewConnector{Name: "crm!", URL: m.srv.URL, Transport: domain.TransportHTTP}); !errors.Is(err, domain.ErrConnectorTaken) {
		t.Fatalf("a taken source: %v", err)
	}

	off := []string{"snapshot"}
	if c, err = s.UpdateConnector(ctx, admin, c.ID, ConnectorPatch{ToolsOff: &off}); err != nil || c.Tools[2].On || !c.Tools[1].On {
		t.Fatalf("snapshot off: %+v %v", c.Tools, err)
	}
	unknown := []string{"nope"}
	if _, err = s.UpdateConnector(ctx, admin, c.ID, ConnectorPatch{ToolsOff: &unknown}); !errors.Is(err, domain.ErrConnectorInvalid) {
		t.Fatalf("an unknown tool off: %v", err)
	}
	if c, err = s.SetAgentConnector(ctx, admin, c.ID, domain.ConsoleAssistant, true); err != nil || len(c.Agents) != 1 {
		t.Fatalf("on for the assistant: %+v %v", c.Agents, err)
	}
	if _, err = s.SetAgentConnector(ctx, admin, c.ID, uuid.NewV7(), true); !errors.Is(err, domain.ErrAgentNotFound) {
		t.Fatalf("on for no agent: %v", err)
	}

	gone := httptest.NewTLSServer(http.NotFoundHandler())
	gone.Close()
	down, err := s.CreateConnector(ctx, admin, NewConnector{Name: "Down", URL: gone.URL, Transport: domain.TransportSSE})
	if err != nil || down.Status != domain.ConnectorFailed || down.Error == "" || len(down.Tools) != 0 {
		t.Fatalf("a server that cannot be reached %+v %v", down, err)
	}
	rows, err := db.Query(ctx, `SELECT action_kind FROM console_actions WHERE action_kind LIKE 'ai.connector_%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(kinds, []string{"ai.connector_create", "ai.connector_update", "ai.connector_enable", "ai.connector_create"}) {
		t.Fatalf("the actions %v %v", kinds, err)
	}
}

// stubRuntime is den's runtime for one turn: it makes calls, each as the
// model would, and ends the turn once every call has its result.
func stubRuntime(t *testing.T, calls []api.Call) (rt *client.Client, results func() map[string]api.CallResult) {
	t.Helper()
	var mu sync.Mutex
	got := map[string]api.CallResult{}
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var inv api.Invocation
		if err := json.NewDecoder(r.Body).Decode(&inv); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if inv.CallResult != nil {
			mu.Lock()
			got[inv.CallResult.CallID] = *inv.CallResult
			if len(got) == len(calls) {
				close(done)
			}
			mu.Unlock()
			_, _ = w.Write([]byte("{}"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		bw := bufio.NewWriter(w)
		for _, c := range calls {
			data, _ := json.Marshal(c)
			_, _ = fmt.Fprintf(bw, "event: %s\ndata: %s\n\n", api.EventCall, data)
		}
		_ = bw.Flush()
		w.(http.Flusher).Flush()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: {}\n\n", api.EventResult)
	}))
	t.Cleanup(srv.Close)
	return &client.Client{URL: srv.URL, HTTP: srv.Client()}, func() map[string]api.CallResult {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

// runTurn runs calls of the turn's connector sources through den's client.
func runTurn(t *testing.T, s *Agent, turn repository.Turn, calls ...api.Call) map[string]api.CallResult {
	t.Helper()
	rt, results := stubRuntime(t, calls)
	sources := s.connectorSources(context.Background(), turn.AgentID)
	stream, err := rt.Start(context.Background(), api.TurnRequest{
		ConversationID: turn.ConversationID.String(), TurnID: turn.ID.String(),
	}, sources...)
	if err != nil {
		t.Fatal(err)
	}
	for range stream.Events() {
	}
	return results()
}

// A read-only tool runs in the turn; any other waits as an mcp approval.
// Approved, it runs with its result and files as the decision; rejected or
// with its connector gone, it does not run.
func TestConnectorCallWaitsForApproval(t *testing.T) {
	t.Parallel()
	ctx, m := context.Background(), newMCPServer(t)
	s, _, admin, turn := connectorsOn(t, m.srv)
	c, err := s.CreateConnector(ctx, admin, NewConnector{Name: "CRM", URL: m.srv.URL, Transport: domain.TransportHTTP})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetAgentConnector(ctx, admin, c.ID, domain.ConsoleAssistant, true); err != nil {
		t.Fatal(err)
	}
	call := func(id, tool string) api.Call {
		return api.Call{ID: id, Source: "crm", Tool: tool, Input: json.RawMessage(`{"id":7}`)}
	}
	res := runTurn(t, s, turn, call("c1", "find_ticket"), call("c2", "close_ticket"), call("c3", "snapshot"),
		call("c4", "close_ticket"), call("c5", "close_ticket"))
	if r := res["c1"]; r.Awaiting || r.Error != "" || !strings.Contains(string(r.Output), "ticket 7: open") {
		t.Fatalf("the read-only call %+v", r)
	}
	if !res["c2"].Awaiting || !res["c3"].Awaiting || m.closed.Load() != 0 {
		t.Fatalf("the changes ran: %+v %+v, %d closed", res["c2"], res["c3"], m.closed.Load())
	}
	pending, err := s.Approvals(ctx, admin, nil, ApprovalQuery{ConversationID: &turn.ConversationID})
	if err != nil || len(pending) != 4 {
		t.Fatalf("the approvals %+v %v", pending, err)
	}
	byCall := map[string]Approval{}
	for _, a := range pending {
		if a.Kind != domain.ApprovalMCP || a.Connector == nil || a.Connector.Name != "CRM" || a.Method != "" {
			t.Fatalf("an approval %+v", a)
		}
		var id struct {
			ApprovalID uuid.UUID `json:"approval_id"`
		}
		for callID, r := range res {
			if json.Unmarshal(r.Output, &id) == nil && id.ApprovalID == a.ID {
				byCall[callID] = a
			}
		}
	}
	noReplay := func(Request) (int, []byte, error) { return 0, nil, errors.New("an mcp approval replays no request") }

	closed, err := s.Approve(ctx, admin, byCall["c2"].ID, noReplay)
	if err != nil || closed.Status != domain.ApprovalApproved || string(closed.Result) != `"closed 7"` || m.closed.Load() != 1 {
		t.Fatalf("the approved close %+v %v, %d closed", closed, err, m.closed.Load())
	}
	row, err := s.d.Conversations.Approval(ctx, closed.ID)
	if err != nil {
		t.Fatal(err)
	}
	d := s.decisionOf(ctx, row)
	if d.Call.ID != "c2" || d.Call.Source != "crm" || d.Call.Tool != "close_ticket" || string(d.Call.Input) != `{"id": 7}` ||
		string(d.Output) != `"closed 7"` || d.Error != "" || d.Declined != nil {
		t.Fatalf("the decision %+v", d)
	}

	snap, err := s.Approve(ctx, admin, byCall["c3"].ID, noReplay)
	if err != nil || snap.Status != domain.ApprovalApproved {
		t.Fatalf("the approved snapshot %+v %v", snap, err)
	}
	row, _ = s.d.Conversations.Approval(ctx, snap.ID)
	if d = s.decisionOf(ctx, row); len(d.Attachments) != 1 || d.Attachments[0].Name != "snapshot.png" ||
		!strings.HasPrefix(d.Attachments[0].Digest, "sha256:") || d.Attachments[0].URL == "" {
		t.Fatalf("the snapshot's decision %+v", d)
	}

	rejected, err := s.Reject(ctx, admin, byCall["c4"].ID)
	if err != nil || rejected.Status != domain.ApprovalRejected || m.closed.Load() != 1 {
		t.Fatalf("the rejected close %+v %v", rejected, err)
	}
	if err = s.DeleteConnector(ctx, admin, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(ctx, admin, byCall["c5"].ID, noReplay); !errors.Is(err, domain.ErrApprovalConnectorOff) || m.closed.Load() != 1 {
		t.Fatalf("an approval of a removed connector: %v, %d closed", err, m.closed.Load())
	}
	left, err := s.Approvals(ctx, admin, nil, ApprovalQuery{ConversationID: &turn.ConversationID, Status: domain.ApprovalPending})
	if err != nil || len(left) != 1 || left[0].Connector != nil || left[0].Kind != domain.ApprovalMCP {
		t.Fatalf("the approval left %+v %v", left, err)
	}
}
