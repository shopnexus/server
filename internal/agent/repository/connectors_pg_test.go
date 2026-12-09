package repository_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A connector saves under the write it read, a retry of the same write
// goes through, its source is one per org, an agent turns it on once, and
// an approval keeps its source once the connector is removed.
func TestConnectorsWriteIDAndAgents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	member, conversation, turn := uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
	for _, q := range []struct {
		sql  string
		args pgx.StrictNamedArgs
	}{
		{
			`INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
    credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Minh', 'admin', 'active', 'x', false, 1, 0, @at, @at, @m)`,
			pgx.StrictNamedArgs{"m": member, "email": member.String() + "@console.test", "at": now},
		},
		{
			`INSERT INTO agent_conversations (id, member_id, created_at, updated_at, last_activity_at) VALUES (@c, @m, @at, @at, @at)`,
			pgx.StrictNamedArgs{"c": conversation, "m": member, "at": now},
		},
		{
			`INSERT INTO agent_turns (id, conversation_id, member_id, agent_id, agent_name, model, capabilities, member_role, status,
    started_at, run_started_at, deadline_at)
VALUES (@t, @c, @m, @a, 'Console assistant', 'm', '{}', 'admin', 'succeeded', @at, @at, @at)`,
			pgx.StrictNamedArgs{"t": turn, "c": conversation, "m": member, "a": domain.ConsoleAssistant, "at": now},
		},
	} {
		if _, err := db.Exec(ctx, q.sql, q.args); err != nil {
			t.Fatal(err)
		}
	}
	s := repository.NewConnectors(db)
	entry := audit.Entry{Actor: audit.ByCLI("test"), Action: audit.AIConnectorCreate, Target: audit.AIConnector(uuid.NewV7()), At: now}
	c := repository.Connector{
		ID: uuid.NewV7(), Name: "CRM", Source: "crm", URL: "https://crm.example/mcp", Transport: domain.TransportHTTP,
		Tools: []repository.ConnectorTool{{Name: "find", Summary: "Find.", ReadOnly: true}}, ToolsOff: []string{},
		ToolsBackground: []string{}, Status: domain.ConnectorConnected, CheckedAt: now, CreatedBy: member, CreatedAt: now, UpdatedAt: now,
		WriteID: uuid.NewV7(),
	}
	if err := s.CreateConnector(ctx, c, entry); err != nil {
		t.Fatal(err)
	}
	twin := c
	twin.ID, twin.Name = uuid.NewV7(), "Crm"
	if err := s.CreateConnector(ctx, twin, entry); !errors.Is(err, repository.ErrTaken) {
		t.Fatalf("a second connector of source crm: %v", err)
	}

	read := c.WriteID
	c.Name, c.ToolsBackground, c.WriteID = "CRM tools", []string{"find"}, uuid.NewV7()
	if err := s.SaveConnector(ctx, c, read, entry); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveConnector(ctx, c, read, entry); err != nil {
		t.Fatalf("the same write again: %v", err)
	}
	stale := c
	stale.WriteID = uuid.NewV7()
	if err := s.SaveConnector(ctx, stale, read, entry); !errors.Is(err, repository.ErrConflict) {
		t.Fatalf("a write over a row that moved on: %v", err)
	}

	for i, want := range []bool{true, false} {
		if changed, err := s.SetAgentConnector(ctx, domain.ConsoleAssistant, c.ID, true, entry); err != nil || changed != want {
			t.Fatalf("turn on #%d: changed %v, %v", i, changed, err)
		}
	}
	if _, err := s.SetAgentConnector(ctx, uuid.NewV7(), c.ID, true, entry); !errors.Is(err, repository.ErrNoAgent) {
		t.Fatalf("an agent that is none: %v", err)
	}
	on, err := s.AgentConnectors(ctx, domain.ConsoleAssistant)
	if err != nil || len(on) != 1 || on[0].Name != "CRM tools" || len(on[0].Agents) != 1 || len(on[0].Tools) != 1 ||
		!slices.Equal(on[0].ToolsBackground, []string{"find"}) {
		t.Fatalf("the agent's connectors %+v %v", on, err)
	}

	conversations := repository.NewConversations(db, nil)
	approval := repository.Approval{
		ID: uuid.NewV7(), ConversationID: conversation, TurnID: turn, MemberID: member, Operation: "close",
		Headers: map[string]string{}, Body: json.RawMessage(`{}`), CallID: "call-1", CallInput: json.RawMessage(`{}`),
		Kind: domain.ApprovalMCP, ConnectorID: &c.ID, CallSource: c.Source, CreatedAt: now,
	}
	if err = conversations.AddApproval(ctx, approval); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteConnector(ctx, c.ID, func(repository.Connector) audit.Entry { return entry }); err != nil {
		t.Fatal(err)
	}
	got, err := conversations.Approval(ctx, approval.ID)
	if err != nil || got.Kind != domain.ApprovalMCP || got.ConnectorID != nil || got.ConnectorName != nil || got.CallSource != "crm" {
		t.Fatalf("the approval of a removed connector %+v %v", got, err)
	}
	if _, err = s.Connector(ctx, c.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("a removed connector: %v", err)
	}
}
