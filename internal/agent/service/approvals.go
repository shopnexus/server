package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/client"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/authn"
)

// approvalPage is the most approvals a list returns.
const approvalPage = 100

// TurnOfToken reads the running turn a token belongs to. A token of a run
// that ended, or past its deadline, is invalid.
func (s *Agent) TurnOfToken(ctx context.Context, token string) (authn.Turn, error) {
	if !strings.HasPrefix(token, tokenPrefix) {
		return authn.Turn{}, domain.ErrTokenInvalid
	}
	t, err := s.d.Conversations.TurnByToken(ctx, hashToken(token), s.d.Now())
	if errors.Is(err, repository.ErrNotFound) {
		return authn.Turn{}, domain.ErrTokenInvalid
	}
	if err != nil {
		return authn.Turn{}, fmt.Errorf("read the token's turn: %w", err)
	}
	return authn.Turn{ID: t.ID, ConversationID: t.ConversationID, MemberID: t.MemberID, Capabilities: t.Capabilities, Role: t.Role}, nil
}

// Operation is the operation a route pattern serves, when an agent may be
// given it.
func (s *Agent) Operation(method, pattern string) (domain.Operation, bool) {
	return s.d.Ops.Operation(method, pattern)
}

// Operations lists every operation an agent may be given, for the AI
// settings, or those turn may call, the commands of its CLI.
func (s *Agent) Operations(_ context.Context, _ authn.ConsoleMember, turn *authn.Turn) ([]domain.Operation, error) {
	if turn == nil {
		return s.d.Ops.Operations(), nil
	}
	return s.d.Ops.Granted(nonNil(turn.Capabilities), turn.Role), nil
}

// Hold is UC-MOD-08's change by the agent: the request op would make
// becomes a pending approval on the turn's conversation, which a member
// approves or rejects; the turn's stream shows it.
func (s *Agent) Hold(ctx context.Context, turn authn.Turn, op domain.Operation, req Request) (Approval, error) {
	a := repository.Approval{
		ID: req.ID, ConversationID: turn.ConversationID, TurnID: turn.ID, MemberID: turn.MemberID, Operation: op.Name,
		Method: req.Method, Path: req.Path, Headers: req.Headers, Body: req.Body, Status: domain.ApprovalPending,
		CallID: req.CallID, CallInput: req.CallInput, Kind: domain.ApprovalAPI,
		CreatedAt: s.d.Now().UTC().Truncate(time.Microsecond),
	}
	if a.Headers == nil {
		a.Headers = map[string]string{}
	}
	if err := s.d.Conversations.AddApproval(ctx, a); err != nil {
		return Approval{}, fmt.Errorf("store the approval: %w", err)
	}
	v := approvalView(a)
	s.noteApproval(ctx, v)
	return v, nil
}

// noteApproval puts an approval on its turn's stream.
func (s *Agent) noteApproval(ctx context.Context, a Approval) {
	b, _ := json.Marshal(map[string]Approval{"approval": a})
	if _, err := s.d.Conversations.AppendEvent(context.WithoutCancel(ctx), a.TurnID, "approval", b, s.d.Now().UTC()); err != nil {
		s.d.Log.WarnContext(ctx, "agent: note an approval", "approval_id", a.ID, "err", err)
	}
}

// RecordCall records an API call a turn's token made (NFR-PRIV-02: what
// the agent read for whom is kept as the reads are).
func (s *Agent) RecordCall(ctx context.Context, turn authn.Turn, op domain.Operation, method, path string, status int,
	took time.Duration,
) {
	if err := s.d.Conversations.RecordCall(context.WithoutCancel(ctx), repository.Call{
		TurnID: turn.ID, Operation: op.Name, Method: method, Path: path, Status: status, TookMS: took.Milliseconds(),
		At: s.d.Now().UTC(),
	}); err != nil {
		s.d.Log.WarnContext(ctx, "agent: record a turn's call", "turn_id", turn.ID, "err", err)
	}
}

