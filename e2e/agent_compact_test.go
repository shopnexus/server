package e2e

import (
	"net/http"
	"strings"
	"testing"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

type agentAsideAnswer struct {
	Answer string `json:"answer"`
	Error  string `json:"error"`
}

func TestConsoleAgentCompactAndAside(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	hoa := signInMember(t, consoledomain.RoleModerator)
	conv := newConversation(t, lan)
	base := agentPath + "/conversations/" + conv.ID
	compact := func(s consoleSession, focus string) Response {
		return consoleCall(t, s, "POST", base+"/compact", map[string]string{"focus": focus})
	}
	aside := func(s consoleSession, q string) Response {
		return consoleCall(t, s, "POST", base+"/aside", map[string]string{"question": q})
	}

	check(t, "a compaction with no turn", compact(lan, ""), 409, "agent_nothing_to_compact")
	check(t, "a question aside with no turn", aside(lan, "Bạn đã làm gì?"), 409, "agent_conversation_empty")
	waitTurn(t, lan, ask(t, lan, conv.ID, "Đơn SN-7 sao rồi?").TurnID)

	// Aside with no turn running: a turn of the last turn's agent that the
	// server keeps nowhere.
	if got := expect[agentAsideAnswer](t, aside(lan, "Bạn vừa làm gì?"), http.StatusOK); got.Answer != "Bên lề: Bạn vừa làm gì?" {
		t.Fatalf("the answer aside %+v", got)
	}
	check(t, "an empty question aside", aside(lan, "\u200b"), 422, "agent_input_rejected")
	check(t, "a question aside without one", consoleCall(t, lan, "POST", base+"/aside", map[string]any{}), 400, "")
	check(t, "another member's conversation aside", aside(hoa, "?"), 404, "agent_conversation_not_found")

	started := expect[agentTurnStarted](t, compact(lan, "đơn SN-7"), http.StatusAccepted)
	if turn := waitTurn(t, lan, started.TurnID); turn.Status != "succeeded" || turn.Stop != "done" {
		t.Fatalf("the compaction's turn %+v", turn)
	}
	if sent := agentStub.ran(started.TurnID); sent.Compact == nil || *sent.Compact != "đơn SN-7" || len(sent.History) != 2 {
		t.Fatalf("the compaction got focus %v over %d messages", sent.Compact, len(sent.History))
	}
	events := string(consoleCall(t, lan, "GET", agentPath+"/turns/"+started.TurnID+"/events", nil).Body)
	for _, typ := range []string{"compacting", "compacted", "step"} {
		if !strings.Contains(events, `"type":"`+typ+`"`) {
			t.Errorf("no %s in %s", typ, events)
		}
	}
	detail := expect[struct {
		Messages []agentMessage `json:"messages"`
	}](t, consoleCall(t, lan, "GET", base, nil), http.StatusOK)
	if m := detail.Messages[len(detail.Messages)-1]; m.Compaction == nil || m.Compaction.Number != 1 || m.Compaction.Summary != "Tóm tắt: đơn SN-7" {
		t.Fatalf("the conversation's last message %+v", m)
	}
	check(t, "a compaction right after one", compact(lan, ""), 409, "agent_nothing_to_compact")
	check(t, "a focus too long", compact(lan, strings.Repeat("x", 2001)), 400, "")
	check(t, "another member's conversation compacted", compact(hoa, ""), 404, "agent_conversation_not_found")

	// The next turn starts from the marker; the question aside left nothing.
	next := ask(t, lan, conv.ID, "Tiếp đi")
	waitTurn(t, lan, next.TurnID)
	if h := agentStub.ran(next.TurnID).History; len(h) != 4 || h[2].Compaction == nil || h[3].Content != "Tiếp đi" {
		t.Fatalf("the history after the compaction %+v", h)
	}

	// Aside while a turn runs: the runtime answers, the turn goes on.
	held := hold(t, lan, conv.ID)
	if got := expect[agentAsideAnswer](t, aside(lan, "Đang làm gì?"), http.StatusOK); got.Answer != "Đang làm: Đang làm gì?" {
		t.Fatalf("the answer aside of a running turn %+v", got)
	}
	check(t, "a compaction while a turn runs", compact(lan, ""), 409, "agent_turn_in_progress")
	expectStatus(t, consoleCall(t, lan, "POST", agentPath+"/turns/"+held.TurnID+"/stop", nil), http.StatusAccepted)
	waitTurn(t, lan, held.TurnID)

	agentStub.refuse(conv.ID, true)
	check(t, "a compaction with the runtime down", compact(lan, ""), 503, "agent_unavailable")
	check(t, "a question aside with the runtime down", aside(lan, "?"), 503, "agent_unavailable")
	agentStub.refuse(conv.ID, false)

	signedOut := consoleSession{}
	expectStatus(t, consoleCall(t, signedOut, "POST", base+"/compact", map[string]string{}), 401)
	expectStatus(t, consoleCall(t, signedOut, "POST", base+"/aside", map[string]string{"question": "?"}), 401)
}

func TestConsoleAgentAsideRateLimit(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	base := agentPath + "/conversations/" + newConversation(t, lan).ID
	for range 30 {
		expectStatus(t, consoleCall(t, lan, "POST", base+"/aside", map[string]string{"question": "\u200b"}), 422)
	}
	check(t, "the 31st aside", consoleCall(t, lan, "POST", base+"/aside", map[string]string{"question": "?"}), 429, "agent_rate_limited")
	check(t, "a compaction past the limit", consoleCall(t, lan, "POST", base+"/compact", map[string]string{}), 429, "agent_rate_limited")
}
