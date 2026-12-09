package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

type agentMemory struct {
	Items []struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	} `json:"items"`
	UsedBytes int `json:"used_bytes"`
	MaxBytes  int `json:"max_bytes"`
}

// memoryCall makes a call of den's memory tool in turn's held run.
func memoryCall(t *testing.T, turn string, input any) stubResult {
	t.Helper()
	res, ok := agentStub.callOf(turn, "memory", "update", input)
	if !ok {
		t.Fatalf("turn %s took no memory call", turn)
	}
	return res
}

// firstNotes runs a turn in conversation and returns the notes and the
// context of the message it started with.
func firstNotes(t *testing.T, s consoleSession, conversation string) (ids []string, msgContext string) {
	t.Helper()
	started := ask(t, s, conversation, "Tiếp")
	waitTurn(t, s, started.TurnID)
	ran := agentStub.ran(started.TurnID)
	last := ran.History[len(ran.History)-1]
	ids = make([]string, 0, len(last.Memory))
	for _, n := range last.Memory {
		ids = append(ids, n.ID)
	}
	return ids, last.Context
}

// The Console assistant keeps notes about each member between
// conversations: its memory tool forgets and keeps them as a whole within
// the runtime's budget, and a conversation's message carries them when the
// model goes by another set. A member lists, forgets and restores theirs.
func TestConsoleAgentMemory(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	hoa := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	conv := newConversation(t, lan)

	held := hold(t, lan, conv.ID)
	if ran := agentStub.ran(held.TurnID); !ran.MemoryTool || len(ran.History[len(ran.History)-1].Memory) != 0 {
		t.Fatalf("the first turn's memory tool %v, notes %+v", ran.MemoryTool, ran.History)
	}
	var added struct {
		Added []string `json:"added"`
	}
	res := memoryCall(t, held.TurnID, map[string]any{"add": []string{"Lan muốn câu trả lời ngắn.", "Lan lo các vé GHTK."}})
	if err := json.Unmarshal(res.Output, &added); err != nil || res.Error != "" || len(added.Added) != 2 {
		t.Fatalf("the first update %+v", res)
	}
	big := slices.Repeat([]string{strings.Repeat("x", 190)}, 30)
	if res = memoryCall(t, held.TurnID, map[string]any{"add": big}); !strings.Contains(res.Error, "memory is full") {
		t.Fatalf("an update over the budget %+v", res)
	}
	if res = memoryCall(t, held.TurnID, map[string]any{"add": []string{"hai\ndòng"}}); res.Error == "" {
		t.Fatalf("a note of two lines %+v", res)
	}
	changed := added
	res = memoryCall(t, held.TurnID, map[string]any{"delete": []string{added.Added[0]}, "add": []string{"Lan muốn trả lời tối đa hai câu."}})
	if err := json.Unmarshal(res.Output, &changed); err != nil || len(changed.Added) != 1 {
		t.Fatalf("the change %+v", res)
	}
	expectStatus(t, control(t, lan, held.TurnID, "stop", nil), http.StatusAccepted)
	waitTurn(t, lan, held.TurnID)
	if events := string(consoleCall(t, lan, "GET", agentPath+"/turns/"+held.TurnID+"/events", nil).Body); strings.Count(events,
		`"type":"memory.updated"`) != 2 {
		t.Errorf("the memory events in %s", events)
	}

	mem := expect[agentMemory](t, consoleCall(t, lan, "GET", agentPath+"/memory", nil), http.StatusOK)
	if len(mem.Items) != 2 || mem.Items[0].ID != added.Added[1] || mem.Items[1].ID != changed.Added[0] || mem.MaxBytes != 4096 ||
		mem.UsedBytes == 0 {
		t.Fatalf("lan's memory %+v", mem)
	}
	if other := expect[agentMemory](t, consoleCall(t, hoa, "GET", agentPath+"/memory", nil), http.StatusOK); len(other.Items) != 0 {
		t.Fatalf("hoa's memory %+v", other)
	}

	// A new conversation's first message carries the notes; the next one
	// does not while they stay as the model read them.
	fresh := newConversation(t, lan).ID
	if ids, _ := firstNotes(t, lan, fresh); !slices.Equal(ids, []string{added.Added[1], changed.Added[0]}) {
		t.Fatalf("the new conversation's notes %v", ids)
	}
	if ids, _ := firstNotes(t, lan, fresh); len(ids) != 0 {
		t.Fatalf("an unchanged set sent again: %v", ids)
	}

	// A note forgotten in the console: the next message carries the rest.
	expectStatus(t, consoleCall(t, lan, "DELETE", agentPath+"/memory/"+added.Added[1], nil), http.StatusNoContent)
	expectStatus(t, consoleCall(t, lan, "DELETE", agentPath+"/memory/"+added.Added[1], nil), http.StatusNoContent)
	check(t, "another member's note", consoleCall(t, hoa, "DELETE", agentPath+"/memory/"+changed.Added[0], nil), 404,
		"agent_memory_note_not_found")
	if ids, _ := firstNotes(t, lan, fresh); !slices.Equal(ids, []string{changed.Added[0]}) {
		t.Fatalf("the notes after a forget %v", ids)
	}
	restored := expect[struct {
		ID string `json:"id"`
	}](t, consoleCall(t, lan, "POST", agentPath+"/memory/"+added.Added[1]+"/restore", nil), http.StatusOK)
	if restored.ID != added.Added[1] {
		t.Fatalf("restored %+v", restored)
	}
	expectStatus(t, consoleCall(t, lan, "POST", agentPath+"/memory/"+added.Added[1]+"/restore", nil), http.StatusOK)
	check(t, "a note never kept", consoleCall(t, lan, "POST", agentPath+"/memory/nzzzzzz/restore", nil), 404, "agent_memory_note_not_found")
	check(t, "a note id of another shape", consoleCall(t, lan, "DELETE", agentPath+"/memory/a.b", nil), 400, "")

	// Forget all: the model reads that its notes are gone, once.
	expectStatus(t, consoleCall(t, lan, "DELETE", agentPath+"/memory", nil), http.StatusNoContent)
	if mem = expect[agentMemory](t, consoleCall(t, lan, "GET", agentPath+"/memory", nil), http.StatusOK); len(mem.Items) != 0 || mem.UsedBytes != 0 {
		t.Fatalf("the memory after forget all %+v", mem)
	}
	if ids, ctx := firstNotes(t, lan, fresh); len(ids) != 0 || !strings.Contains(ctx, "no longer hold") {
		t.Fatalf("the message after forget all: %v, %q", ids, ctx)
	}
	if _, ctx := firstNotes(t, lan, fresh); strings.Contains(ctx, "no longer hold") {
		t.Fatalf("the cleared notes told again: %q", ctx)
	}

	// A forgotten note that no longer fits is not restored.
	again := hold(t, lan, newConversation(t, lan).ID)
	var one struct {
		Added []string `json:"added"`
	}
	if err := json.Unmarshal(memoryCall(t, again.TurnID, map[string]any{"add": []string{strings.Repeat("y", 190)}}).Output, &one); err != nil ||
		len(one.Added) != 1 {
		t.Fatalf("one note %v", err)
	}
	expectStatus(t, consoleCall(t, lan, "DELETE", agentPath+"/memory/"+one.Added[0], nil), http.StatusNoContent)
	if res = memoryCall(t, again.TurnID, map[string]any{"add": slices.Repeat([]string{strings.Repeat("x", 190)}, 20)}); res.Error != "" {
		t.Fatalf("notes up to the budget %+v", res)
	}
	check(t, "a note past the budget", consoleCall(t, lan, "POST", agentPath+"/memory/"+one.Added[0]+"/restore", nil), 409,
		"agent_memory_full")
	check(t, "a restore of another shape", consoleCall(t, lan, "POST", agentPath+"/memory/a.b/restore", nil), 400, "")
	expectStatus(t, control(t, lan, again.TurnID, "stop", nil), http.StatusAccepted)

	// An agent without memory has no tool and reads no notes.
	suffix := strings.ToLower(newID()[:8])
	plain := expect[aiAgent](t, consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Plain " + suffix, "slug": "plain-" + suffix, "model": haiku, "instructions": "Answer.",
	}), 201)
	if plain.Runtime.Memory {
		t.Fatalf("a new agent's runtime %+v", plain.Runtime)
	}
	minhHeld := hold(t, minh, newConversation(t, minh).ID)
	memoryCall(t, minhHeld.TurnID, map[string]any{"add": []string{"Minh đọc báo cáo trước."}})
	expectStatus(t, control(t, minh, minhHeld.TurnID, "stop", nil), http.StatusAccepted)
	other := ask(t, minh, newConversation(t, minh).ID, "Xin chào", plain.ID)
	waitTurn(t, minh, other.TurnID)
	if ran := agentStub.ran(other.TurnID); ran.MemoryTool || len(ran.History[len(ran.History)-1].Memory) != 0 {
		t.Fatalf("an agent without memory got the tool %v, notes %+v", ran.MemoryTool, ran.History)
	}
	// A record's conversation is every member's, so it reads no one's notes.
	account, _ := newAccount(t)
	shared := ask(t, minh, newConversation(t, minh, "account", account.Account.ID).ID, "Xin chào")
	waitTurn(t, minh, shared.TurnID)
	if ran := agentStub.ran(shared.TurnID); ran.MemoryTool || len(ran.History[len(ran.History)-1].Memory) != 0 {
		t.Fatalf("a shared conversation got the tool %v, notes %+v", ran.MemoryTool, ran.History)
	}

	signedOut := consoleSession{}
	expectStatus(t, consoleCall(t, signedOut, "GET", agentPath+"/memory", nil), 401)
	expectStatus(t, consoleCall(t, signedOut, "DELETE", agentPath+"/memory", nil), 401)
	expectStatus(t, consoleCall(t, signedOut, "DELETE", agentPath+"/memory/n2345", nil), 401)
	expectStatus(t, consoleCall(t, signedOut, "POST", agentPath+"/memory/n2345/restore", nil), 401)
}
