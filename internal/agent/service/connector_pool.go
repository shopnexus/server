package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
	"uuid"

	"github.com/den-agent/den/client"
	"github.com/den-agent/den/client/mcpsource"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
)

// connectorPool keeps an MCP session per connector on this replica, with
// the source built on it, so a turn lists the tools once per session. A
// session no turn used for domain.SessionIdleFor is closed, so one of a
// connector changed or removed on another replica does not stay open.
type connectorPool struct {
	mu    sync.Mutex
	slots map[uuid.UUID]*connectorSlot
}

// connectorSlot is one connector's session, for the version of the row
// (updated_at) it was opened for. A slot out of the pool is closed for good.
type connectorSlot struct {
	used time.Time // guarded by the pool's mu

	mu      sync.Mutex
	closed  bool
	version time.Time
	session *mcp.ClientSession
	source  *client.Source
}

func newConnectorPool() *connectorPool {
	return &connectorPool{slots: map[uuid.UUID]*connectorSlot{}}
}

// slot is id's slot, used at now; it takes the idle slots out of the pool
// and closes them in the background, since a close may wait on a server.
func (p *connectorPool) slot(id uuid.UUID, now time.Time) *connectorSlot {
	p.mu.Lock()
	defer p.mu.Unlock()
	var idle []*connectorSlot
	for other, sl := range p.slots {
		if other != id && now.Sub(sl.used) > domain.SessionIdleFor {
			idle = append(idle, sl)
			delete(p.slots, other)
		}
	}
	if len(idle) > 0 {
		go func() {
			for _, sl := range idle {
				sl.shut()
			}
		}()
	}
	sl, ok := p.slots[id]
	if !ok {
		sl = &connectorSlot{}
		p.slots[id] = sl
	}
	sl.used = now
	return sl
}

// drop closes a connector's session, for a change or a removal.
func (p *connectorPool) drop(id uuid.UUID) {
	p.mu.Lock()
	sl, ok := p.slots[id]
	delete(p.slots, id)
	p.mu.Unlock()
	if ok {
		sl.shut()
	}
}

// closeAll closes every session, when the replica stops.
func (p *connectorPool) closeAll() {
	p.mu.Lock()
	ids := make([]uuid.UUID, 0, len(p.slots))
	for id := range p.slots {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	for _, id := range ids {
		p.drop(id)
	}
}

// shut closes a slot taken out of the pool: a caller that holds it takes a
// fresh one.
func (sl *connectorSlot) shut() {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.closed = true
	sl.close()
}

func (sl *connectorSlot) close() {
	if sl.session != nil {
		_ = sl.session.Close()
	}
	sl.session, sl.source = nil, nil
}

// lockedSlot is id's slot in the pool, locked: one dropped between the
// lookup and the lock is passed over for the fresh one.
func (s *Agent) lockedSlot(id uuid.UUID) *connectorSlot {
	for {
		sl := s.pool.slot(id, s.d.Now())
		sl.mu.Lock()
		if !sl.closed {
			return sl
		}
		sl.mu.Unlock()
	}
}

// connectorSource is c's source on the pool's session: a kept one that
// answers a ping, else one connected anew within connectFor.
func (s *Agent) connectorSource(ctx context.Context, c repository.Connector, connectFor time.Duration) (*client.Source, error) {
	sl := s.lockedSlot(c.ID)
	defer sl.mu.Unlock()
	if sl.session != nil && sl.version.Equal(c.UpdatedAt) {
		pingCtx, cancel := context.WithTimeout(ctx, domain.PingFor)
		err := sl.session.Ping(pingCtx, nil)
		cancel()
		if err == nil {
			return sl.source, nil
		}
	}
	sl.close()
	ctx, cancel := context.WithTimeout(ctx, connectFor)
	defer cancel()
	session, err := s.openSession(ctx, c, nil)
	if err != nil {
		return nil, err
	}
	src, _, err := mcpsource.New(ctx, c.Source, session, mcpsource.Gate(s.connectorGate(c)), mcpsource.Upload(s.uploadResult),
		mcpsource.Background(c.ToolsBackground...))
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("list the tools: %w", err)
	}
	sl.version, sl.session, sl.source = c.UpdatedAt, session, src
	return src, nil
}

// connectorSources are the sources of the connectors agent has on that
// connected, each with its tools that are on. One that cannot be reached
// now is left out of the turn, which goes on without it.
func (s *Agent) connectorSources(ctx context.Context, agent uuid.UUID) []*client.Source {
	rows, err := s.d.Connectors.AgentConnectors(ctx, agent)
	if err != nil {
		s.d.Log.WarnContext(ctx, "agent: read the agent's connectors", "agent_id", agent, "err", err)
		return nil
	}
	rows = slices.DeleteFunc(rows, func(c repository.Connector) bool { return c.Status != domain.ConnectorConnected })
	out := make([]*client.Source, len(rows))
	var wg sync.WaitGroup
	for i := range rows {
		wg.Go(func() {
			c := rows[i]
			src, err := s.connectorSource(ctx, c, domain.TurnConnectFor)
			if err != nil {
				s.d.Log.WarnContext(ctx, "agent: a connector is left out of the turn", "connector_id", c.ID, "err", err)
				return
			}
			out[i] = src.Only(toolsOn(c)...)
		})
	}
	wg.Wait()
	return slices.DeleteFunc(out, func(src *client.Source) bool { return src == nil })
}

