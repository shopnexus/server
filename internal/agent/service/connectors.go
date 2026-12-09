package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/den-agent/den/client/mcpsource"
	"github.com/den-agent/den/plugin"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/authn"
)

// ConnectorView is the AIConnector schema.
type ConnectorView struct {
	ID        uuid.UUID                     `json:"id"`
	Name      string                        `json:"name"`
	Source    string                        `json:"source"`
	URL       string                        `json:"url"`
	Transport string                        `json:"transport"`
	Header    string                        `json:"header"`
	HasToken  bool                          `json:"has_token"`
	TokenHint string                        `json:"token_hint,omitempty"`
	Status    string                        `json:"status"`
	Error     string                        `json:"error,omitempty"`
	CheckedAt time.Time                     `json:"checked_at"`
	Tools     []ConnectorTool               `json:"tools"`
	Skipped   []repository.ConnectorSkipped `json:"skipped"`
	Agents    []repository.SkillAgent       `json:"agents"`
	Plugin    *ConnectorPlugin              `json:"plugin,omitempty"`
	CreatedBy uuid.UUID                     `json:"created_by"`
	CreatedAt time.Time                     `json:"created_at"`
	UpdatedBy *uuid.UUID                    `json:"updated_by,omitempty"`
	UpdatedAt time.Time                     `json:"updated_at"`
}

// ConnectorPlugin is the AIConnectorPlugin schema: the plugin that owns a
// connector.
type ConnectorPlugin struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// ConnectorTool is the AIConnectorTool schema.
type ConnectorTool struct {
	Name       string `json:"name"`
	Summary    string `json:"summary"`
	ReadOnly   bool   `json:"read_only"`
	On         bool   `json:"on"`
	Background bool   `json:"background"`
}

// ConnectorList is the AIConnectorList schema.
type ConnectorList struct {
	Items []ConnectorView `json:"items"`
}

// NewConnector is the AIConnectorNew schema.
type NewConnector struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Transport string `json:"transport"`
	Token     string `json:"token"`
	Header    string `json:"header"`
}

// ConnectorPatch is the AIConnectorPatch schema.
type ConnectorPatch struct {
	Name            *string   `json:"name,omitempty"`
	URL             *string   `json:"url,omitempty"`
	Transport       *string   `json:"transport,omitempty"`
	Token           *string   `json:"token,omitempty"`
	Header          *string   `json:"header,omitempty"`
	ToolsOff        *[]string `json:"tools_off,omitempty"`
	ToolsBackground *[]string `json:"tools_background,omitempty"`
}

func connectorView(c repository.Connector) ConnectorView {
	tools := make([]ConnectorTool, 0, len(c.Tools))
	for _, t := range c.Tools {
		tools = append(tools, ConnectorTool{
			Name: t.Name, Summary: t.Summary, ReadOnly: t.ReadOnly, On: !slices.Contains(c.ToolsOff, t.Name),
			Background: slices.Contains(backgroundOn(c), t.Name),
		})
	}
	v := ConnectorView{
		ID: c.ID, Name: c.Name, Source: c.Source, URL: c.URL, Transport: c.Transport, Header: c.Header,
		HasToken: c.TokenSealed != nil, TokenHint: c.TokenHint, Status: c.Status, Error: c.Error, CheckedAt: c.CheckedAt, Tools: tools,
		Skipped: nonNil(c.Skipped), Agents: nonNil(c.Agents), CreatedBy: c.CreatedBy, CreatedAt: c.CreatedAt,
		UpdatedBy: c.UpdatedBy, UpdatedAt: c.UpdatedAt,
	}
	if c.PluginID != nil {
		v.Plugin = &ConnectorPlugin{ID: *c.PluginID, Name: c.PluginName}
	}
	return v
}

// Connectors lists the org's connectors by name, each with the agents it
// is on for.
//
// UC-MOD-12.
func (s *Agent) Connectors(ctx context.Context) (ConnectorList, error) {
	rows, err := s.d.Connectors.Connectors(ctx)
	if err != nil {
		return ConnectorList{}, fmt.Errorf("list the connectors: %w", err)
	}
	out := ConnectorList{Items: make([]ConnectorView, 0, len(rows))}
	for i := range rows {
		out.Items = append(out.Items, connectorView(rows[i]))
	}
	return out, nil
}

