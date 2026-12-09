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
	"github.com/shopnexus/server/internal/platform/authn"
)

// NoteView is the AgentMemoryNote schema.
type NoteView struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

// MemoryView is the AgentMemory schema.
type MemoryView struct {
	Items     []NoteView `json:"items"`
	UsedBytes int        `json:"used_bytes"`
	MaxBytes  int        `json:"max_bytes"`
}

// NoteText is the AgentMemoryNoteText schema.
type NoteText struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// MemoryUpdate is the AgentMemoryUpdate schema: what one memory update
// changed.
type MemoryUpdate struct {
	Kept   []NoteText `json:"kept"`
	Forgot []NoteText `json:"forgot"`
}

func noteView(n repository.Note) NoteView {
	return NoteView{ID: n.ID, Text: n.Text, CreatedAt: n.CreatedAt}
}

func agentNotes(rows []repository.Note) []agent.Note {
	out := make([]agent.Note, 0, len(rows))
	for _, n := range rows {
		out = append(out, agent.Note{ID: n.ID, Text: n.Text})
	}
	return out
}

func noteTexts(rows []repository.Note) []NoteText {
	out := make([]NoteText, 0, len(rows))
	for _, n := range rows {
		out = append(out, NoteText{ID: n.ID, Text: n.Text})
	}
	return out
}

// Memory lists the notes the console agent keeps about caller, with what
// they take of the runtime's budget.
func (s *Agent) Memory(ctx context.Context, caller authn.ConsoleMember) (MemoryView, error) {
	rows, err := s.d.Memory.Notes(ctx, caller.MemberID)
	if err != nil {
		return MemoryView{}, fmt.Errorf("list the memory notes: %w", err)
	}
	out := MemoryView{Items: make([]NoteView, 0, len(rows)), UsedBytes: agent.MemoryBytes(agentNotes(rows)), MaxBytes: domain.MemoryBudget}
	for _, n := range rows {
		out.Items = append(out.Items, noteView(n))
	}
	return out, nil
}

// ForgetNote forgets one of caller's notes; the next message of each
// conversation carries the notes without it.
func (s *Agent) ForgetNote(ctx context.Context, caller authn.ConsoleMember, id string) error {
	switch err := s.d.Memory.ForgetNote(ctx, caller.MemberID, id, s.d.Now().UTC().Truncate(time.Microsecond)); {
	case errors.Is(err, repository.ErrNotFound):
		return domain.ErrNoteNotFound
	case err != nil:
		return fmt.Errorf("forget the memory note: %w", err)
	}
	return nil
}

// ForgetMemory forgets every note of caller's.
func (s *Agent) ForgetMemory(ctx context.Context, caller authn.ConsoleMember) error {
	if err := s.d.Memory.ForgetNotes(ctx, caller.MemberID, s.d.Now().UTC().Truncate(time.Microsecond)); err != nil {
		return fmt.Errorf("forget the memory notes: %w", err)
	}
	return nil
}

// RestoreNote keeps a note caller or the agent forgot again, within
// domain.ForgottenKeptFor and the runtime's budget.
func (s *Agent) RestoreNote(ctx context.Context, caller authn.ConsoleMember, id string) (NoteView, error) {
	since := s.d.Now().UTC().Add(-domain.ForgottenKeptFor)
	n, err := s.d.Memory.RestoreNote(ctx, caller.MemberID, id, since, domain.MemoryBudget)
	if _, full := errors.AsType[*repository.FullError](err); full {
		return NoteView{}, domain.ErrMemoryFull
	}
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return NoteView{}, domain.ErrNoteNotFound
	case err != nil:
		return NoteView{}, fmt.Errorf("restore the memory note: %w", err)
	}
	return noteView(n), nil
}

// updateMemory runs a call of den's memory tool for a turn: it forgets
// and keeps the turn's member's notes as a whole, within the runtime's
// budget, and tells the turn's stream what changed. Its errors are what
// the model reads.
func (s *Agent) updateMemory(ctx context.Context, t repository.Turn, u api.MemoryUpdate) (api.MemoryUpdated, error) {
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	add := make([]repository.Note, 0, len(u.Add))
	for i, text := range u.Add {
		if !domain.ValidNote(text) {
			return api.MemoryUpdated{}, fmt.Errorf("nothing was saved: note %d is not one line of 1 to %d characters", i+1, domain.MaxNoteRunes)
		}
		add = append(add, repository.Note{ID: domain.NewNoteID(), Text: text, CreatedAt: now.Add(time.Duration(i) * time.Microsecond)})
	}
	forgot, err := s.d.Memory.UpdateNotes(ctx, t.MemberID, u.Delete, add, domain.MemoryBudget, now)
	if full, ok := errors.AsType[*repository.FullError](err); ok {
		return api.MemoryUpdated{}, client.MemoryFull(full.Need, domain.MemoryBudget) //nolint:wrapcheck // the model reads den's words
	}
	switch {
	case errors.Is(err, repository.ErrTaken):
		return api.MemoryUpdated{}, errors.New("nothing was saved: a new note's id was taken; call again")
	case err != nil:
		s.d.Log.ErrorContext(ctx, "agent: update the memory notes", "turn_id", t.ID, "err", err)
		return api.MemoryUpdated{}, errors.New("nothing was saved: the notes could not be stored; try again later")
	}
	out := api.MemoryUpdated{Added: make([]string, 0, len(add))}
	for _, n := range add {
		out.Added = append(out.Added, n.ID)
	}
	if len(add)+len(forgot) > 0 {
		s.emitEvent(ctx, t.ID, "memory.updated", MemoryUpdate{Kept: noteTexts(add), Forgot: noteTexts(forgot)})
	}
	return out, nil
}