// toolsOn is the names of c's listed tools that are on.
func toolsOn(c repository.Connector) []string {
	var out []string
	for _, t := range c.Tools {
		if !slices.Contains(c.ToolsOff, t.Name) {
			out = append(out, t.Name)
		}
	}
	return out
}

// approvedKey marks the ctx of a call a member approved, which the gate
// lets through and whose files the run keeps.
type approvedKey struct{}

// approvedRun is an approved call as it runs: whose it is, and the files
// its result gave.
type approvedRun struct {
	conversation, member uuid.UUID
	mu                   sync.Mutex
	files                map[string]repository.ResultFile // by URL
}

func approvedOf(ctx context.Context) *approvedRun {
	if r, ok := ctx.Value(approvedKey{}).(*approvedRun); ok {
		return r
	}
	return nil
}

// connectorGate runs a call of c's tool at once when both the server and
// c's listing mark the tool read-only, or the call was approved. Any other
// waits for a member: it is stored as a pending approval on the turn,
// which the turn's stream shows, and the call ends as awaiting.
func (s *Agent) connectorGate(c repository.Connector) func(context.Context, *mcp.Tool, json.RawMessage) error {
	return func(ctx context.Context, t *mcp.Tool, input json.RawMessage) error {
		if approvedOf(ctx) != nil {
			return nil
		}
		listed := slices.ContainsFunc(c.Tools, func(x repository.ConnectorTool) bool { return x.Name == t.Name && x.ReadOnly })
		if listed && t.Annotations != nil && t.Annotations.ReadOnlyHint {
			return nil
		}
		call := client.CallOf(ctx)
		turnID, err := uuid.Parse(call.TurnID)
		if err != nil {
			return errors.New("the call has no turn to ask a member on")
		}
		turn, err := s.d.Conversations.Turn(ctx, turnID)
		if err != nil {
			s.d.Log.ErrorContext(ctx, "agent: read the turn of a connector's call", "turn_id", turnID, "err", err)
			return errors.New("the change could not be held for approval; try again later")
		}
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		name := c.Name
		a := repository.Approval{
			ID: uuid.NewV7(), ConversationID: turn.ConversationID, TurnID: turn.ID, MemberID: turn.MemberID,
			Operation: t.Name, Headers: map[string]string{}, Body: input, Status: domain.ApprovalPending,
			CallID: call.ID, CallInput: input, Kind: domain.ApprovalMCP, ConnectorID: &c.ID, ConnectorName: &name,
			CallSource: c.Source, CreatedAt: s.d.Now().UTC().Truncate(time.Microsecond),
		}
		if err = s.d.Conversations.AddApproval(ctx, a); err != nil {
			s.d.Log.ErrorContext(ctx, "agent: hold a connector's call", "turn_id", turnID, "err", err)
			return errors.New("the change could not be held for approval; try again later")
		}
		s.noteApproval(ctx, approvalView(a))
		out, _ := json.Marshal(map[string]uuid.UUID{"approval_id": a.ID})
		return client.Awaiting(out)
	}
}

// uploadResult keeps a file a connector's tool returned as a file of the
// call's conversation and gives the runtime a URL to fetch it from.
func (s *Agent) uploadResult(ctx context.Context, name, mediaType string, data []byte) (string, error) {
	run := approvedOf(ctx)
	var conversation, member uuid.UUID
	if run != nil {
		conversation, member = run.conversation, run.member
	} else {
		turnID, err := uuid.Parse(client.CallOf(ctx).TurnID)
		if err != nil {
			return "", errors.New("the call has no turn")
		}
		turn, err := s.d.Conversations.Turn(ctx, turnID)
		if err != nil {
			return "", fmt.Errorf("read the call's turn: %w", err)
		}
		conversation, member = turn.ConversationID, turn.MemberID
	}
	if len(data) == 0 || len(data) > domain.MaxSentFileBytes {
		return "", fmt.Errorf("a file is 1 byte to %d MB", domain.MaxSentFileBytes>>20)
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	id, fname := uuid.NewV7(), cmpName(fileName(name))
	key := "agent-files/" + id.String()
	if err := s.d.Objects.Put(ctx, key, mediaType, bytes.NewReader(data), int64(len(data))); err != nil {
		return "", fmt.Errorf("store a result's file: %w", err)
	}
	sum := sha256.Sum256(data)
	err := s.d.Files.AddResultFile(ctx, repository.File{
		ID: id, MemberID: member, ConversationID: &conversation, Name: fname, ContentType: mediaType,
		Size: int64(len(data)), SHA256: sum[:], ObjectKey: key, CreatedAt: s.d.Now().UTC().Truncate(time.Microsecond),
	})
	if err != nil {
		if delErr := s.d.Objects.Delete(context.WithoutCancel(ctx), key); delErr != nil {
			s.d.Log.WarnContext(ctx, "agent: delete a result's file the row does not hold", "key", key, "err", delErr)
		}
		return "", fmt.Errorf("record a result's file: %w", err)
	}
	url, err := s.d.Objects.PresignInternalGet(ctx, key, fileURLFor)
	if err != nil {
		return "", fmt.Errorf("presign a result's file: %w", err)
	}
	if run != nil {
		run.mu.Lock()
		run.files[url] = repository.ResultFile{Name: fname, Key: key, Digest: "sha256:" + hex.EncodeToString(sum[:])}
		run.mu.Unlock()
	}
	return url, nil
}

// cmpName is name, or "file" when nothing of it is left.
func cmpName(name string) string {
	if name == "" {
		return "file"
	}
	return name
}