// Connector reads one connector.
//
// UC-MOD-12.
func (s *Agent) Connector(ctx context.Context, id uuid.UUID) (ConnectorView, error) {
	c, err := s.connectorOf(ctx, id)
	if err != nil {
		return ConnectorView{}, err
	}
	return connectorView(c), nil
}

func (s *Agent) connectorOf(ctx context.Context, id uuid.UUID) (repository.Connector, error) {
	c, err := s.d.Connectors.Connector(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.Connector{}, domain.ErrConnectorNotFound
	}
	if err != nil {
		return repository.Connector{}, fmt.Errorf("read the connector: %w", err)
	}
	return c, nil
}

// CreateConnector adds a remote MCP server for the org, on for no agent:
// it connects and lists the tools at once, and saves the connector however
// that went, with its status.
//
// UC-MOD-12.
func (s *Agent) CreateConnector(ctx context.Context, caller authn.ConsoleMember, in NewConnector) (ConnectorView, error) {
	// The source the name gives, which no built-in command has.
	src := domain.SourceName(in.Name)
	if err := domain.CheckSource(src); err != nil {
		return ConnectorView{}, err
	}
	if err := domain.CheckURL(in.URL); err != nil {
		return ConnectorView{}, err
	}
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	c := repository.Connector{
		ID: uuid.NewV7(), Name: strings.TrimSpace(in.Name), Source: src, URL: in.URL, Transport: in.Transport,
		Header: in.Header, ToolsOff: []string{}, ToolsBackground: []string{}, CreatedBy: caller.MemberID, CreatedAt: now,
		UpdatedAt: now, WriteID: uuid.NewV7(),
	}
	s.setToken(&c, in.Token)
	// Connect and list; a failure is the connector's status.
	s.probe(ctx, &c, now, nil)
	err := s.d.Connectors.CreateConnector(ctx, c, audit.Entry{
		Actor: audit.ByMember(caller), Action: audit.AIConnectorCreate, Target: audit.AIConnector(c.ID),
		Details: map[string]any{"name": c.Name, "source": c.Source, "url": c.URL, "transport": c.Transport, "status": c.Status},
		At:      now,
	})
	switch {
	case errors.Is(err, repository.ErrTaken):
		return ConnectorView{}, domain.ErrConnectorTaken
	case err != nil:
		return ConnectorView{}, fmt.Errorf("create the connector: %w", err)
	}
	return s.Connector(ctx, c.ID)
}

