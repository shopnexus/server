package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/den-agent/den/agent"
	"github.com/den-agent/den/api"
	"github.com/den-agent/den/client"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/authn"
)

// asideFor is how long a question asked aside may take, its one model
// call included.
const asideFor = 2 * time.Minute

// AsideAnswer is the AgentAsideAnswer schema: the model's answer to a
// question asked aside, or why it has none.
type AsideAnswer struct {
	Answer string `json:"answer,omitempty"`
	Error  string `json:"error,omitempty"`
}

// lastTurn is the conversation's newest turn, or ok false with none.
func (s *Agent) lastTurn(ctx context.Context, conversation uuid.UUID) (repository.Turn, bool, error) {
	turns, err := s.d.Conversations.Turns(ctx, conversation)
	if err != nil {
		return repository.Turn{}, false, fmt.Errorf("read the conversation's turns: %w", err)
	}
	for i := range turns {
		if turns[i].Latest {
			return turns[i], true, nil
		}
	}
	return repository.Turn{}, false, nil
}

// Compact opens a turn that only compacts the conversation's history: the
// model sums it up, keeping in full what focus names, and the runtime's
// marker joins the history, which later turns start from. It runs the
// agent of the conversation's last turn.
func (s *Agent) Compact(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, focus string) (TurnStarted, error) {
	c, err := s.visibleConversation(ctx, caller, conversation)
	if err != nil {
		return TurnStarted{}, err
	}
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	if !s.limiter.allow(caller.MemberID, now) {
		s.limited(ctx, caller)
		return TurnStarted{}, domain.ErrRateLimited
	}
	last, ok, err := s.lastTurn(ctx, c.ID)
	if err != nil {
		return TurnStarted{}, err
	}
	if !ok {
		return TurnStarted{}, domain.ErrNothingToCompact
	}
	if last.Status == domain.TurnRunning {
		return TurnStarted{}, domain.ErrTurnInProgress
	}
	if compacted, cErr := s.endsCompacted(ctx, c.ID); cErr != nil || compacted {
		return TurnStarted{}, cmpErr(cErr, domain.ErrNothingToCompact)
	}
	a, err := s.turnAgent(ctx, last.AgentID)
	if err != nil {
		return TurnStarted{}, err
	}
	route, err := s.routeOf(ctx, a)
	if err != nil {
		return TurnStarted{}, err
	}
	limits, err := a.Limits.Check(domain.AgentConsole)
	if err != nil {
		return TurnStarted{}, fmt.Errorf("the turn's agent's limits: %w", err)
	}
	token, hash := newToken()
	t := repository.Turn{
		ID: uuid.NewV7(), ConversationID: c.ID, MemberID: caller.MemberID, AgentID: a.ID, AgentName: a.Name,
		Model: route.model, Capabilities: nonNil(a.Capabilities), Role: caller.Role, Status: domain.TurnRunning, TokenHash: hash,
		StartedAt: now, RunStartedAt: now, DeadlineAt: now.Add(time.Duration(limits.DeadlineS) * time.Second),
	}
	switch err = s.d.Conversations.OpenTurn(ctx, t, "", now); {
	case errors.Is(err, repository.ErrNotFound):
		return TurnStarted{}, domain.ErrConversationNotFound
	case errors.Is(err, repository.ErrBusy):
		return TurnStarted{}, domain.ErrTurnInProgress
	case err != nil:
		return TurnStarted{}, fmt.Errorf("open the turn: %w", err)
	}
	refs, err := s.turnSkills(ctx, c.ID, a)
	if err == nil {
		err = s.start(ctx, run{
			turn: t, conversation: c, agent: a, route: route, token: token, by: caller.MemberID,
			compact: &api.Compact{Focus: strings.TrimSpace(focus)}, skills: refs,
		})
	}
	if err != nil {
		if delErr := s.d.Conversations.DeleteTurn(context.WithoutCancel(ctx), t.ID); delErr != nil {
			s.d.Log.WarnContext(ctx, "agent: delete a turn whose run did not start", "turn_id", t.ID, "err", delErr)
		}
		return TurnStarted{}, err
	}
	return TurnStarted{ConversationID: c.ID, TurnID: t.ID}, nil
}

