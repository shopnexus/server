package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/client"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/authn"
)

// egressPoll is how often a turn's waiting connection reads its ask, which
// a member may answer on any replica.
const egressPoll = 500 * time.Millisecond

// EgressAskView is the AgentEgressAsk schema.
type EgressAskView struct {
	ID             uuid.UUID  `json:"id"`
	TurnID         uuid.UUID  `json:"turn_id"`
	ConversationID uuid.UUID  `json:"conversation_id"`
	Host           string     `json:"host"`
	Port           int        `json:"port"`
	Commands       []string   `json:"commands"`
	Secrets        []string   `json:"secrets"`
	Status         string     `json:"status"`
	Scope          string     `json:"scope,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	AnsweredBy     *uuid.UUID `json:"answered_by,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	AnsweredAt     *time.Time `json:"answered_at,omitempty"`
}

func egressAskView(a repository.EgressAsk) EgressAskView {
	return EgressAskView{
		ID: a.ID, TurnID: a.TurnID, ConversationID: a.ConversationID, Host: a.Host, Port: a.Port,
		Commands: nonNil(a.Commands), Secrets: nonNil(a.Secrets), Status: a.Status, Scope: a.Scope, Reason: a.Reason,
		AnsweredBy: a.AnsweredBy, CreatedAt: a.CreatedAt, AnsweredAt: a.AnsweredAt,
	}
}

// EgressAnswerInput is the AgentEgressAnswer schema.
type EgressAnswerInput struct {
	Allow  bool
	Scope  string
	Reason string
}

