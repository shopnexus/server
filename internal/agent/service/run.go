package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/den-agent/den/agent"
	"github.com/den-agent/den/api"
	"github.com/den-agent/den/client"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
)

// run is a run of a turn about to start: the turn running, its agent and
// route, its token, and the messages that join the history first.
type run struct {
	turn         repository.Turn
	conversation repository.Conversation
	agent        repository.Agent
	route        gatewayRoute
	token        string
	first        []json.RawMessage
	// attachments are the files of the first message, which the runtime
	// fetches into the workspace.
	attachments []api.Attachment
	// decisions are the outcomes of the changes the agent asked for,
	// decided since it last worked, which the runtime tells it of first.
	decisions []api.Decision
	reported  []uuid.UUID
	by        uuid.UUID
	resumed   bool
	// compact asks the runtime for a compaction instead of an answer.
	compact *api.Compact
	// kit is the turn's skills and plugins (turnKitOf).
	kit turnKit
}

// sees says whether every model of a's route, its fallbacks too, has the
// Vision tag, so the turn may show the model images. A failed read says
// no: the turn goes on without images.
func (s *Agent) sees(ctx context.Context, a repository.Agent) bool {
	tags, err := s.d.Settings.ModelTags(ctx)
	if err != nil {
		s.d.Log.WarnContext(ctx, "agent: read the model tags for vision", "err", err)
		return false
	}
	for _, ref := range append([]domain.ModelRef{a.Model}, a.Fallbacks...) {
		if !slices.Contains(tags[ref], domain.TagVision) {
			return false
		}
	}
	return true
}

