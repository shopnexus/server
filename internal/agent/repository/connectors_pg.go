package repository

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres"
)

// Connector is an agent_connectors row, with the console agents that have
// it on.
type Connector struct {
	ID          uuid.UUID
	Name        string
	Source      string
	URL         string
	Transport   string
	TokenSealed []byte
	TokenHint   string
	Header      string
	Tools       []ConnectorTool
	Skipped     []ConnectorSkipped
	ToolsOff    []string
	// ToolsBackground are read-only tools whose calls return at once.
	ToolsBackground []string
	Status          string
	Error           string
	CheckedAt       time.Time
	CreatedBy       uuid.UUID
	CreatedAt       time.Time
	UpdatedBy       *uuid.UUID
	UpdatedAt       time.Time
	WriteID         uuid.UUID
	// PluginID is the plugin that owns it, nil for an admin's; Headers are
	// its headers as the plugin gives them, ${VAR}s and all.
	PluginID   *uuid.UUID
	PluginName string
	Headers    []ConnectorHeader
	// Agents have it on: for a plugin's, those the plugin is on for.
	Agents []SkillAgent
}

// ConnectorHeader is a header a plugin's connector sends.
type ConnectorHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ConnectorTool is a server's tool as it was listed.
type ConnectorTool struct {
	Name     string `json:"name"`
	Summary  string `json:"summary"`
	ReadOnly bool   `json:"read_only"`
}

// ConnectorSkipped is a server's tool the agent cannot run, and why.
type ConnectorSkipped struct {
	Name string `json:"name"`
	Why  string `json:"why"`
}

// Connectors keeps the org's connectors and the agents they are on for.
type Connectors interface {
	// Connectors lists the connectors by name; Connector reads one, or
	// ErrNotFound.
	Connectors(ctx context.Context) ([]Connector, error)
	Connector(ctx context.Context, id uuid.UUID) (Connector, error)
	// AgentConnectors lists the connectors agent has on, by name, those of
	// the plugins it has on too.
	AgentConnectors(ctx context.Context, agent uuid.UUID) ([]Connector, error)
	// CreateConnector stores c and e; ErrTaken on another's source.
	CreateConnector(ctx context.Context, c Connector, e audit.Entry) error
	// SaveConnector writes c over the row read with readWriteID, which c's
	// WriteID replaces, and e; ErrConflict when the row changed or is gone.
	SaveConnector(ctx context.Context, c Connector, readWriteID uuid.UUID, e audit.Entry) error
	// DeleteConnector deletes one with the entry e makes of it; ErrNotFound.
	DeleteConnector(ctx context.Context, id uuid.UUID, e func(Connector) audit.Entry) error
	// SetAgentConnector turns a connector on or off for a console agent and
	// says whether that changed anything; the entry is written on a change.
	// ErrNoAgent, or ErrNotFound for the connector.
	SetAgentConnector(ctx context.Context, agent, connector uuid.UUID, on bool, e audit.Entry) (bool, error)
}

type pgConnectors struct{ db *pgxpool.Pool }

// NewConnectors keeps the connectors on db.
func NewConnectors(db *pgxpool.Pool) Connectors { return pgConnectors{db: db} }

const connectorColumns = `k.id, k.display_name, k.source_name, k.url, k.transport, k.token_sealed, k.token_hint,
    k.header_name, k.tools, k.skipped, k.tools_off, k.tools_background, k.connect_status, k.connect_error,
    k.checked_at, k.created_by, k.created_at, k.updated_by, k.updated_at, k.write_id, k.plugin_id,
    COALESCE((SELECT p.name FROM agent.plugins AS p WHERE p.id = k.plugin_id), ''), k.headers,
    COALESCE((SELECT jsonb_agg(jsonb_build_object('id', a.id, 'name', a.display_name) ORDER BY a.display_name)
        FROM agent.ai_agents AS a
        WHERE a.id IN (SELECT x.agent_id FROM agent.ai_agent_connectors AS x WHERE x.connector_id = k.id)
            OR a.id IN (SELECT p.agent_id FROM agent.ai_agent_plugins AS p WHERE p.plugin_id = k.plugin_id)), '[]')`

func scanConnector(r pgx.CollectableRow) (Connector, error) {
	var c Connector
	return c, scanned(r.Scan(&c.ID, &c.Name, &c.Source, &c.URL, &c.Transport, &c.TokenSealed, &c.TokenHint, &c.Header,
		&c.Tools, &c.Skipped, &c.ToolsOff, &c.ToolsBackground, &c.Status, &c.Error, &c.CheckedAt, &c.CreatedBy, &c.CreatedAt, &c.UpdatedBy,
		&c.UpdatedAt, &c.WriteID, &c.PluginID, &c.PluginName, &c.Headers, &c.Agents))
}