// memoryCleared is the context line of a message whose model read notes
// that no longer hold: all forgotten, or memory off; den takes no empty
// set of notes.
const memoryCleared = "The memory notes shown earlier no longer hold; none are kept now."

// memoryOn says whether a's turns in c keep notes: a has memory on and c is
// a member's own, since a record's conversation is every member's.
func memoryOn(a repository.Agent, c repository.Conversation) bool {
	return a.Runtime.Memory && c.SubjectKind == ""
}

// withNotes is the user message a turn starts with, history[at], with the
// member's kept notes, none when memory is off, when the model goes by
// another set: on the conversation's first message, and after a change
// made outside it.
func (s *Agent) withNotes(ctx context.Context, member uuid.UUID, on bool, history []agent.Message, at int) (json.RawMessage, error) {
	m := history[at]
	if m.Role == agent.RoleUser && !m.Notice {
		var kept []agent.Note
		if on {
			rows, err := s.d.Memory.Notes(ctx, member)
			if err != nil {
				return nil, fmt.Errorf("read the memory notes: %w", err)
			}
			kept = fitNotes(agentNotes(rows))
		}
		switch seen := notesSeen(history[:at]); {
		case sameNotes(kept, seen):
		case len(kept) > 0:
			m.Memory = kept
		default:
			m.Context = strings.TrimSpace(m.Context + "\n" + memoryCleared)
		}
	}
	history[at] = m
	b, err := json.Marshal(&m)
	if err != nil {
		return nil, fmt.Errorf("encode the first message: %w", err)
	}
	return b, nil
}

// fitNotes is notes up to the runtime's budget, which the stored ones
// fit unless the budget shrank.
func fitNotes(notes []agent.Note) []agent.Note {
	for len(notes) > 0 && agent.MemoryBytes(notes) > domain.MemoryBudget {
		notes = notes[:len(notes)-1]
	}
	return notes
}

// notesSeen is the set of notes the model goes by after history.
func notesSeen(history []agent.Message) []agent.Note {
	var seen []agent.Note
	for i := range history {
		seen = nextNotes(seen, &history[i])
	}
	return seen
}

// nextNotes is the set of notes the model goes by after m: a compaction's
// marker restates it, a member's message may replace it, the notice of an
// applied memory update changes it, and memoryCleared empties it.
func nextNotes(seen []agent.Note, m *agent.Message) []agent.Note {
	switch {
	case m.Compaction != nil:
		return slices.Clone(m.Compaction.Memory)
	case m.Role == agent.RoleUser && !m.Notice && len(m.Memory) > 0:
		return slices.Clone(m.Memory)
	case m.Role == agent.RoleUser && !m.Notice && strings.Contains(m.Context, memoryCleared):
		return nil
	case m.MemoryChange != nil:
		out := slices.DeleteFunc(slices.Clone(seen), func(n agent.Note) bool { return slices.Contains(m.MemoryChange.Delete, n.ID) })
		return append(out, m.MemoryChange.Add...)
	default:
		return seen
	}
}

// sameNotes says whether a and b hold the same notes, in any order.
func sameNotes(a, b []agent.Note) bool {
	if len(a) != len(b) {
		return false
	}
	for _, n := range a {
		if !slices.Contains(b, n) {
			return false
		}
	}
	return true
}

// memoryUpdateOf is what the notice m of an applied memory update
// changed, with the forgotten notes' texts from seen, the notes before it.
func memoryUpdateOf(seen []agent.Note, m *agent.Message) *MemoryUpdate {
	if m.MemoryChange == nil {
		return nil
	}
	out := &MemoryUpdate{Kept: []NoteText{}, Forgot: []NoteText{}}
	for _, n := range m.MemoryChange.Add {
		out.Kept = append(out.Kept, NoteText{ID: n.ID, Text: n.Text})
	}
	for _, n := range seen {
		if slices.Contains(m.MemoryChange.Delete, n.ID) {
			out.Forgot = append(out.Forgot, NoteText{ID: n.ID, Text: n.Text})
		}
	}
	return out
}