// start sends a run to the runtime over the conversation's history and
// r.first, with the tools the turn may call, and the member's memory notes
// on r.first's message when the agent keeps notes, and r.skills. A host the run's web
// searches found is reached without asking while the turn holds no
// secret. Once the runtime takes
// it, r.first joins the history and the run's stream is followed in the
// background until it ends, which runs the turn's calls meanwhile; an
// error means the run did not start.
func (s *Agent) start(ctx context.Context, r run) error {
	req, err := s.request(ctx, r.conversation.ID, r.agent, r.route, r.first)
	if err != nil {
		return err
	}
	ws, err := s.workspaceOf(ctx, r.conversation.ID, r.turn.DeadlineAt)
	if err != nil {
		return domain.ErrUnavailable.WithCause(err)
	}
	secrets, err := s.secretsOf(ctx, r.conversation.ID, r.kit.rows)
	if err != nil {
		return err
	}
	guardrails, err := s.Guardrails(ctx)
	if err != nil {
		return err
	}
	req.TurnID, req.Deadline, req.Workspace, req.Secrets = r.turn.ID.String(), r.turn.DeadlineAt, ws, secrets
	req.Skills, req.Plugins = r.kit.skills, r.kit.plugins
	unchoose(req.History, r.kit.names())
	req.Attachments, req.Decisions, req.Compact = r.attachments, r.decisions, r.compact
	if r.agent.Runtime.Subagents {
		req.Subagents = &api.Subagents{}
	}
	var hide HideResult
	var sources []*client.Source
	g := s.newTurnGuard(r.conversation.ID, secrets)
	if guardrails.HidePersonalData {
		hide = g.hide
		sources = append(sources, client.Guard(g.check))
	}
	sources = append(sources,
		s.d.Tools(s.d.Ops.Granted(nonNil(r.turn.Capabilities), r.turn.Role), r.token, hide),
		filesSource(func(ctx context.Context, in sendInput) (sentFile, error) { return s.sendFile(ctx, r.turn, in) }),
	)
	if len(req.Skills) > 0 {
		sources = append(sources, s.skillURLs(req.Skills))
	}
	if len(req.Plugins) > 0 {
		sources = append(sources, s.pluginURLs(req.Plugins))
	}
	sources = append(sources, s.connectorSources(ctx, r.agent.ID)...)
	var found *webHosts
	if r.agent.Runtime.WebSearch {
		found = newWebHosts()
		sources = append(sources, webSource(func(ctx context.Context, in webSearchInput) (webResults, error) {
			return s.searchWeb(ctx, found, g, in)
		}, guardrails.HidePersonalData))
	}
	egress, asks, err := s.egressOf(ctx, r, found)
	if err != nil {
		return err
	}
	if egress != nil {
		req.Egress = egress
	}
	if asks != nil {
		sources = append(sources, asks)
	}
	first, memory := r.first, memoryOn(r.agent, r.conversation)
	if len(first) > 0 {
		first = slices.Clone(first)
		if first[0], err = s.withNotes(ctx, r.turn.MemberID, memory, req.History, len(req.History)-len(first)); err != nil {
			return err
		}
	}
	if memory {
		sources = append(sources, client.NewMemory(func(ctx context.Context, u api.MemoryUpdate) (api.MemoryUpdated, error) {
			return s.updateMemory(ctx, r.turn, u)
		}))
	}
	// The run outlives the request that started it, until StopRuns.
	runCtx, cancel := context.WithCancel(s.runsCtx)
	stream, err := s.d.Runtime.Start(runCtx, req, sources...)
	if err != nil {
		cancel()
		if errors.Is(err, client.ErrBusy) {
			return domain.ErrTurnInProgress
		}
		return domain.ErrUnavailable.WithCause(err)
	}
	now := s.d.Now().UTC()
	if _, err = s.d.Conversations.AppendMessages(ctx, r.turn.ID, r.turn.RunStartedAt, first, now); err == nil {
		err = s.d.Conversations.MarkReported(ctx, r.reported, now)
	}
	if err != nil {
		// The runtime reads a message the history lacks: stop the run, so
		// the next one starts from what is stored.
		s.d.Log.ErrorContext(ctx, "agent: store a run's first messages", "turn_id", r.turn.ID, "err", err)
		go s.stopRun(r.turn)
	}
	typ, startBody := "turn.started", map[string]any{
		"agent": TurnAgent{ID: r.agent.ID.String(), Name: r.agent.Name}, "model": r.route.model,
	}
	if r.resumed {
		typ, startBody = "turn.resumed", map[string]any{"by": r.by}
	}
	sb, _ := json.Marshal(startBody)
	if _, err = s.d.Conversations.AppendEvent(ctx, r.turn.ID, typ, sb, now); err != nil {
		s.d.Log.WarnContext(ctx, "agent: note a run's start", "turn_id", r.turn.ID, "err", err)
	}
	s.runs.Go(func() {
		defer cancel()
		s.consume(runCtx, r.turn, stream, ws)
	})
	return nil
}

// request is what every turn of a's in a conversation sends: the history
// and first after it, the agent's instructions, model and settings. The
// turn adds the rest.
func (s *Agent) request(ctx context.Context, conversation uuid.UUID, a repository.Agent, route gatewayRoute,
	first []json.RawMessage,
) (api.TurnRequest, error) {
	stored, err := s.d.Conversations.Messages(ctx, conversation)
	if err != nil {
		return api.TurnRequest{}, fmt.Errorf("read the history: %w", err)
	}
	history := make([]agent.Message, 0, len(stored)+len(first))
	for _, body := range append(bodiesOf(stored), first...) {
		var m agent.Message
		if err = json.Unmarshal(body, &m); err != nil {
			return api.TurnRequest{}, fmt.Errorf("read the history: %w", err)
		}
		history = append(history, m)
	}
	limits, err := a.Limits.Check(domain.AgentConsole)
	if err != nil {
		return api.TurnRequest{}, fmt.Errorf("the turn's agent's limits: %w", err)
	}
	return api.TurnRequest{
		ConversationID: conversation.String(), Instructions: instructionsOf(a),
		History: history, Model: route.model, ModelKey: route.key, Vision: s.sees(ctx, a),
		ContextWindow: limits.ContextWindow, MaxOutputTokens: limits.MaxTokens,
		Effort: a.Runtime.Effort, Temperature: a.Runtime.Temperature,
	}, nil
}