// Approvals lists the approvals of the conversations caller may open, or
// of turn's conversation only.
func (s *Agent) Approvals(ctx context.Context, caller authn.ConsoleMember, turn *authn.Turn, q ApprovalQuery,
) ([]Approval, error) {
	f := repository.ApprovalFilter{Member: caller.MemberID, ConversationID: q.ConversationID, Status: q.Status, Limit: approvalPage}
	if turn != nil {
		if q.ConversationID != nil && *q.ConversationID != turn.ConversationID {
			return []Approval{}, nil
		}
		f.ConversationID = &turn.ConversationID
	}
	rows, err := s.d.Conversations.Approvals(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("list the approvals: %w", err)
	}
	out := make([]Approval, 0, len(rows))
	for i := range rows {
		out = append(out, approvalView(rows[i]))
	}
	return out, nil
}

// visibleApproval reads an approval of a conversation caller may open.
func (s *Agent) visibleApproval(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (repository.Approval, error) {
	a, err := s.d.Conversations.Approval(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return a, domain.ErrApprovalNotFound
	}
	if err != nil {
		return a, fmt.Errorf("read the approval: %w", err)
	}
	if _, err = s.visibleConversation(ctx, caller, a.ConversationID); errors.Is(err, domain.ErrConversationNotFound) {
		return a, domain.ErrApprovalNotFound
	}
	return a, err
}

// Approve is UC-MOD-08's approval of a change: the stored request runs
// through replay as caller, with caller's rights, while the approval is
// locked, so two members never both run it. Both sides must hold the change
// now: the member it was asked for is still active and their role, as
// caller's, may make it; otherwise it stays pending. A 2xx answer approves
// it, any other fails it; the answer is kept for the console and the agent.
// A connector's tool call runs as runApproved says.
func (s *Agent) Approve(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, replay Replay) (Approval, error) {
	a, err := s.visibleApproval(ctx, caller, id)
	if err != nil {
		return Approval{}, err
	}
	if a.Kind == domain.ApprovalMCP {
		return s.runApproved(ctx, caller, a)
	}
	return s.decide(ctx, caller, id, func(a repository.Approval) (repository.Decision, error) {
		asker, err := s.d.Console.ActiveMember(ctx, a.MemberID)
		switch {
		case errors.Is(err, authn.ErrUnauthenticated):
			// E9
			return repository.Decision{}, domain.ErrApprovalRequesterForbidden
		case err != nil:
			return repository.Decision{}, fmt.Errorf("read the member the agent asked for: %w", err)
		}
		op, known := s.d.Ops.Named(a.Operation)
		switch {
		case !known || !op.Allows(string(asker.Role)):
			// E9
			return repository.Decision{}, domain.ErrApprovalRequesterForbidden
		case !op.Allows(caller.Role):
			// E8
			return repository.Decision{}, domain.ErrApprovalForbidden
		}
		status, body, err := replay(Request{ID: a.ID, Method: a.Method, Path: a.Path, Headers: a.Headers, Body: a.Body})
		if err != nil {
			return repository.Decision{}, fmt.Errorf("make the approved request: %w", err)
		}
		d := repository.Decision{Status: domain.ApprovalApproved, ResultStatus: &status, ResultBody: asJSON(body)}
		if status < 200 || status > 299 {
			d.Status = domain.ApprovalFailed
		}
		return d, nil
	})
}

// runApproved runs an approved call of a connector's tool, while the member
// it was asked for is active and its connector is there, on for the turn's
// agent, with the tool on; else it stays pending. The approval is claimed
// first, so the call runs once and outside any transaction; the tool's
// answer approves it, its error fails it. A claim whose answer never came
// fails as lost and does not run again.
//
// UC-MOD-08 and UC-MOD-12.
func (s *Agent) runApproved(ctx context.Context, caller authn.ConsoleMember, a repository.Approval) (Approval, error) {
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	if lost, err := s.settleLost(ctx, a, now); err != nil {
		return Approval{}, err
	} else if lost {
		return Approval{}, domain.ErrApprovalDecided
	}
	if a.Status != domain.ApprovalPending || a.ClaimedAt != nil {
		return Approval{}, domain.ErrApprovalDecided
	}
	_, err := s.d.Console.ActiveMember(ctx, a.MemberID)
	switch {
	case errors.Is(err, authn.ErrUnauthenticated):
		// E9
		return Approval{}, domain.ErrApprovalRequesterForbidden
	case err != nil:
		return Approval{}, fmt.Errorf("read the member the agent asked for: %w", err)
	case a.ConnectorID == nil:
		return Approval{}, domain.ErrApprovalConnectorOff
	}
	c, err := s.d.Connectors.Connector(ctx, *a.ConnectorID)
	if errors.Is(err, repository.ErrNotFound) {
		return Approval{}, domain.ErrApprovalConnectorOff
	}
	if err != nil {
		return Approval{}, fmt.Errorf("read the approval's connector: %w", err)
	}
	turn, err := s.d.Conversations.Turn(ctx, a.TurnID)
	if err != nil {
		return Approval{}, fmt.Errorf("read the approval's turn: %w", err)
	}
	if !slices.ContainsFunc(c.Agents, func(x repository.SkillAgent) bool { return x.ID == turn.AgentID }) ||
		!slices.Contains(toolsOn(c), a.Operation) {
		return Approval{}, domain.ErrApprovalConnectorOff
	}
	src, err := s.connectorSource(ctx, c, domain.ConnectFor)
	if err != nil {
		return Approval{}, domain.ErrUnavailable.WithCause(err)
	}
	_, err = s.d.Conversations.ClaimApproval(ctx, a.ID, caller.MemberID, now)
	switch {
	case errors.Is(err, repository.ErrState):
		return Approval{}, domain.ErrApprovalDecided
	case errors.Is(err, repository.ErrNotFound):
		return Approval{}, domain.ErrApprovalNotFound
	case err != nil:
		return Approval{}, fmt.Errorf("claim the approval: %w", err)
	}
	// The call and its decision go on when the member's request ends.
	ctx = context.WithoutCancel(ctx)
	run := &approvedRun{conversation: a.ConversationID, member: a.MemberID, files: map[string]repository.ResultFile{}}
	callCtx, cancel := context.WithTimeout(context.WithValue(ctx, approvedKey{}, run), domain.ApprovedCallFor)
	res, err := src.Run(callCtx, a.Operation, a.CallInput)
	cancel()
	d := repository.Decision{Status: domain.ApprovalApproved, By: caller.MemberID, At: now}
	if err != nil {
		d.Status, d.ResultBody = domain.ApprovalFailed, jsonString(err.Error())
	} else {
		d.ResultBody = res.JSON
		for _, f := range res.Attachments {
			if kept, ok := run.files[f.URL]; ok {
				d.ResultAttachments = append(d.ResultAttachments, kept)
			}
		}
	}
	settled, err := s.d.Conversations.SettleClaim(ctx, a.ID, now, d)
	if errors.Is(err, repository.ErrState) {
		// The claim was failed as lost while the call ran.
		s.d.Log.WarnContext(ctx, "agent: an approved call ended after its claim was lost", "approval_id", a.ID)
		return Approval{}, domain.ErrApprovalDecided
	}
	if err != nil {
		return Approval{}, fmt.Errorf("store the approved call's answer: %w", err)
	}
	return s.told(ctx, settled), nil
}

// settleLost fails a claimed approval whose call's answer can no longer
// come, and tells it; false when a has no such claim.
func (s *Agent) settleLost(ctx context.Context, a repository.Approval, now time.Time) (bool, error) {
	before := now.Add(-domain.ClaimLostAfter)
	if a.Status != domain.ApprovalPending || a.ClaimedAt == nil || !a.ClaimedAt.Before(before) {
		return false, nil
	}
	lost, ok, err := s.d.Conversations.SettleLost(ctx, a.ID, before, now, jsonString(domain.LostAnswer))
	if err != nil {
		return false, fmt.Errorf("fail a lost approval: %w", err)
	}
	if !ok {
		return false, nil
	}
	s.told(ctx, lost)
	return true, nil
}

// jsonString is text as a JSON string.
func jsonString(text string) json.RawMessage {
	b, _ := json.Marshal(text)
	return b
}

// Reject is UC-MOD-08's rejection of a change: nothing runs. A change
// whose approved call is running cannot be rejected.
func (s *Agent) Reject(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (Approval, error) {
	a, err := s.visibleApproval(ctx, caller, id)
	if err != nil {
		return Approval{}, err
	}
	if lost, err := s.settleLost(ctx, a, s.d.Now().UTC().Truncate(time.Microsecond)); err != nil {
		return Approval{}, err
	} else if lost {
		return Approval{}, domain.ErrApprovalDecided
	}
	return s.decide(ctx, caller, id, func(repository.Approval) (repository.Decision, error) {
		return repository.Decision{Status: domain.ApprovalRejected}, nil
	})
}

// decide stores a decision on a pending approval no call has claimed.
func (s *Agent) decide(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID,
	decide func(repository.Approval) (repository.Decision, error),
) (Approval, error) {
	a, err := s.d.Conversations.Decide(ctx, id, func(a repository.Approval) (repository.Decision, error) {
		d, err := decide(a)
		d.By, d.At = caller.MemberID, s.d.Now().UTC().Truncate(time.Microsecond)
		return d, err
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return Approval{}, domain.ErrApprovalNotFound
	case errors.Is(err, repository.ErrState):
		return Approval{}, domain.ErrApprovalDecided
	case err != nil:
		return Approval{}, fmt.Errorf("decide the approval: %w", err)
	}
	return s.told(ctx, a), nil
}

// told puts a decided approval on its turn's stream and hands it to the
// running turn.
func (s *Agent) told(ctx context.Context, a repository.Approval) Approval {
	v := approvalView(a)
	s.noteApproval(ctx, v)
	s.tellRunning(context.WithoutCancel(ctx), a)
	return v
}

// asJSON is body as JSON: itself when it is JSON, else a JSON string of
// it, nil when empty.
func asJSON(body []byte) json.RawMessage {
	if len(body) == 0 {
		return nil
	}
	if json.Valid(body) {
		return body
	}
	s, _ := json.Marshal(string(body))
	return s
}

// decisionOf is a decided approval as the outcome of the tool call that
// asked for it, which the runtime tells the model of, its files presigned.
// A row from before calls were kept names its approval and its request's
// body instead.
func (s *Agent) decisionOf(ctx context.Context, a repository.Approval) api.Decision {
	call := api.Call{ID: a.CallID, Source: domain.ToolSource, Tool: a.Operation, Input: a.CallInput}
	if a.Kind == domain.ApprovalMCP {
		call.Source = a.CallSource
	}
	if call.ID == "" {
		call.ID = a.ID.String()
	}
	if len(call.Input) == 0 {
		call.Input = a.Body
	}
	if len(call.Input) == 0 {
		call.Input = json.RawMessage("{}")
	}
	d := api.Decision{Call: call}
	if a.DecidedAt != nil {
		d.At = *a.DecidedAt
	}
	switch {
	case a.Status == domain.ApprovalApproved:
		d.Output = a.ResultBody
		for _, f := range a.ResultAttachments {
			u, err := s.d.Objects.PresignInternalGet(ctx, f.Key, fileURLFor)
			if err != nil {
				s.d.Log.WarnContext(ctx, "agent: presign a decision's file", "approval_id", a.ID, "err", err)
				continue
			}
			d.Attachments = append(d.Attachments, api.Attachment{Name: f.Name, URL: u, Digest: f.Digest})
		}
	case a.Status == domain.ApprovalFailed && a.Kind == domain.ApprovalMCP:
		if json.Unmarshal(a.ResultBody, &d.Error) != nil || d.Error == "" {
			d.Error = "the tool failed and said nothing"
		}
	case a.Status == domain.ApprovalFailed:
		status := 0
		if a.ResultStatus != nil {
			status = *a.ResultStatus
		}
		d.Error = strings.TrimSpace(fmt.Sprintf("%d %s: %s", status, http.StatusText(status), a.ResultBody))
	default:
		d.Declined = &api.Declined{Reason: "a staff member rejected it in the console"}
	}
	return d
}

// tellRunning hands a decision to the conversation's running turn, as a
// steer the runtime adds before its next model call, and marks it told. With
// no turn running, or one the runtime no longer runs, the next turn tells it.
func (s *Agent) tellRunning(ctx context.Context, a repository.Approval) {
	turns, err := s.d.Conversations.Turns(ctx, a.ConversationID)
	if err != nil {
		s.d.Log.WarnContext(ctx, "agent: read the turns to tell a decision", "approval_id", a.ID, "err", err)
		return
	}
	for i := range turns {
		t := &turns[i]
		if t.Status != domain.TurnRunning {
			continue
		}
		m := client.Message{Decisions: []api.Decision{s.decisionOf(ctx, a)}}
		if err = s.runtimeControl(ctx, a.ConversationID, "steer", t.ID, m); err != nil {
			return
		}
		if err = s.d.Conversations.MarkReported(ctx, []uuid.UUID{a.ID}, s.d.Now().UTC()); err != nil {
			s.d.Log.WarnContext(ctx, "agent: mark a decision told", "approval_id", a.ID, "err", err)
		}
		return
	}
}