// cmpErr is err, or else alt.
func cmpErr(err, alt error) error {
	if err != nil {
		return err
	}
	return alt
}

// endsCompacted says whether the conversation's newest message is a
// compaction's marker, which the runtime does not compact again.
func (s *Agent) endsCompacted(ctx context.Context, conversation uuid.UUID) (bool, error) {
	stored, err := s.d.Conversations.Messages(ctx, conversation)
	if err != nil {
		return false, fmt.Errorf("read the history: %w", err)
	}
	if len(stored) == 0 {
		return true, nil
	}
	var m agent.Message
	if err = json.Unmarshal(stored[len(stored)-1].Body, &m); err != nil {
		return false, fmt.Errorf("read the history: %w", err)
	}
	return m.Compaction != nil, nil
}

// Aside asks the conversation's agent a question aside of its history,
// such as what it did or why: the model answers from the history, and
// nothing joins it. A turn running takes the question as it works; with
// none, the agent of the last turn answers it in a turn of one model
// call that the server does not keep.
func (s *Agent) Aside(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, question string) (AsideAnswer, error) {
	c, err := s.visibleConversation(ctx, caller, conversation)
	if err != nil {
		return AsideAnswer{}, err
	}
	if !s.limiter.allow(caller.MemberID, s.d.Now()) {
		s.limited(ctx, caller)
		return AsideAnswer{}, domain.ErrRateLimited
	}
	if question, err = domain.CleanInput(question); err != nil {
		return AsideAnswer{}, err
	}
	last, ok, err := s.lastTurn(ctx, c.ID)
	if err != nil {
		return AsideAnswer{}, err
	}
	if !ok {
		return AsideAnswer{}, domain.ErrConversationEmpty
	}
	ctx, cancel := context.WithTimeout(ctx, asideFor)
	defer cancel()
	if last.Status == domain.TurnRunning {
		ans, askErr := s.d.Runtime.Aside(ctx, c.ID.String(), last.ID.String(), question)
		if !errors.Is(askErr, client.ErrNoTurn) {
			if askErr != nil {
				return AsideAnswer{}, domain.ErrUnavailable.WithCause(askErr)
			}
			return AsideAnswer{Answer: ans.Answer, Error: ans.Error}, nil
		}
		// The run ended meanwhile: ask over the history it left.
	}
	a, err := s.turnAgent(ctx, last.AgentID)
	if err != nil {
		return AsideAnswer{}, err
	}
	route, err := s.routeOf(ctx, a)
	if err != nil {
		return AsideAnswer{}, err
	}
	req, err := s.request(ctx, c.ID, a, route, nil)
	if err != nil {
		return AsideAnswer{}, err
	}
	req.TurnID, req.Deadline, req.Aside = uuid.NewV7().String(), s.d.Now().Add(asideFor), &api.Aside{Question: question}
	// The same tools as the conversation's turns, so the model's cache
	// serves the call; it calls none.
	sources := []*client.Source{
		s.d.Tools(s.d.Ops.Granted(nonNil(a.Capabilities), caller.Role), "", nil),
		filesSource(func(context.Context, sendInput) (sentFile, error) {
			return sentFile{}, errors.New("an aside sends no files")
		}),
	}
	if memoryOn(a, c) {
		sources = append(sources, client.NewMemory(func(context.Context, api.MemoryUpdate) (api.MemoryUpdated, error) {
			return api.MemoryUpdated{}, errors.New("an aside changes no notes")
		}))
	}
	stream, err := s.d.Runtime.Start(ctx, req, sources...)
	if errors.Is(err, client.ErrBusy) {
		return AsideAnswer{}, domain.ErrTurnInProgress
	}
	if err != nil {
		return AsideAnswer{}, domain.ErrUnavailable.WithCause(err)
	}
	defer stream.Close()
	// The aside's answer is in the result; its events are not shown.
	for range stream.Events() {
	}
	res, err := stream.Result()
	if err != nil {
		return AsideAnswer{}, domain.ErrUnavailable.WithCause(err)
	}
	return AsideAnswer{Answer: res.Aside, Error: res.Error}, nil
}
