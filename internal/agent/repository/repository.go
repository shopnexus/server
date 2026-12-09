// Package repository stores module agent's record of the agent's reads of
// personal data, the AI settings, the console agent's conversations (their
// messages, turns, events, approvals and API calls) and its memory notes.
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/platform/audit"
)

// Read is one read of personal data made for a member: what read it, what
// it read and the ids it returned.
type Read struct {
	ID          uuid.UUID
	MemberID    uuid.UUID
	Tool        string
	SubjectKind domain.SubjectKind
	SubjectIDs  []uuid.UUID
	At          time.Time
}

// Reads keeps console_agent_reads. Each method is its own statement.
type Reads interface {
	// Insert stores r; the same id again does nothing.
	Insert(ctx context.Context, r Read) error
	// DeleteBefore deletes at most limit reads made earlier than before,
	// and returns how many it deleted.
	DeleteBefore(ctx context.Context, before time.Time, limit int) (int, error)
}

// The errors of Conversations beside ErrNotFound.
var (
	// ErrBusy is a conversation that has a turn running.
	ErrBusy = errors.New("agent repository: turn running")
	// ErrState is a turn or an approval not in the status the write needs.
	ErrState = errors.New("agent repository: state")
	// ErrKeyUsed is a create whose member's request key a row already
	// claimed; the write did nothing.
	ErrKeyUsed = errors.New("agent repository: request key used")
	// ErrSent is a file a message names, which stays with its
	// conversation.
	ErrSent = errors.New("agent repository: file sent")
	// ErrFull is a conversation that holds as many secrets as it may.
	ErrFull = errors.New("agent repository: full")
)

// ConversationFilter picks the conversations of a list: with SubjectKind
// those about records of that kind, of SubjectID when set; without, the
// member's own.
type ConversationFilter struct {
	SubjectKind string
	SubjectID   *uuid.UUID
}

// Conversation is an agent_conversations row. SubjectKind and SubjectID
// are both set or both empty.
type Conversation struct {
	ID             uuid.UUID
	MemberID       uuid.UUID
	SubjectKind    string
	SubjectID      *uuid.UUID
	Title          string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastActivityAt time.Time
	// RequestKey is the creator's Idempotency-Key, kept for a conversation
	// without a subject.
	RequestKey *uuid.UUID
}

// Message is an agent_messages row: Body is a domain.Message as JSON.
type Message struct {
	Seq    int
	TurnID *uuid.UUID
	Body   json.RawMessage
	At     time.Time
}

// Usage is a turn's token totals over its runs.
type Usage struct {
	InputTokens  int64
	OutputTokens int64
	CachedTokens int64
}

// Turn is an agent_turns row, with what a read adds: whether it is its
// conversation's last turn, and the conversation's member and subject.
type Turn struct {
	ID             uuid.UUID
	ConversationID uuid.UUID
	MemberID       uuid.UUID
	AgentID        uuid.UUID
	AgentName      string
	Model          string
	Capabilities   []string
	// Role is the member's console role when the run started.
	Role   string
	Status string
	Stop   string
	Error  string
	// TokenHash is the SHA-256 of the running run's token.
	TokenHash    []byte
	Usage        Usage
	EventSeq     int64
	RequestKey   *uuid.UUID
	StartedAt    time.Time
	RunStartedAt time.Time
	DeadlineAt   time.Time
	FinishedAt   *time.Time

	Latest      bool
	Owner       uuid.UUID
	SubjectKind string
	SubjectID   *uuid.UUID
}

// Resume makes the conversation's last turn running again.
type Resume struct {
	TurnID       uuid.UUID
	TokenHash    []byte
	Capabilities []string
	Role         string
	RunStartedAt time.Time
	DeadlineAt   time.Time
}

// RunEnd is how a run ended: the turn's status after it, the runtime's
// stop reason and error, and the run's usage, which adds to the turn's.
type RunEnd struct {
	TurnID       uuid.UUID
	RunStartedAt time.Time
	Status       string
	Stop         string
	Error        string
	Usage        Usage
	At           time.Time
}