// UpdateConnector changes a connector: a new address or credentials
// connect and list again; tools_off must name listed tools, and
// tools_background listed read-only ones.
//
// UC-MOD-12.
func (s *Agent) UpdateConnector(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, in ConnectorPatch,
) (ConnectorView, error) {
	c, err := s.connectorOf(ctx, id)
	if err != nil {
		return ConnectorView{}, err
	}
	if c.PluginID != nil && (in.Name != nil || in.URL != nil || in.Transport != nil || in.Header != nil || in.Token != nil) {
		return ConnectorView{}, domain.ErrConnectorPluginOwned
	}
	read := c.WriteID
	details := map[string]any{"name": c.Name}
	reconnect := false
	if in.Name != nil {
		if c.Name = strings.TrimSpace(*in.Name); c.Name == "" {
			return ConnectorView{}, domain.ErrConnectorInvalid.WithField("name", apperr.Required, "the name is blank")
		}
		details["name"] = c.Name
	}
	if in.URL != nil && *in.URL != c.URL {
		if err = domain.CheckURL(*in.URL); err != nil {
			return ConnectorView{}, err
		}
		c.URL, reconnect, details["url"] = *in.URL, true, *in.URL
	}
	if in.Transport != nil && *in.Transport != c.Transport {
		c.Transport, reconnect, details["transport"] = *in.Transport, true, *in.Transport
	}
	if in.Header != nil && *in.Header != c.Header {
		c.Header, reconnect, details["header"] = *in.Header, true, *in.Header
	}
	if in.Token != nil {
		s.setToken(&c, *in.Token)
		reconnect, details["token"] = true, "changed"
	}
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	if reconnect {
		s.probe(ctx, &c, now, nil)
		details["status"] = c.Status
	}
	// The tool lists name tools of the list as it is now, relisted or not;
	// a change waits for a member, so only a read-only tool runs in the background.
	var bad *apperr.Error
	if in.ToolsOff != nil {
		if unknown := slices.DeleteFunc(slices.Clone(*in.ToolsOff), func(name string) bool { return listed(c, name, false) }); len(unknown) > 0 {
			bad = cmp.Or(bad, domain.ErrConnectorInvalid).WithField("tools_off", apperr.Unknown, "no such tool: "+strings.Join(unknown, ", "))
		}
		c.ToolsOff = slices.Compact(slices.Sorted(slices.Values(*in.ToolsOff)))
		details["tools_off"] = c.ToolsOff
	}
	if in.ToolsBackground != nil {
		var unknown, changes []string
		for _, name := range *in.ToolsBackground {
			switch {
			case !listed(c, name, false):
				unknown = append(unknown, name)
			case !listed(c, name, true):
				changes = append(changes, name)
			default:
			}
		}
		switch {
		case len(unknown) > 0:
			problem := "no such tool: " + strings.Join(unknown, ", ")
			if len(changes) > 0 {
				problem += "; not read-only: " + strings.Join(changes, ", ")
			}
			bad = cmp.Or(bad, domain.ErrConnectorInvalid).WithField("tools_background", apperr.Unknown, problem)
		case len(changes) > 0:
			bad = cmp.Or(bad, domain.ErrConnectorInvalid).WithField("tools_background", apperr.NotAllowed,
				"only a read-only tool runs in the background: "+strings.Join(changes, ", "))
		default:
		}
		c.ToolsBackground = slices.Compact(slices.Sorted(slices.Values(*in.ToolsBackground)))
	}
	if bad != nil {
		return ConnectorView{}, bad
	}
	// A tool turned off leaves the background.
	had := len(c.ToolsBackground)
	c.ToolsBackground = slices.DeleteFunc(c.ToolsBackground, func(name string) bool { return slices.Contains(c.ToolsOff, name) })
	if in.ToolsBackground != nil || len(c.ToolsBackground) != had {
		details["tools_background"] = c.ToolsBackground
	}
	return s.saveConnector(ctx, caller, c, read, audit.AIConnectorUpdate, details, now)
}