func (s pgConnectors) list(ctx context.Context, where string, args pgx.StrictNamedArgs) ([]Connector, error) {
	rows, err := s.db.Query(ctx, `SELECT `+connectorColumns+` FROM agent.connectors AS k `+where+
		` ORDER BY k.display_name, k.id`, args)
	if err != nil {
		return nil, fmt.Errorf("select agent connectors: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanConnector)
	if err != nil {
		return nil, fmt.Errorf("read agent connectors: %w", err)
	}
	return out, nil
}

func (s pgConnectors) Connectors(ctx context.Context) ([]Connector, error) {
	return s.list(ctx, "", pgx.StrictNamedArgs{})
}

func (s pgConnectors) Connector(ctx context.Context, id uuid.UUID) (Connector, error) {
	out, err := s.list(ctx, "WHERE k.id = @id", pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return Connector{}, err
	}
	if len(out) == 0 {
		return Connector{}, ErrNotFound
	}
	return out[0], nil
}

func (s pgConnectors) AgentConnectors(ctx context.Context, agent uuid.UUID) ([]Connector, error) {
	return s.list(ctx, `WHERE k.id IN (SELECT x.connector_id FROM agent.ai_agent_connectors AS x WHERE x.agent_id = @agent)
    OR k.plugin_id IN (SELECT p.plugin_id FROM agent.ai_agent_plugins AS p WHERE p.agent_id = @agent)`,
		pgx.StrictNamedArgs{"agent": agent})
}

func connectorArgs(c Connector) pgx.StrictNamedArgs {
	return pgx.StrictNamedArgs{
		"id": c.ID, "name": c.Name, "source": c.Source, "url": c.URL, "transport": c.Transport, "token": c.TokenSealed,
		"hint": c.TokenHint, "header": c.Header, "tools": nonNil(c.Tools), "skipped": nonNil(c.Skipped),
		"off": nonNil(c.ToolsOff), "background": nonNil(c.ToolsBackground), "status": c.Status, "error": c.Error, "checked": c.CheckedAt, "created_by": c.CreatedBy,
		"created_at": c.CreatedAt, "updated_by": c.UpdatedBy, "updated_at": c.UpdatedAt, "write_id": c.WriteID,
	}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (s pgConnectors) CreateConnector(ctx context.Context, c Connector, e audit.Entry) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`INSERT INTO agent.connectors (id, display_name, source_name, url, transport, token_sealed, token_hint,
    header_name, tools, skipped, tools_off, tools_background, connect_status, connect_error, checked_at, created_by,
    created_at, updated_by, updated_at, write_id)
VALUES (@id, @name, @source, @url, @transport, @token, @hint, @header, @tools, @skipped, @off, @background, @status,
    @error, @checked, @created_by, @created_at, @updated_by, @updated_at, @write_id)
ON CONFLICT (id) DO NOTHING`, connectorArgs(c)).Fn = taken("insert agent connector")
		audit.Queue(b, e)
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("create agent connector: %w", err)
	}
	return nil
}

func (s pgConnectors) SaveConnector(ctx context.Context, c Connector, readWriteID uuid.UUID, e audit.Entry) error {
	args := connectorArgs(c)
	delete(args, "source")
	delete(args, "created_by")
	delete(args, "created_at")
	args["read_write_id"] = readWriteID
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`UPDATE agent.connectors SET display_name = @name, url = @url, transport = @transport,
    token_sealed = @token, token_hint = @hint, header_name = @header, tools = @tools, skipped = @skipped,
    tools_off = @off, tools_background = @background, connect_status = @status, connect_error = @error,
    checked_at = @checked, updated_by = @updated_by, updated_at = @updated_at, write_id = @write_id
WHERE id = @id AND (write_id = @read_write_id OR write_id = @write_id)`, args).Fn = postgres.ExecAs("update agent connector", ErrConflict)
		audit.Queue(b, e)
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("save agent connector: %w", err)
	}
	return nil
}

func (s pgConnectors) DeleteConnector(ctx context.Context, id uuid.UUID, e func(Connector) audit.Entry) error {
	return deleteRow(ctx, s.db, "agent connector", `SELECT `+connectorColumns+` FROM agent.connectors AS k WHERE k.id = @id FOR UPDATE OF k`,
		`DELETE FROM agent.connectors WHERE id = @id`, id, scanConnector, e)
}

func (s pgConnectors) SetAgentConnector(ctx context.Context, agent, connector uuid.UUID, on bool, e audit.Entry) (bool, error) {
	return setAgentLink(ctx, s.db, "connector", "agent.connectors", "agent.ai_agent_connectors", "connector_id", agent, connector, on, nil, e)
}