// Event is an agent_turn_events row.
type Event struct {
	TurnID uuid.UUID
	Seq    int64
	Type   string
	Body   json.RawMessage
	At     time.Time
}

// Approval is an agent_approvals row. Headers are the request headers the
// call replays with; Body and ResultBody are JSON or nil.
type Approval struct {
	ID             uuid.UUID
	ConversationID uuid.UUID
	TurnID         uuid.UUID
	MemberID       uuid.UUID
	Operation      string
	Method         string
	Path           string
	Headers        map[string]string
	Body           json.RawMessage
	Status         string
	DecidedBy      *uuid.UUID
	DecidedAt      *time.Time
	ResultStatus   *int
	ResultBody     json.RawMessage
	CreatedAt      time.Time
	// CallID and CallInput are the tool call the change came from; empty
	// for a row from before they were kept.
	CallID    string
	CallInput json.RawMessage
	// Kind is api or mcp. An mcp row's CallSource is its connector's
	// source; ConnectorID and ConnectorName are nil once it is removed.
	Kind              string
	ConnectorID       *uuid.UUID
	ConnectorName     *string
	CallSource        string
	ResultAttachments []ResultFile
	// ClaimedBy and ClaimedAt are the member whose approval runs an mcp
	// call, from when it started.
	ClaimedBy *uuid.UUID
	ClaimedAt *time.Time
}

// ResultFile is a file an approved call returned, kept as an object.
type ResultFile struct {
	Name   string `json:"name"`
	Key    string `json:"key"`
	Digest string `json:"digest"`
}

// Decision is what a member decided on a pending approval.
type Decision struct {
	Status            string
	By                uuid.UUID
	At                time.Time
	ResultStatus      *int
	ResultBody        json.RawMessage
	ResultAttachments []ResultFile
}

// ApprovalFilter picks the approvals of the conversations Member may
// open: of ConversationID when set, in Status when set, newest first.
type ApprovalFilter struct {
	Member         uuid.UUID
	ConversationID *uuid.UUID
	Status         string
	Limit          int
}

// Call is one API call a turn's token made.
type Call struct {
	TurnID    uuid.UUID
	Operation string
	Method    string
	Path      string
	Status    int
	TookMS    int64
	At        time.Time
}

// Stuck is a running turn past its deadline.
type Stuck struct {
	TurnID       uuid.UUID
	RunStartedAt time.Time
}

// DayCount is a count for a key and a UTC day, YYYY-MM-DD.
type DayCount struct {
	Key   *string
	Date  string
	Count int
}