// HostView is the AgentHost schema.
type HostView struct {
	Host      string    `json:"host"`
	CreatedBy uuid.UUID `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// egressOf is the turn's internet access, and the source that asks a
// member about a host the agent does not list; a host found holds goes
// without asking while the turn holds no secret. The turn's plugins'
// hosts go without asking. With no internet, the agent reaches those
// alone, or none.
func (s *Agent) egressOf(ctx context.Context, r run, found *webHosts) (*api.Egress, *client.Source, error) {
	plugins := pluginHosts(r.kit.rows)
	if !r.agent.Runtime.Egress {
		if len(plugins) == 0 {
			return nil, nil, nil
		}
		return &api.Egress{Hosts: plugins}, nil, nil
	}
	allowed, err := s.d.Egress.Hosts(ctx, r.conversation.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the conversation's hosts: %w", err)
	}
	hosts := append([]string{}, r.agent.Runtime.EgressHosts...)
	for i := range allowed {
		hosts = append(hosts, allowed[i].Host)
	}
	hosts = append(hosts, plugins...)
	src := client.Egress(func(ctx context.Context, a api.EgressAsk) error {
		// a.Secrets are the turn's secrets as they stand, the guard's too.
		if len(a.Secrets) == 0 && found.has(a.Host, a.Port) {
			return s.allowFound(ctx, r.turn, a)
		}
		return s.askEgress(ctx, r.turn, a)
	})
	return &api.Egress{Hosts: hosts, Ask: true}, src, nil
}

// emitEvent adds an event to a turn's stream for the console.
func (s *Agent) emitEvent(ctx context.Context, turn uuid.UUID, typ string, body any) {
	b, _ := json.Marshal(body)
	if _, err := s.d.Conversations.AppendEvent(ctx, turn, typ, b, s.d.Now().UTC()); err != nil {
		s.d.Log.WarnContext(ctx, "agent: store a turn's event", "turn_id", turn, "type", typ, "err", err)
	}
}

// allowFound allows a host of the turn's web search results for the rest
// of the turn, and records it as an ask the server answered, so the chat
// and the audit trail show it.
func (s *Agent) allowFound(ctx context.Context, t repository.Turn, a api.EgressAsk) error {
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	ask := repository.EgressAsk{
		ID: uuid.NewV7(), TurnID: t.ID, ConversationID: t.ConversationID, Host: a.Host, Port: a.Port, Commands: a.Commands,
		Status: domain.EgressAllowed, Scope: domain.EgressOnce, Reason: domain.EgressWebReason, CreatedAt: now, AnsweredAt: &now,
	}
	if err := s.d.Egress.AddEgressAsk(ctx, ask); err != nil {
		return fmt.Errorf("store the egress ask: %w", err)
	}
	s.emitEvent(ctx, t.ID, "egress.answered", egressAskView(ask))
	return nil
}

// askEgress holds a turn's connection to a host its agent does not list
// until a member answers in the console: nil allows it, a Declined error
// declines it. The ask expires when the turn ends, and is declined when
// no member answers in domain.EgressWaitFor.
func (s *Agent) askEgress(ctx context.Context, t repository.Turn, a api.EgressAsk) error {
	ask := repository.EgressAsk{
		ID: uuid.NewV7(), TurnID: t.ID, ConversationID: t.ConversationID, Host: a.Host, Port: a.Port,
		Commands: a.Commands, Secrets: a.Secrets, Status: domain.EgressAsked, CreatedAt: s.d.Now().UTC().Truncate(time.Microsecond),
	}
	if err := s.d.Egress.AddEgressAsk(ctx, ask); err != nil {
		return fmt.Errorf("store the egress ask: %w", err)
	}
	s.emitEvent(ctx, t.ID, "egress.ask", egressAskView(ask))
	wait := time.NewTimer(domain.EgressWaitFor)
	defer wait.Stop()
	tick := time.NewTicker(egressPoll)
	defer tick.Stop()
	for {
		var got repository.EgressAsk
		var err error
		select {
		case <-ctx.Done():
			got, err = s.expireEgress(context.WithoutCancel(ctx), ask, "the turn ended before a staff member answered")
		case <-wait.C:
			got, err = s.expireEgress(ctx, ask, "no staff member answered in time")
		case <-tick.C:
			got, err = s.d.Egress.EgressAsk(ctx, ask.ID)
		}
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("the turn ended: %w", ctx.Err())
			}
			s.d.Log.WarnContext(ctx, "agent: read an egress ask", "ask_id", ask.ID, "err", err)
			continue
		}
		switch got.Status {
		case domain.EgressAllowed:
			return nil
		case domain.EgressDeclined, domain.EgressExpired:
			return client.Declined(got.Reason) //nolint:wrapcheck // the runtime reads a decline by its type
		}
	}
}

// expireEgress settles an ask no member answered, with why; one a member
// answered meanwhile is read as they left it.
func (s *Agent) expireEgress(ctx context.Context, ask repository.EgressAsk, reason string) (repository.EgressAsk, error) {
	got, err := s.d.Egress.AnswerEgressAsk(ctx, ask.ID, repository.EgressAnswer{
		Status: domain.EgressExpired, Reason: reason, At: s.d.Now().UTC().Truncate(time.Microsecond),
	})
	if errors.Is(err, repository.ErrState) {
		if got, err = s.d.Egress.EgressAsk(ctx, ask.ID); err != nil {
			return repository.EgressAsk{}, fmt.Errorf("read the egress ask: %w", err)
		}
		return got, nil
	}
	if err != nil {
		return repository.EgressAsk{}, fmt.Errorf("expire the egress ask: %w", err)
	}
	s.emitEvent(ctx, ask.TurnID, "egress.answered", egressAskView(got))
	return got, nil
}

// AnswerEgress is a member's answer to a turn's egress ask: allowed once,
// which the runtime keeps for the rest of the turn, or for the
// conversation's later turns too; or declined, with the reason the agent
// reads.
func (s *Agent) AnswerEgress(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, in EgressAnswerInput) (EgressAskView, error) {
	ans := repository.EgressAnswer{Status: domain.EgressDeclined, By: &caller.MemberID, At: s.d.Now().UTC().Truncate(time.Microsecond)}
	switch {
	case in.Allow && (in.Scope == domain.EgressOnce || in.Scope == domain.EgressConversation) && in.Reason == "":
		ans.Status, ans.Scope = domain.EgressAllowed, in.Scope
	case !in.Allow && in.Scope == "":
		ans.Reason = strings.TrimSpace(in.Reason)
		if ans.Reason == "" {
			ans.Reason = "a staff member declined it"
		}
	default:
		return EgressAskView{}, domain.ErrEgressAnswerInvalid
	}
	ask, err := s.d.Egress.EgressAsk(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return EgressAskView{}, domain.ErrEgressAskNotFound
	}
	if err != nil {
		return EgressAskView{}, fmt.Errorf("read the egress ask: %w", err)
	}
	if _, err = s.visibleConversation(ctx, caller, ask.ConversationID); errors.Is(err, domain.ErrConversationNotFound) {
		return EgressAskView{}, domain.ErrEgressAskNotFound
	} else if err != nil {
		return EgressAskView{}, err
	}
	got, err := s.d.Egress.AnswerEgressAsk(ctx, id, ans)
	switch {
	case errors.Is(err, repository.ErrState):
		return EgressAskView{}, domain.ErrEgressAnswered
	case errors.Is(err, repository.ErrNotFound):
		return EgressAskView{}, domain.ErrEgressAskNotFound
	case err != nil:
		return EgressAskView{}, fmt.Errorf("answer the egress ask: %w", err)
	}
	view := egressAskView(got)
	s.emitEvent(ctx, got.TurnID, "egress.answered", view)
	return view, nil
}

// Hosts lists the hosts members allowed for a conversation's turns.
func (s *Agent) Hosts(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID) ([]HostView, error) {
	if _, err := s.visibleConversation(ctx, caller, conversation); err != nil {
		return nil, err
	}
	rows, err := s.d.Egress.Hosts(ctx, conversation)
	if err != nil {
		return nil, fmt.Errorf("list the hosts: %w", err)
	}
	out := make([]HostView, 0, len(rows))
	for i := range rows {
		out = append(out, HostView{Host: rows[i].Host, CreatedBy: rows[i].CreatedBy, CreatedAt: rows[i].CreatedAt})
	}
	return out, nil
}

// DeleteHost takes a host from a conversation's later turns, which ask
// for it again.
func (s *Agent) DeleteHost(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, host string) error {
	if _, err := s.visibleConversation(ctx, caller, conversation); err != nil {
		return err
	}
	switch err := s.d.Egress.DeleteHost(ctx, conversation, host); {
	case errors.Is(err, repository.ErrNotFound):
		return domain.ErrHostNotFound
	case err != nil:
		return fmt.Errorf("delete the host: %w", err)
	}
	return nil
}
