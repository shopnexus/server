package domain

import "time"

// A turn's status, as agent_turns stores it and the console reads it.
// Only running holds the conversation; the others take a new message, and
// the conversation's last turn may resume.
const (
	TurnRunning   = "running"
	TurnPaused    = "paused"
	TurnStopped   = "stopped"
	TurnSucceeded = "succeeded"
	TurnFailed    = "failed"
	TurnTimedOut  = "timed_out"
)

// TurnDeadline is the longest a console turn's run may go on; its token and
// workspace upload last as long. The agent service's TURN_MAX_DEADLINE caps
// it too, so keep that no shorter.
const TurnDeadline = 30 * time.Minute

// Why the runtime ended a run without an error (its TurnResult.Stop).
const (
	StopDone     = "done"
	StopDeadline = "deadline"
	StopPaused   = "paused"
	StopStopped  = "stopped"
	StopBudget   = "budget" // the model gateway refused: the agent's budget is spent
	// StopRateLimit: the model gateway kept refusing for its rate limit,
	// after the runtime waited it out.
	StopRateLimit = "rate_limit"
	// StopContextFull: the history no longer fits the model's window.
	StopContextFull = "context_full"
	// StopLoop: the same calls returned the same results several steps in
	// a row.
	StopLoop = "loop"
)

// StatusOf is the status a run ends a turn in, from the runtime's stop
// reason and error.
func StatusOf(stop, err string) string {
	switch {
	case err != "", stop == StopBudget, stop == StopRateLimit, stop == StopContextFull, stop == StopLoop:
		return TurnFailed
	case stop == StopPaused:
		return TurnPaused
	case stop == StopStopped:
		return TurnStopped
	case stop == StopDeadline:
		return TurnTimedOut
	default:
		return TurnSucceeded
	}
}

// Message is one message of a conversation's history, the agent runtime's
// agent.Message as it travels in JSON. The server stores it whole and reads
// only Role and Meta.
type Message struct {
	Role    string `json:"role"`
	Context string `json:"context,omitempty"`
	Content string `json:"content,omitempty"`
	// Skills are the skills a member chose for the message, by name.
	Skills     []string   `json:"skills,omitempty"`
	Reasoning  string     `json:"reasoning,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	IsError    bool       `json:"is_error,omitempty"`
	// Notice marks a user message the runtime wrote, such as where a
	// message's files are; Meta is the server's own data on a member's.
	Notice bool  `json:"notice,omitempty"`
	Meta   *Meta `json:"meta,omitempty"`
	// Compaction is set on a compaction's marker: requests start from it.
	Compaction *Compaction `json:"compaction,omitempty"`
}

// Compaction is what the console shows of a compaction's marker; the
// stored message keeps the runtime's whole record.
type Compaction struct {
	Number  int    `json:"number"`
	Summary string `json:"summary"`
}

// ToolCall is a command the model ran in its sandbox.
type ToolCall struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input string `json:"input"`
}

// The approval of a change an agent asked for.
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
	ApprovalFailed   = "failed"
)