// Conversations keeps the console agent's conversations with their
// messages, turns, events, approvals and calls.
type Conversations interface {
	// OpenConversation stores c, or returns the conversation of its
	// subject, or of its member's request key, that exists.
	OpenConversation(ctx context.Context, c Conversation) (Conversation, error)
	// Conversations lists the conversations f picks for member, newest
	// activity first.
	Conversations(ctx context.Context, member uuid.UUID, f ConversationFilter, limit int) ([]Conversation, error)
	// Conversation reads one; ErrNotFound when there is none.
	Conversation(ctx context.Context, id uuid.UUID) (Conversation, error)
	RenameConversation(ctx context.Context, id uuid.UUID, title string, at time.Time) (Conversation, error)
	// DeleteConversation deletes one with what it holds; ErrBusy while a
	// turn runs.
	DeleteConversation(ctx context.Context, id uuid.UUID) error
	// Messages reads a conversation's history in seq order.
	Messages(ctx context.Context, conversation uuid.UUID) ([]Message, error)
	// Turns reads a conversation's turns, oldest first.
	Turns(ctx context.Context, conversation uuid.UUID) ([]Turn, error)

	// OpenTurn stores t running and touches the conversation, giving it
	// title when it has none. ErrBusy when a turn of the conversation
	// runs, ErrKeyUsed when t's request key was used, ErrNotFound without
	// the conversation.
	OpenTurn(ctx context.Context, t Turn, title string, at time.Time) error
	// ResumeTurn makes the conversation's last turn running again: ErrState
	// when it is running or not the last.
	ResumeTurn(ctx context.Context, res Resume, at time.Time) error
	// DeleteTurn deletes a turn whose run did not start; ResetTurn returns
	// a resumed one to before, as its run did not start either.
	DeleteTurn(ctx context.Context, id uuid.UUID) error
	ResetTurn(ctx context.Context, before Turn) error
	// Turn reads one with its conversation's owner and subject.
	Turn(ctx context.Context, id uuid.UUID) (Turn, error)
	// TurnByKey reads the turn member opened with key.
	TurnByKey(ctx context.Context, member, key uuid.UUID) (Turn, error)
	// TurnByToken reads the running turn whose token hashes to hash and
	// whose deadline is after at.
	TurnByToken(ctx context.Context, hash []byte, at time.Time) (Turn, error)
	// AppendMessages adds msgs to turn's conversation's history, when the
	// turn's run started at run still runs; false when it does not.
	AppendMessages(ctx context.Context, turn uuid.UUID, run time.Time, msgs []json.RawMessage, at time.Time) (bool, error)
	// AppendEvent adds an event to a turn and rings its streams.
	AppendEvent(ctx context.Context, turn uuid.UUID, typ string, body json.RawMessage, at time.Time) (Event, error)
	// Events reads a turn's events after seq after.
	Events(ctx context.Context, turn uuid.UUID, after int64, limit int) ([]Event, error)
	// FinishRun ends the run e names, with the event typ, once: false when
	// the run had ended.
	FinishRun(ctx context.Context, e RunEnd, typ string, body json.RawMessage) (bool, error)
	// StuckTurns lists running turns whose deadline passed grace before at.
	StuckTurns(ctx context.Context, at time.Time, grace time.Duration, limit int) ([]Stuck, error)
	// ListenTurns calls ring with the turn of every new event until ctx is
	// done, and resync when rings may have been lost.
	ListenTurns(ctx context.Context, ring func(uuid.UUID), resync func())

	// AddApproval stores a pending approval.
	AddApproval(ctx context.Context, a Approval) error
	Approval(ctx context.Context, id uuid.UUID) (Approval, error)
	Approvals(ctx context.Context, f ApprovalFilter) ([]Approval, error)
	// Decide locks a pending approval, calls decide and stores its
	// decision, so two members never both decide one; ErrState when it was
	// decided or is claimed.
	Decide(ctx context.Context, id uuid.UUID, decide func(Approval) (Decision, error)) (Approval, error)
	// ClaimApproval claims a pending, unclaimed approval for by at at, so
	// its call runs once outside any transaction; ErrState when it is not.
	ClaimApproval(ctx context.Context, id, by uuid.UUID, at time.Time) (Approval, error)
	// SettleClaim stores the decision of the call claimed at claimedAt;
	// ErrState when the claim is no longer the row's.
	SettleClaim(ctx context.Context, id uuid.UUID, claimedAt time.Time, d Decision) (Approval, error)
	// SettleLost fails a pending approval claimed earlier than before with
	// body, decided by its claim at at; false when it has no such claim.
	SettleLost(ctx context.Context, id uuid.UUID, before, at time.Time, body json.RawMessage) (Approval, bool, error)
	// Unreported lists a conversation's decided approvals no turn has
	// told the agent of, oldest first.
	Unreported(ctx context.Context, conversation uuid.UUID) ([]Approval, error)
	// MarkReported notes that a turn told the agent of approvals ids.
	MarkReported(ctx context.Context, ids []uuid.UUID, at time.Time) error

	// RecordCall stores a call a turn's token made.
	RecordCall(ctx context.Context, c Call) error

	// BlankOutputsBefore blanks at most limit command outputs (tool
	// messages and tool.finished events) older than before, and returns
	// how many it blanked.
	BlankOutputsBefore(ctx context.Context, before time.Time, limit int) (int, error)
	// BlankAccountOutputs blanks the command outputs in the conversation
	// about an account.
	BlankAccountOutputs(ctx context.Context, account uuid.UUID) error
	// DeleteIdleConversations deletes at most limit conversations idle
	// since before.
	DeleteIdleConversations(ctx context.Context, before time.Time, limit int) (int, error)
	// DeleteCallsBefore deletes at most limit calls older than before.
	DeleteCallsBefore(ctx context.Context, before time.Time, limit int) (int, error)
	// AgentDays counts each agent's turns per UTC day since from.
	AgentDays(ctx context.Context, from time.Time) ([]DayCount, error)

	// RecordLimit notes that the rate limit refused a member's message.
	RecordLimit(ctx context.Context, member uuid.UUID, at time.Time) error
	// DeleteLimitsBefore deletes at most limit rate limit notes older than
	// before.
	DeleteLimitsBefore(ctx context.Context, before time.Time, limit int) (int, error)
	// Activity counts the console agents' calls, turns and approvals, and
	// the rate limit's refusals, since from.
	Activity(ctx context.Context, from time.Time) (Activity, error)
}