// RefreshConnector connects to a connector again and lists its tools; a
// failure is its status, not an error.
//
// UC-MOD-12.
func (s *Agent) RefreshConnector(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (ConnectorView, error) {
	c, err := s.connectorOf(ctx, id)
	if err != nil {
		return ConnectorView{}, err
	}
	read, now := c.WriteID, s.d.Now().UTC().Truncate(time.Microsecond)
	s.probe(ctx, &c, now, nil)
	return s.saveConnector(ctx, caller, c, read, audit.AIConnectorRefresh,
		map[string]any{"name": c.Name, "status": c.Status}, now)
}

func (s *Agent) saveConnector(ctx context.Context, caller authn.ConsoleMember, c repository.Connector, read uuid.UUID,
	action audit.ActionKind, details map[string]any, now time.Time,
) (ConnectorView, error) {
	by := caller.MemberID
	c.UpdatedBy, c.UpdatedAt, c.WriteID = &by, now, uuid.NewV7()
	err := s.d.Connectors.SaveConnector(ctx, c, read, audit.Entry{
		Actor: audit.ByMember(caller), Action: action, Target: audit.AIConnector(c.ID), Details: details, At: now,
	})
	if errors.Is(err, repository.ErrConflict) {
		return ConnectorView{}, apperr.ErrTryAgain
	}
	if err != nil {
		return ConnectorView{}, fmt.Errorf("save the connector: %w", err)
	}
	s.pool.drop(c.ID)
	return s.Connector(ctx, c.ID)
}

// DeleteConnector removes a connector from the org and its agents; a
// plugin's goes with its plugin.
//
// UC-MOD-12.
func (s *Agent) DeleteConnector(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error {
	c, err := s.connectorOf(ctx, id)
	if err != nil {
		return err
	}
	if c.PluginID != nil {
		return domain.ErrConnectorPluginOwned
	}
	now := s.d.Now().UTC()
	err = s.d.Connectors.DeleteConnector(ctx, id, func(c repository.Connector) audit.Entry {
		return audit.Entry{
			Actor: audit.ByMember(caller), Action: audit.AIConnectorDelete, Target: audit.AIConnector(c.ID),
			Details: map[string]any{"name": c.Name, "source": c.Source}, At: now,
		}
	})
	if errors.Is(err, repository.ErrNotFound) {
		return domain.ErrConnectorNotFound
	}
	if err != nil {
		return fmt.Errorf("delete the connector: %w", err)
	}
	s.pool.drop(id)
	return nil
}

// SetAgentConnector turns a connector on or off for a console agent, from
// its next turn; a plugin's is on for its plugin's agents.
//
// UC-MOD-12.
func (s *Agent) SetAgentConnector(ctx context.Context, caller authn.ConsoleMember, connector, agent uuid.UUID, on bool,
) (ConnectorView, error) {
	c, err := s.connectorOf(ctx, connector)
	if err != nil {
		return ConnectorView{}, err
	}
	if c.PluginID != nil {
		return ConnectorView{}, domain.ErrConnectorPluginOwned
	}
	a, err := s.d.Settings.Agent(ctx, agent)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && a.Kind != domain.AgentConsole) {
		return ConnectorView{}, domain.ErrAgentNotFound
	}
	if err != nil {
		return ConnectorView{}, fmt.Errorf("read the agent: %w", err)
	}
	action := audit.AIConnectorDisable
	if on {
		action = audit.AIConnectorEnable
	}
	_, err = s.d.Connectors.SetAgentConnector(ctx, agent, connector, on, audit.Entry{
		Actor: audit.ByMember(caller), Action: action, Target: audit.AIConnector(c.ID),
		Details: map[string]any{"name": c.Name, "agent_id": agent, "agent_name": a.Name}, At: s.d.Now().UTC(),
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return ConnectorView{}, domain.ErrConnectorNotFound
	case errors.Is(err, repository.ErrNoAgent):
		return ConnectorView{}, domain.ErrAgentNotFound
	case err != nil:
		return ConnectorView{}, fmt.Errorf("set the agent's connector: %w", err)
	}
	return s.Connector(ctx, connector)
}

// setToken seals token as c's, sealed to c's id; "" removes it.
func (s *Agent) setToken(c *repository.Connector, token string) {
	c.TokenSealed, c.TokenHint = nil, ""
	if token != "" {
		c.TokenSealed, c.TokenHint = s.d.Box.Seal([]byte(token), tokenAAD(c.ID)), domain.TokenHint(token)
	}
}

func tokenAAD(id uuid.UUID) []byte { return []byte(id.String() + "token") }

// openSession connects to c's server through the client that reaches
// only public addresses. Its headers are templates the transport fills:
// an admin's connector's with its token, a plugin's with the plugin's
// settings and secrets, vars when given, else as stored; a value itself
// is never expanded.
func (s *Agent) openSession(ctx context.Context, c repository.Connector, vars map[string]string) (*mcp.ClientSession, error) {
	headers := map[string]string{}
	switch {
	case c.PluginID != nil:
		if vars == nil {
			var err error
			if vars, err = s.pluginVarsOf(ctx, *c.PluginID); err != nil {
				return nil, err
			}
		}
		for _, h := range c.Headers {
			headers[h.Name] = h.Value
		}
	case c.TokenSealed != nil:
		open, err := s.d.Box.Open(c.TokenSealed, tokenAAD(c.ID))
		if err != nil {
			return nil, fmt.Errorf("open the connector's token: %w", err)
		}
		vars = map[string]string{"TOKEN": string(open)}
		if c.Header == "" {
			headers["Authorization"] = "Bearer ${TOKEN}"
		} else {
			headers[c.Header] = "${TOKEN}"
		}
	default:
		vars = nil
	}
	lookup := func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
	t, err := mcpsource.Transport(ctx, plugin.MCPServer{Name: c.Source, Transport: c.Transport, URL: c.URL, Headers: headers},
		mcpsource.Options{HTTP: s.d.MCPHTTP, Vars: lookup})
	if err != nil {
		return nil, fmt.Errorf("the connector's transport: %w", err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "console-agent", Version: "1"}, nil).Connect(ctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return session, nil
}

// listed says whether c lists a tool called name, read-only when readOnly.
func listed(c repository.Connector, name string, readOnly bool) bool {
	return slices.ContainsFunc(c.Tools, func(t repository.ConnectorTool) bool { return t.Name == name && (t.ReadOnly || !readOnly) })
}

// backgroundOn is c's tools_background that are listed read-only and on.
func backgroundOn(c repository.Connector) []string {
	return slices.DeleteFunc(slices.Clone(c.ToolsBackground), func(name string) bool {
		return !listed(c, name, true) || slices.Contains(c.ToolsOff, name)
	})
}

// probe connects to c's server and lists its tools into c, with its
// status: tools_off keeps only listed names, tools_background only listed
// read-only ones. vars are a plugin's, as openSession takes them.
func (s *Agent) probe(ctx context.Context, c *repository.Connector, now time.Time, vars map[string]string) {
	c.CheckedAt = now
	tools, skipped, err := s.listTools(ctx, *c, vars)
	if err != nil {
		c.Status, c.Error = domain.ConnectorFailed, clipError(err.Error())
		return
	}
	c.Status, c.Error, c.Tools, c.Skipped = domain.ConnectorConnected, "", tools, skipped
	c.ToolsOff = slices.DeleteFunc(slices.Clone(c.ToolsOff), func(name string) bool { return !listed(*c, name, false) })
	c.ToolsBackground = slices.DeleteFunc(slices.Clone(c.ToolsBackground), func(name string) bool { return !listed(*c, name, true) })
}

// listTools lists the tools of c's server as den takes them, and those it
// skips, within domain.ConnectFor.
func (s *Agent) listTools(ctx context.Context, c repository.Connector, vars map[string]string,
) ([]repository.ConnectorTool, []repository.ConnectorSkipped, error) {
	ctx, cancel := context.WithTimeout(ctx, domain.ConnectFor)
	defer cancel()
	session, err := s.openSession(ctx, c, vars)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = session.Close() }()
	_, skipped, err := mcpsource.New(ctx, c.Source, session)
	if err != nil {
		return nil, nil, fmt.Errorf("list the tools: %w", err)
	}
	out := []repository.ConnectorSkipped{}
	for _, k := range skipped {
		out = append(out, repository.ConnectorSkipped{Name: k.Tool, Why: k.Why})
	}
	tools := []repository.ConnectorTool{}
	for t, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, nil, fmt.Errorf("list the tools: %w", err)
		}
		if slices.ContainsFunc(out, func(k repository.ConnectorSkipped) bool { return k.Name == t.Name }) {
			continue
		}
		tools = append(tools, repository.ConnectorTool{
			Name: t.Name, Summary: toolSummary(t), ReadOnly: t.Annotations != nil && t.Annotations.ReadOnlyHint,
		})
	}
	return tools, out, nil
}

// maxToolSummary is the most a tool's summary in the settings shows.
const maxToolSummary = 200

// toolSummary is the first line of a tool's description, or its title.
func toolSummary(t *mcp.Tool) string {
	line, _, _ := strings.Cut(strings.TrimSpace(cmp.Or(strings.TrimSpace(t.Description), t.Title)), "\n")
	return clip(line, maxToolSummary)
}

// maxConnectError is the most of an error a connector keeps.
const maxConnectError = 500

func clipError(text string) string { return clip(text, maxConnectError) }
