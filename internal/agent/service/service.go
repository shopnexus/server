// Package service holds module agent's use cases: a console member's
// conversations with the console agent, whose turns run in the agent
// runtime; the agent's calls of the console API with its turn's token and
// the approvals of the changes it asks for; the AI settings; and the record
// of the reads of personal data on the console's record pages.
package service

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
	"uuid"

	"github.com/den-agent/den/client"
	accountsvc "github.com/shopnexus/server/internal/account/service"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	consolesvc "github.com/shopnexus/server/internal/console/service"
	dealsvc "github.com/shopnexus/server/internal/deal/service"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/provider/bifrost"
	"github.com/shopnexus/server/internal/provider/searxng"
	shippingsvc "github.com/shopnexus/server/internal/shipping/service"
	supportsvc "github.com/shopnexus/server/internal/support/service"
	trustsvc "github.com/shopnexus/server/internal/trust/service"
)

// Service is module agent's contract.
type Service interface {
	// Conversations lists the conversations caller may open that q picks:
	// the one of a record, those about records of a kind, or all the
	// caller's own.
	//
	// UC-MOD-08
	Conversations(ctx context.Context, caller authn.ConsoleMember, q ConversationQuery) ([]Conversation, error)
	// CreateConversation returns the conversation of in's subject, shared by
	// every member and made the first time, or starts the caller's own when
	// in has no subject.
	//
	// UC-MOD-08
	CreateConversation(ctx context.Context, caller authn.ConsoleMember, in NewConversation) (Conversation, error)
	// Conversation reads a conversation with its messages and turns.
	//
	// UC-MOD-08
	Conversation(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (ConversationDetail, error)
	// RenameConversation gives a conversation a title: caller's own, or any
	// for an admin; a shared one is an admin's (agent_forbidden).
	//
	// UC-MOD-08
	RenameConversation(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, title string) (Conversation, error)
	// DeleteConversation deletes a conversation with what it holds, by the
	// same rule as RenameConversation; a turn running refuses it.
	//
	// UC-MOD-08
	DeleteConversation(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	// Ask adds caller's message to a conversation and starts a turn of a
	// console agent on it, which runs on in the background.
	//
	// UC-MOD-08
	Ask(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, in NewTurn) (TurnStarted, error)
	// Resume runs the conversation's last turn again where it ended.
	//
	// UC-MOD-08
	Resume(ctx context.Context, caller authn.ConsoleMember, turn uuid.UUID) (TurnState, error)
	// Pause asks a running turn to stop before its next model call, once
	// its commands finished; Stop ends it at once.
	//
	// UC-MOD-08
	Pause(ctx context.Context, caller authn.ConsoleMember, turn uuid.UUID) (TurnState, error)
	Stop(ctx context.Context, caller authn.ConsoleMember, turn uuid.UUID) (TurnState, error)
	// Steer gives a running turn a message to read before its next model
	// call.
	//
	// UC-MOD-08
	Steer(ctx context.Context, caller authn.ConsoleMember, turn uuid.UUID, in NewSteer) (TurnState, error)
	// UploadFile keeps a file caller attaches to a message, size bytes of
	// body, until a message names it or UnsentFileKeptFor passes.
	//
	// UC-MOD-08
	UploadFile(ctx context.Context, caller authn.ConsoleMember, name string, body io.Reader, size int64) (domain.File, error)
	// OpenFile opens a file for caller: one of a conversation caller may
	// open, or caller's own not sent yet. The caller closes the body.
	//
	// UC-MOD-08
	OpenFile(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (domain.File, io.ReadCloser, error)
	// DeleteFile deletes caller's file that no message named.
	//
	// UC-MOD-08
	DeleteFile(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	// SweepFiles deletes the files no conversation holds: those whose
	// conversation is gone, and those no message named in
	// UnsentFileKeptFor.
	SweepFiles(ctx context.Context) error
	// SweepWorkspaces deletes the saved workspaces no conversation holds:
	// those whose conversation is gone, and every version of a
	// conversation idle for WorkspaceKeptFor.
	SweepWorkspaces(ctx context.Context) error
	// Secrets lists a conversation's secrets by name, never their values;
	// SetSecret gives the conversation's agent one, or a new value for it,
	// from its next turn; DeleteSecret removes one.
	//
	// UC-MOD-08
	Secrets(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID) ([]SecretView, error)
	SetSecret(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, name, value string) (SecretView, error)
	DeleteSecret(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, name string) error
	// AnswerEgress allows or declines a host a running turn asked for;
	// Hosts lists the hosts members allowed for a conversation, and
	// DeleteHost takes one from its later turns.
	//
	// UC-MOD-08
	AnswerEgress(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, in EgressAnswerInput) (EgressAskView, error)
	Hosts(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID) ([]HostView, error)
	DeleteHost(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, host string) error
	// Memory lists the notes the console agent keeps about caller between
	// conversations; ForgetNote and ForgetMemory forget one or all of
	// them, and RestoreNote keeps a forgotten one again.
	//
	// UC-MOD-08
	Memory(ctx context.Context, caller authn.ConsoleMember) (MemoryView, error)
	ForgetNote(ctx context.Context, caller authn.ConsoleMember, id string) error
	ForgetMemory(ctx context.Context, caller authn.ConsoleMember) error
	RestoreNote(ctx context.Context, caller authn.ConsoleMember, id string) (NoteView, error)
	// Compact opens a turn that only compacts the conversation's history,
	// keeping in full what focus names; Aside asks its agent a question
	// aside of the history, answered at once and kept nowhere.
	//
	// UC-MOD-08
	Compact(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, focus string) (TurnStarted, error)
	Aside(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, question string) (AsideAnswer, error)
	// Turn reads a turn.
	//
	// UC-MOD-08
	Turn(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (Turn, error)
	// Events calls emit with a turn's events after lastEventID until the
	// stream ends; an error before the first emit refuses the stream.
	//
	// UC-MOD-08
	Events(ctx context.Context, caller authn.ConsoleMember, turn uuid.UUID, lastEventID string, emit func(TurnEvent) error) error
	// FollowTurns hands this replica's event streams the rings of new
	// events until ctx is done.
	FollowTurns(ctx context.Context)
	// SweepTurns closes the turns running past their deadline, whose run
	// this replica or another lost.
	SweepTurns(ctx context.Context) error
	// StopRuns cancels the runs this replica follows and waits for them to
	// end, as the server stops.
	StopRuns()

	// TurnOfToken reads the running turn a turn token belongs to;
	// domain.ErrTokenInvalid when none does.
	TurnOfToken(ctx context.Context, token string) (authn.Turn, error)
	// Operation is the operation a route pattern serves, when an agent
	// may be given it.
	Operation(method, pattern string) (domain.Operation, bool)
	// Operations lists the operations an agent may be given, or those its
	// turn holds when turn is set.
	//
	// UC-MOD-08
	Operations(ctx context.Context, caller authn.ConsoleMember, turn *authn.Turn) ([]domain.Operation, error)
	// Hold stores a change a turn's agent asked for as a pending approval.
	//
	// UC-MOD-08
	Hold(ctx context.Context, turn authn.Turn, op domain.Operation, req Request) (Approval, error)
	// RecordCall records an API call a turn's token made.
	RecordCall(ctx context.Context, turn authn.Turn, op domain.Operation, method, path string, status int, took time.Duration)
	// Approvals lists the approvals of the conversations caller may open,
	// or of turn's conversation when turn is set.
	//
	// UC-MOD-08
	Approvals(ctx context.Context, caller authn.ConsoleMember, turn *authn.Turn, q ApprovalQuery) ([]Approval, error)
	// Approve makes an approval's request through replay, as caller, and
	// stores what it answered; Reject only stores the decision.
	//
	// UC-MOD-08
	Approve(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, replay Replay) (Approval, error)
	Reject(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (Approval, error)

	// ConsoleAgents lists the console agents a member may pick, each with
	// its skills, and the docs site's address.
	ConsoleAgents(ctx context.Context) (ConsoleAgentList, error)

	// The AI settings, an admin's. Each change is a console action.

	// Providers lists the providers Bifrost runs, with their status.
	//
	// UC-MOD-12
	Providers(ctx context.Context) ([]Provider, error)
	// ProviderModels lists a provider's catalog in Bifrost.
	//
	// UC-MOD-12
	ProviderModels(ctx context.Context, name string) ([]CatalogModel, error)
	// Models lists the models agents use or that have a price or tags.
	//
	// UC-MOD-12
	Models(ctx context.Context) (ModelList, error)
	// SetModelTags replaces a model's tags.
	//
	// UC-MOD-12 · UC-SHR-02
	SetModelTags(ctx context.Context, caller authn.ConsoleMember, in ModelTags) (ModelTags, error)
	// SetModelPrice writes a model's price.
	//
	// UC-MOD-12 · UC-SHR-02
	SetModelPrice(ctx context.Context, caller authn.ConsoleMember, in ModelPrice) (ModelPrice, error)
	// Agents lists the app and console agents.
	//
	// UC-MOD-12
	Agents(ctx context.Context) ([]AgentView, error)
	// CreateAgent makes a console agent.
	//
	// UC-MOD-12 A1 · UC-SHR-02
	CreateAgent(ctx context.Context, caller authn.ConsoleMember, in NewAgent) (AgentView, error)
	// UpdateAgent changes an agent.
	//
	// UC-MOD-12 · UC-SHR-02 · NFR-CONC-01
	UpdateAgent(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, in AgentPatch) (AgentView, error)
	// AgentVersions lists an agent's instructions' versions.
	//
	// UC-MOD-12 A3
	AgentVersions(ctx context.Context, id uuid.UUID) ([]AgentVersion, error)
	// Reconcile writes the agents, their callers and the prices into
	// Bifrost and hands the key ring the keys.
	//
	// UC-MOD-12
	Reconcile(ctx context.Context) error
	// Spend reads the daily spend from one date to another, in all and by
	// agent.
	//
	// UC-MOD-12 A4
	Spend(ctx context.Context, caller authn.ConsoleMember, from, to string) (Spend, error)
	// AgentUsage counts each agent's requests over a range.
	//
	// UC-MOD-12 A4
	AgentUsage(ctx context.Context, caller authn.ConsoleMember, rng string) ([]AgentUsage, error)
	// AgentActivity counts the console agents' calls, turns, approvals
	// and rate limit refusals over a range.
	//
	// UC-MOD-12 A4
	AgentActivity(ctx context.Context, caller authn.ConsoleMember, rng string) (Activity, error)
	// Guardrails reads what the guard does to what the console agent
	// reads; SetGuardrails replaces it from the next turn on.
	//
	// UC-MOD-12 · UC-SHR-02
	Guardrails(ctx context.Context) (Guardrails, error)
	SetGuardrails(ctx context.Context, caller authn.ConsoleMember, in Guardrails) (Guardrails, error)
	// Skills lists the org's skills. UploadSkill keeps a skill an admin
	// uploads for review; DiscardSkillUpload drops it and InstallSkill
	// installs it. RemoveSkill removes an uploaded skill, and
	// SetAgentSkill turns one on or off for a console agent.
	//
	// UC-MOD-12 · UC-SHR-02
	Skills(ctx context.Context) (SkillList, error)
	UploadSkill(ctx context.Context, caller authn.ConsoleMember, file string, body io.Reader) (SkillUploadView, error)
	DiscardSkillUpload(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	InstallSkill(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (SkillView, error)
	RemoveSkill(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	SetAgentSkill(ctx context.Context, caller authn.ConsoleMember, skill, agent uuid.UUID, on bool) (SkillView, error)
	// Connectors lists the org's connectors, remote MCP servers, each with
	// the console agents that have it on; Connector reads one.
	//
	// UC-MOD-12
	Connectors(ctx context.Context) (ConnectorList, error)
	Connector(ctx context.Context, id uuid.UUID) (ConnectorView, error)
	// CreateConnector adds a connector, on for no agent: it connects and
	// lists the server's tools at once, and saves it however that went.
	//
	// UC-MOD-12 · UC-SHR-02
	CreateConnector(ctx context.Context, caller authn.ConsoleMember, in NewConnector) (ConnectorView, error)
	// UpdateConnector changes one; a new address or credentials connect
	// again. RefreshConnector connects again and relists.
	//
	// UC-MOD-12 · UC-SHR-02 · NFR-CONC-01
	UpdateConnector(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, in ConnectorPatch) (ConnectorView, error)
	RefreshConnector(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (ConnectorView, error)
	// DeleteConnector removes one from the org and its agents.
	//
	// UC-MOD-12 · UC-SHR-02
	DeleteConnector(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	// SetAgentConnector turns a connector on or off for a console agent.
	//
	// UC-MOD-12 · UC-SHR-02
	SetAgentConnector(ctx context.Context, caller authn.ConsoleMember, connector, agent uuid.UUID, on bool) (ConnectorView, error)
	// Marketplaces lists the plugin marketplaces, GitHub repos with a
	// Claude Code marketplace; AddMarketplace adds one, read at once, and
	// RefreshMarketplace reads it again. RemoveMarketplace removes one,
	// and MarketplacePlugins lists a marketplace's plugins.
	//
	// UC-MOD-12 · UC-SHR-02
	Marketplaces(ctx context.Context) (MarketplaceList, error)
	AddMarketplace(ctx context.Context, caller authn.ConsoleMember, in NewMarketplace) (MarketplaceView, error)
	RefreshMarketplace(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (MarketplaceView, error)
	RemoveMarketplace(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	MarketplacePlugins(ctx context.Context, id uuid.UUID) (PluginEntryList, error)
	// ReviewPlugin reads a marketplace's plugin for review, UploadPlugin
	// one an admin uploads; GetPluginReview reads a review,
	// DiscardPluginReview drops it, and InstallPlugin installs it with an
	// admin's choices.
	//
	// UC-MOD-12 · UC-SHR-02
	ReviewPlugin(ctx context.Context, caller authn.ConsoleMember, in NewPluginReview) (PluginReviewView, error)
	UploadPlugin(ctx context.Context, caller authn.ConsoleMember, file string, body io.Reader) (PluginReviewView, error)
	GetPluginReview(ctx context.Context, id uuid.UUID) (PluginReviewView, error)
	DiscardPluginReview(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	InstallPlugin(ctx context.Context, caller authn.ConsoleMember, review uuid.UUID, in PluginChoices) (PluginView, error)
	// Plugins lists the org's plugins and Plugin reads one; UpdatePlugin
	// changes its choices, RemovePlugin removes it, and SetAgentPlugin
	// turns it on or off for a console agent.
	//
	// UC-MOD-12 · UC-SHR-02 · NFR-CONC-01
	Plugins(ctx context.Context) (PluginList, error)
	Plugin(ctx context.Context, id uuid.UUID) (PluginView, error)
	UpdatePlugin(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, in PluginPatch) (PluginView, error)
	RemovePlugin(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error
	SetAgentPlugin(ctx context.Context, caller authn.ConsoleMember, id, agent uuid.UUID, on bool) (PluginView, error)
	// SweepPlugins deletes the old reviews and the bundles nothing names.
	SweepPlugins(ctx context.Context) error
	// SyncDocs writes the docs skill anew when the docs site changed.
	SyncDocs(ctx context.Context) error
	// SweepSkills deletes the old uploads and the bundles nothing names.
	SweepSkills(ctx context.Context) error
	// RevealHidden reads a personal value the guard hid from a
	// conversation's agent, for a member who may open it.
	//
	// UC-MOD-08
	RevealHidden(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, name string) (HiddenValue, error)
	// Order reads an order for the console's order page, recording the
	// read of its tickets for caller.
	Order(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (ConsoleOrder, error)
	// Listing reads a listing for the console's listing page, recording
	// the read of its reports for caller.
	Listing(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (ConsoleListing, error)
	// SweepReads deletes the reads and the agent's API calls older than
	// ReadsKeptFor, blanks the command outputs as old, erases the hidden
	// values unseen as long, deletes the
	// conversations idle for ConversationsKeptFor and the memory notes
	// forgotten for domain.ForgottenKeptFor.
	//
	// NFR-PRIV-02
	SweepReads(ctx context.Context) error
	// AccountDeleted blanks the command outputs of the conversation about
	// a deleted account and erases its hidden values; the worker calls it on account.deleted, and a
	// second call finds nothing.
	AccountDeleted(ctx context.Context, account uuid.UUID) error
	// ForgetPersonal erases an erased account's contact data from every
	// conversation that hid it; account calls it before the erasure.
	accountsvc.PersonalForgetter
}

// ReadsKeptFor is how long a read of personal data stays recorded, and a
// command's output kept.
const ReadsKeptFor = 90 * 24 * time.Hour

// ConversationsKeptFor is how long a conversation stays after its last
// activity; then it goes with what it holds.
const ConversationsKeptFor = 180 * 24 * time.Hour

// Deps is what New builds Agent from.
type Deps struct {
	Reads         repository.Reads
	Settings      repository.Settings
	Conversations repository.Conversations
	Workspaces    repository.Workspaces
	Secrets       repository.Secrets
	Guard         repository.Guard
	Egress        repository.Egress
	Memory        repository.Memory
	Skills        repository.Skills
	// Connectors are the org's remote MCP servers, which MCPHTTP reaches:
	// a client that dials only public addresses.
	Connectors repository.Connectors
	MCPHTTP    *http.Client
	// Plugins are the org's plugins and their marketplaces, which GitHub
	// reads.
	Plugins repository.Plugins
	GitHub  GitHub
	// Box seals the conversations' secrets and hidden values; GuardKey
	// keys the hidden values' digests.
	Box      Sealer
	GuardKey []byte
	// Files are the files members attach to messages, whose bytes are
	// in Objects.
	Files   repository.Files
	Objects Objects
	// Ops is the console operations an agent may be given.
	Ops domain.Catalog
	// Gateway is Bifrost's admin API, and Ring the server's virtual keys,
	// which a turn's key comes from.
	Gateway bifrost.Admin
	Ring    *bifrost.Ring
	// Console names the console's members, and keeps the audit log.
	Console consolesvc.Service
	// The services the record pages read.
	Accounts accountsvc.Service
	Catalog  catalogsvc.Service
	Deals    dealsvc.Service
	Shipping shippingsvc.Service
	Support  supportsvc.Service
	Trust    trustsvc.Service
	// TextMin and PhotoMin are the similarity floors of the listing page's
	// price guide.
	TextMin, PhotoMin float64
	// Runtime is the agent runtime, at AGENT_URL. Its HTTP
	// client has no timeout, as a turn's stream lasts the turn.
	Runtime *client.Client
	// Tools are a turn's tools: one per operation it may call, run with
	// the turn's token (the handler's Tools).
	// hide, if set, hides the personal data in their results.
	Tools func(ops []domain.Operation, token string, hide HideResult) *client.Source
	// Web searches the web for a turn whose agent has web search.
	Web WebSearch
	// Docs reads the docs site, which the docs skill is written from, on
	// the internal network; DocsPublicURL is its address the skill links.
	Docs          DocsSite
	DocsPublicURL string
	Now           func() time.Time
	Log           *slog.Logger
}

// WebSearch searches the web (searxng.Client).
type WebSearch interface {
	Search(ctx context.Context, query string) ([]searxng.Result, error)
}

// Objects is the object store the files members attach are kept in, a
// private key each (objectstore.Store).
type Objects interface {
	Put(ctx context.Context, key, contentType string, r io.Reader, size int64) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	// PresignInternalGet is a URL the agent runtime reads key at.
	PresignInternalGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	// PresignInternalPut is a URL the agent runtime writes key at.
	PresignInternalPut(ctx context.Context, key string, ttl time.Duration) (string, error)
}

// Agent implements Service in this process.
type Agent struct {
	d       Deps
	limiter *limiter
	hub     *hub
	pool    *connectorPool
	// runs are the runs this replica follows, which StopRuns cancels.
	runs     sync.WaitGroup
	runsCtx  context.Context //nolint:containedctx // the runs outlive the requests that start them, until StopRuns.
	stopRuns context.CancelFunc
}

var _ Service = (*Agent)(nil)

func New(d Deps) *Agent {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Agent{d: d, limiter: newLimiter(), hub: newHub(), pool: newConnectorPool(), runsCtx: ctx, stopRuns: cancel}
}