// Activity is what the console agents did over a range.
type Activity struct {
	Calls       []CallCount
	Turns       []TurnCount
	Approvals   []ApprovalCount
	RateLimited int
}

// CallCount counts an agent's calls of an operation.
type CallCount struct {
	AgentID   uuid.UUID
	Operation string
	Calls     int
	Held      int // answered 202: a change that waited for approval
	Errors    int // answered 4xx or 5xx
	AvgMS     int
	LastAt    time.Time
}

// TurnCount counts an agent's turns that ended one way.
type TurnCount struct {
	AgentID uuid.UUID
	Status  string
	Stop    string
	Turns   int
}

// ApprovalCount counts an agent's approvals in a status.
type ApprovalCount struct {
	AgentID   uuid.UUID
	Status    string
	Approvals int
}

// File is a row of agent_files: a file a member attached to a message,
// or one the agent sent.
// ConversationID and SentAt are set once a message names it.
type File struct {
	ID             uuid.UUID
	MemberID       uuid.UUID
	ConversationID *uuid.UUID
	Name           string
	ContentType    string
	Size           int64
	SHA256         []byte
	ObjectKey      string
	CreatedAt      time.Time
	SentAt         *time.Time
	// TurnID and CallID name the turn and the call that sent a file the
	// agent made; a member's attachment has neither. TurnID is nil once
	// the turn is gone.
	TurnID *uuid.UUID
	CallID string
}

// Files keeps agent_files. Each method is its own statement or
// transaction.
type Files interface {
	AddFile(ctx context.Context, f File) error
	// File reads a file, or ErrNotFound.
	File(ctx context.Context, id uuid.UUID) (File, error)
	// ClaimFiles puts ids, member's files no message named yet, in
	// conversation as sent at at, in the order of ids; all or none:
	// ErrNotFound when one is not such a file.
	ClaimFiles(ctx context.Context, member, conversation uuid.UUID, ids []uuid.UUID, at time.Time) ([]File, error)
	// ReleaseFiles undoes ClaimFiles for a message that was not sent.
	ReleaseFiles(ctx context.Context, ids []uuid.UUID) error
	// DeleteUnsentFile deletes member's file id that no message named, and
	// returns it: ErrNotFound for no such file of member's, ErrSent for
	// one a message named.
	DeleteUnsentFile(ctx context.Context, member, id uuid.UUID) (File, error)
	// DeleteLooseFiles deletes up to limit files no conversation holds:
	// those whose conversation is gone, and those no message named,
	// created before before. It returns their object keys.
	DeleteLooseFiles(ctx context.Context, before time.Time, limit int) ([]string, error)
	// AddSentFile stores a file the agent sent, already in its
	// conversation, and returns the row its call keeps: f, or the one an
	// earlier run of the same call stored.
	AddSentFile(ctx context.Context, f File) (File, error)
	// SentFile reads the file a call of the turn sent, or ErrNotFound.
	SentFile(ctx context.Context, turn uuid.UUID, call string) (File, error)
	// SentFiles lists the files the agent sent in a conversation, or in
	// its turn when turn is set, oldest first.
	SentFiles(ctx context.Context, conversation uuid.UUID, turn *uuid.UUID) ([]File, error)
	// AddResultFile stores a file a tool's result gave, which the runtime
	// fetches into the workspace: its conversation's from the start, sent
	// by no call, so the member's lists leave it out.
	AddResultFile(ctx context.Context, f File) error
}

