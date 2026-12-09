package service

import (
	"slices"
	"testing"

	"github.com/den-agent/den/agent"
)

// The model goes by the newest set a member's message carried or a
// compaction restated, changed by each applied update after it; the view
// names what an update forgot from that set.
func TestNotesSeen(t *testing.T) {
	t.Parallel()
	a, b, c := agent.Note{ID: "na", Text: "A"}, agent.Note{ID: "nb", Text: "B"}, agent.Note{ID: "nc", Text: "C"}
	update := agent.Message{Role: agent.RoleUser, Notice: true, MemoryChange: &agent.MemoryChange{Delete: []string{"na"}, Add: []agent.Note{c}}}
	history := []agent.Message{
		{Role: agent.RoleUser, Content: "?", Memory: []agent.Note{a, b}},
		{Role: agent.RoleAssistant, Content: "ok"},
		update,
		{Role: agent.RoleUser, Content: "again"},
	}
	if got := notesSeen(history); !sameNotes(got, []agent.Note{b, c}) {
		t.Errorf("after an update %+v", got)
	}
	if got := memoryUpdateOf([]agent.Note{a, b}, &update); len(got.Forgot) != 1 || got.Forgot[0].Text != "A" ||
		len(got.Kept) != 1 || got.Kept[0].ID != "nc" {
		t.Errorf("the update's view %+v", got)
	}
	if memoryUpdateOf(nil, &history[1]) != nil {
		t.Error("a reply has no update")
	}
	marker := agent.Message{Role: agent.RoleUser, Notice: true, Compaction: &agent.Compaction{Memory: []agent.Note{a}}}
	if got := notesSeen(append(slices.Clone(history), marker)); !sameNotes(got, []agent.Note{a}) {
		t.Errorf("after a compaction %+v", got)
	}
	cleared := agent.Message{Role: agent.RoleUser, Context: "Time: now\n" + memoryCleared, Content: "?"}
	if got := notesSeen(append(slices.Clone(history), cleared)); len(got) != 0 {
		t.Errorf("after the notes were forgotten %+v", got)
	}
	if !sameNotes([]agent.Note{a, b}, []agent.Note{b, a}) || sameNotes([]agent.Note{a}, []agent.Note{{ID: "na", Text: "A2"}}) {
		t.Error("sameNotes")
	}
}

// With memory off, a message after notes the model read says they no
// longer hold, once; a chat that read none is left as it is.
func TestWithNotesOff(t *testing.T) {
	t.Parallel()
	var s Agent
	read := make([]agent.Message, 0, 3)
	read = append(read, agent.Message{Role: agent.RoleUser, Content: "?", Memory: []agent.Note{{ID: "na", Text: "A"}}}, agent.Message{Role: agent.RoleUser, Content: "again"})
	if _, err := s.withNotes(t.Context(), [16]byte{}, false, read, 1); err != nil || read[1].Context != memoryCleared {
		t.Fatalf("after notes, context %q, err %v", read[1].Context, err)
	}
	read = append(read, agent.Message{Role: agent.RoleUser, Content: "more"})
	if _, err := s.withNotes(t.Context(), [16]byte{}, false, read, 2); err != nil || read[2].Context != "" {
		t.Fatalf("once cleared, context %q, err %v", read[2].Context, err)
	}
}