// unchoose drops, from the newest member message, the skills it chose that
// the turn no longer has (names), as the runtime refuses those; the stored
// message keeps them.
func unchoose(history []agent.Message, names []string) {
	for i := len(history) - 1; i >= 0; i-- {
		if m := &history[i]; m.Role == agent.RoleUser && !m.Notice {
			m.Skills = slices.DeleteFunc(slices.Clone(m.Skills), func(name string) bool { return !slices.Contains(names, name) })
			return
		}
	}
}

// bodiesOf is the stored messages' bodies.
func bodiesOf(stored []repository.Message) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(stored))
	for _, m := range stored {
		out = append(out, m.Body)
	}
	return out
}

// stopRun stops a run that cannot go on, through the runtime.
func (s *Agent) stopRun(t repository.Turn) {
	ctx, cancel := context.WithTimeout(s.runsCtx, 10*time.Second)
	defer cancel()
	if err := s.runtimeControl(ctx, t.ConversationID, "stop", t.ID, client.Message{}); err != nil {
		s.d.Log.WarnContext(ctx, "agent: stop a run", "turn_id", t.ID, "err", err)
	}
}

// StopRuns cancels the runs this replica follows, which ends them on the
// runtime as their streams close, and waits for their turns to be closed.
func (s *Agent) StopRuns() {
	s.stopRuns()
	s.runs.Wait()
	s.pool.closeAll()
}

// runtimeControl sends a control to the runtime for the turn running in
// a conversation. The runtime's 404 means no such turn runs there any
// more.
func (s *Agent) runtimeControl(ctx context.Context, conversation uuid.UUID, what string, turn uuid.UUID, steer client.Message) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var err error
	switch what {
	case "pause":
		err = s.d.Runtime.Pause(ctx, conversation.String(), turn.String())
	case "stop":
		err = s.d.Runtime.Stop(ctx, conversation.String(), turn.String())
	case "steer":
		err = s.d.Runtime.Steer(ctx, conversation.String(), turn.String(), steer)
	default:
		return fmt.Errorf("agent: no control %q", what)
	}
	switch {
	case errors.Is(err, client.ErrNoTurn):
		return domain.ErrTurnState
	case err != nil:
		return domain.ErrUnavailable.WithCause(err)
	default:
		return nil
	}
}

// The runtime's events about a subagent the turn started (its package
// server's EventSubagent*).
const (
	eventSubagentStart = "subagent_start"
	eventSubagentStep  = "subagent_step"
	eventSubagentEnd   = "subagent_end"
)

// deltaEvery is how long text deltas gather before they are stored as one
// event, so a fast model does not write a row per token.
const deltaEvery = 200 * time.Millisecond