// Workspace is a row of agent_workspaces: a saved version of a
// conversation's workspace. ConversationID is nil once the conversation is
// gone.
type Workspace struct {
	Version        uuid.UUID
	ConversationID *uuid.UUID
	ObjectKey      string
	Bytes          int64
	SavedAt        time.Time
}

// Workspaces keeps agent_workspaces. Each method is its own statement or
// transaction.
type Workspaces interface {
	// LatestWorkspace reads a conversation's newest saved version, or
	// ErrNotFound when it has none.
	LatestWorkspace(ctx context.Context, conversation uuid.UUID) (Workspace, error)
	// AddWorkspace stores a saved version and deletes the conversation's
	// versions older than its keep newest, returning their object keys.
	AddWorkspace(ctx context.Context, w Workspace, keep int) ([]string, error)
	// DeleteLooseWorkspaces deletes up to limit versions: those whose
	// conversation is gone, and those of a conversation whose newest
	// version was saved before idleBefore. It returns their object keys.
	DeleteLooseWorkspaces(ctx context.Context, idleBefore time.Time, limit int) ([]string, error)
}

// Secret is a row of agent_conversation_secrets: a secret of a
// conversation, its value sealed.
type Secret struct {
	ConversationID uuid.UUID
	Name           string
	Value          []byte
	CreatedBy      uuid.UUID
	CreatedAt      time.Time
}

// Secrets keeps agent_conversation_secrets. Each method is its own
// statement or transaction.
type Secrets interface {
	// Secrets lists a conversation's secrets by name.
	Secrets(ctx context.Context, conversation uuid.UUID) ([]Secret, error)
	// PutSecret stores s, replacing the conversation's secret of its name;
	// ErrFull when it would be past the conversation's limit.
	PutSecret(ctx context.Context, s Secret, limit int) error
	// DeleteSecret deletes a conversation's secret, or ErrNotFound.
	DeleteSecret(ctx context.Context, conversation uuid.UUID, name string) error
}

// Hidden is a row of agent_hidden_values: a personal value the guard hid
// from a conversation's agent, under its name. Digest and Value are nil
// once the sweep erased it.
type Hidden struct {
	ConversationID uuid.UUID
	Name           string
	Kind           domain.PersonalKind
	Digest         []byte
	Value          []byte
	CreatedAt      time.Time
	SeenAt         time.Time
}

// ToHide is a value the guard is to name: its kind, its keyed digest and
// its sealed value.
type ToHide struct {
	Kind   domain.PersonalKind
	Digest []byte
	Value  []byte
}

// Guardrails is the row of agent_guardrails.
type Guardrails struct {
	HidePersonalData bool
	UpdatedBy        uuid.UUID
	UpdatedAt        time.Time
}

// Guard keeps agent_hidden_values and agent_guardrails.
type Guard interface {
	// NameHidden gives each value of list its name in the conversation:
	// the one its digest has, or the next of its kind, and marks it seen at
	// at. The names come in list's order.
	NameHidden(ctx context.Context, conversation uuid.UUID, list []ToHide, at time.Time) ([]string, error)
	// Hidden lists a conversation's values the sweep has not erased, the
	// last seen first.
	Hidden(ctx context.Context, conversation uuid.UUID) ([]Hidden, error)
	// HiddenValue reads one by name, or ErrNotFound, also when erased.
	HiddenValue(ctx context.Context, conversation uuid.UUID, name string) (Hidden, error)
	// CountHidden counts the values first hidden since from, by kind.
	CountHidden(ctx context.Context, from time.Time) (map[domain.PersonalKind]int, error)
	// EraseHiddenBefore erases at most limit values unseen since before,
	// and returns how many it erased.
	EraseHiddenBefore(ctx context.Context, before time.Time, limit int) (int, error)
	// EraseAccountHidden erases the values of the conversations about an
	// account.
	EraseAccountHidden(ctx context.Context, account uuid.UUID) error
	// EraseHiddenDigests erases the values of these digests in every
	// conversation; erasing one again does nothing.
	EraseHiddenDigests(ctx context.Context, digests [][]byte) error
	// Guardrails reads the row; false when there is none.
	Guardrails(ctx context.Context) (Guardrails, bool, error)
	// SetGuardrails writes the row, with its console action.
	SetGuardrails(ctx context.Context, g Guardrails, e audit.Entry) error
}