// consume follows a run's stream, stores its steps' messages in the
// history and its events for the console, and closes the turn with the
// result. A stream that ends without one fails the turn.
func (s *Agent) consume(ctx context.Context, t repository.Turn, stream *client.Stream, ws *api.Workspace) {
	// The writes outlive a cancelled run, so its end is stored.
	store := context.WithoutCancel(ctx)
	emit := func(typ string, body any) {
		b, _ := json.Marshal(body)
		if _, err := s.d.Conversations.AppendEvent(store, t.ID, typ, b, s.d.Now().UTC()); err != nil {
			s.d.Log.WarnContext(store, "agent: store a run's event", "turn_id", t.ID, "type", typ, "err", err)
		}
	}
	var pending strings.Builder
	var pendingType string
	var pendingSince time.Time
	flush := func() {
		if pending.Len() > 0 {
			emit(pendingType, map[string]string{"delta": pending.String()})
			pending.Reset()
		}
	}
	var failed error
	for e := range stream.Events() {
		if e.Type == agent.EventText || e.Type == agent.EventReasoning {
			typ := "text.delta"
			if e.Type == agent.EventReasoning {
				typ = "reasoning.delta"
			}
			if typ != pendingType {
				flush()
				pendingType, pendingSince = typ, time.Now()
			}
			pending.WriteString(e.Delta)
			if time.Since(pendingSince) >= deltaEvery {
				flush()
				pendingSince = time.Now()
			}
			continue
		}
		flush()
		switch e.Type {
		case agent.EventToolCall:
			emit("tool.started", map[string]string{"call_id": e.ToolCallID, "tool": e.Tool, "input": e.Input})
		case agent.EventToolResult:
			emit("tool.finished", map[string]any{"call_id": e.ToolCallID, "tool": e.Tool, "output": e.Output, "is_error": e.IsError})
		case agent.EventStep:
			if failed = s.storeStep(store, t, e.Messages); failed == nil {
				emit("step", map[string]any{"messages": e.Messages})
			}
		case agent.EventStepFailed:
			emit("step.failed", map[string]string{"error": e.Err})
		case agent.EventCompacting:
			emit("compacting", map[string]string{})
		case agent.EventCompacted:
			// The marker comes in the next step, which stores it.
			emit("compacted", map[string]string{"error": e.Err})
		case agent.EventRateLimit:
			emit("rate_limit", map[string]string{"until": e.Until, "error": e.Err})
		case eventSubagentStart:
			emit("subagent.started", map[string]string{"agent": e.Agent, "task": e.Input})
		case eventSubagentStep:
			// A subagent's own messages stay out of the conversation's
			// history; the console shows that it works.
			emit("subagent.step", map[string]string{"agent": e.Agent})
		case eventSubagentEnd:
			emit("subagent.ended", map[string]string{"agent": e.Agent, "answer": e.Output, "error": e.Err})
		default:
			// An event a newer runtime sends that the console does not show.
		}
		if failed != nil {
			break
		}
	}
	flush()
	if failed != nil {
		stream.Close() // ends the run, whose stream has no result for us now
	}
	result, err := stream.Result()
	end := repository.RunEnd{TurnID: t.ID, RunStartedAt: t.RunStartedAt, At: s.d.Now().UTC()}
	switch {
	case failed != nil:
		end.Error = "the agent runtime's stream broke: " + failed.Error()
	case err == nil:
		end.Stop, end.Error = result.Stop, result.Error
		end.Usage = repository.Usage{
			InputTokens:  int64(result.Usage.InputTokens),
			OutputTokens: int64(result.Usage.OutputTokens),
			CachedTokens: int64(result.Usage.CachedTokens),
		}
		if result.WorkspaceError != "" {
			s.d.Log.WarnContext(store, "agent: the runtime did not save a workspace", "turn_id", t.ID, "err", result.WorkspaceError)
		}
		s.savedWorkspace(store, t.ConversationID, ws, result)
	case ctx.Err() != nil:
		end.Error = "the server stopped while the turn ran"
	default:
		end.Error = "the agent runtime's stream broke: " + err.Error()
	}
	end.Status = domain.StatusOf(end.Stop, end.Error)
	s.finish(store, end)
}

// storeStep adds a step's messages to the turn's history.
func (s *Agent) storeStep(ctx context.Context, t repository.Turn, msgs []agent.Message) error {
	bodies := make([]json.RawMessage, 0, len(msgs))
	for i := range msgs {
		b, err := json.Marshal(&msgs[i])
		if err != nil {
			return fmt.Errorf("encode a step's message: %w", err)
		}
		bodies = append(bodies, b)
	}
	ok, err := s.d.Conversations.AppendMessages(ctx, t.ID, t.RunStartedAt, bodies, s.d.Now().UTC())
	if err != nil {
		return fmt.Errorf("store a step's messages: %w", err)
	}
	if !ok {
		return errors.New("the turn's run was closed while it ran")
	}
	return nil
}

// finish closes a run with turn.paused or turn.finished, once.
func (s *Agent) finish(ctx context.Context, end repository.RunEnd) {
	usage := Usage(end.Usage)
	typ, body := "turn.finished", map[string]any{"status": end.Status, "stop": end.Stop, "error": end.Error, "usage": usage}
	if end.Status == domain.TurnPaused {
		typ, body = "turn.paused", map[string]any{"usage": usage}
	}
	b, _ := json.Marshal(body)
	if _, err := s.d.Conversations.FinishRun(ctx, end, typ, b); err != nil {
		s.d.Log.ErrorContext(ctx, "agent: close a run", "turn_id", end.TurnID, "err", err)
	}
}