// EgressAsk is a row of agent_egress_asks.
type EgressAsk struct {
	ID             uuid.UUID
	TurnID         uuid.UUID
	ConversationID uuid.UUID
	Host           string
	Port           int
	Commands       []string
	Secrets        []string
	Status         string
	Scope          string
	Reason         string
	AnsweredBy     *uuid.UUID
	CreatedAt      time.Time
	AnsweredAt     *time.Time
}

// EgressAnswer is a member's answer to an ask: Status allowed with its
// Scope, or declined with a Reason; expired is the server's.
type EgressAnswer struct {
	Status string
	Scope  string
	Reason string
	By     *uuid.UUID
	At     time.Time
}

// Host is a row of agent_conversation_hosts.
type Host struct {
	ConversationID uuid.UUID
	Host           string
	CreatedBy      uuid.UUID
	CreatedAt      time.Time
}

// Egress keeps agent_egress_asks and agent_conversation_hosts. Each method
// is its own statement or transaction.
type Egress interface {
	AddEgressAsk(ctx context.Context, a EgressAsk) error
	// EgressAsk reads an ask, or ErrNotFound.
	EgressAsk(ctx context.Context, id uuid.UUID) (EgressAsk, error)
	// AnswerEgressAsk settles an ask still asked, and with scope
	// conversation allows its host for the conversation in the same
	// transaction; ErrNotFound, or ErrState once it is settled.
	AnswerEgressAsk(ctx context.Context, id uuid.UUID, ans EgressAnswer) (EgressAsk, error)
	// Hosts lists the hosts a conversation allows, oldest first.
	Hosts(ctx context.Context, conversation uuid.UUID) ([]Host, error)
	// DeleteHost takes a host from a conversation, or ErrNotFound.
	DeleteHost(ctx context.Context, conversation uuid.UUID, host string) error
}

// Note is a row of agent_memory_notes: a note the console agent keeps
// about a member, or forgot at DeletedAt.
type Note struct {
	ID        string
	Text      string
	CreatedAt time.Time
	DeletedAt *time.Time
}

// FullError is a write that would take a member's kept notes to Need
// bytes, as the agent runtime counts them, over the budget it was given.
type FullError struct{ Need int }

func (e *FullError) Error() string {
	return fmt.Sprintf("agent repository: memory full at %d bytes", e.Need)
}

// Memory keeps agent_memory_notes. Each method is its own statement or
// transaction; a write that adds notes holds the member's lock.
type Memory interface {
	// Notes lists a member's kept notes, oldest first.
	Notes(ctx context.Context, member uuid.UUID) ([]Note, error)
	// UpdateNotes forgets the member's kept notes of forget and keeps add
	// in one transaction, refused with *FullError when the kept notes
	// would pass budget bytes, or ErrTaken when an id of add is the
	// member's already. It returns the notes it forgot.
	UpdateNotes(ctx context.Context, member uuid.UUID, forget []string, add []Note, budget int, at time.Time) ([]Note, error)
	// ForgetNote forgets a kept note; one forgotten already is left as it
	// is, and one the member never had, or the sweep deleted, is
	// ErrNotFound.
	ForgetNote(ctx context.Context, member uuid.UUID, id string, at time.Time) error
	// ForgetNotes forgets every kept note of the member.
	ForgetNotes(ctx context.Context, member uuid.UUID, at time.Time) error
	// RestoreNote keeps a note forgotten at since or later again, or
	// answers it when it is kept; ErrNotFound for none, *FullError when
	// it would pass budget.
	RestoreNote(ctx context.Context, member uuid.UUID, id string, since time.Time, budget int) (Note, error)
	// PurgeNotes deletes at most limit notes forgotten before before, and
	// returns how many it deleted.
	PurgeNotes(ctx context.Context, before time.Time, limit int) (int, error)
}
