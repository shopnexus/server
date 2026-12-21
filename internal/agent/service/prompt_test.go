package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/den-agent/den/api"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
)

// The model reads these exactly; a change here changes what every turn
// reads, so it is a change to make on purpose.
func TestPromptText(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 9, 30, 0, 0, time.UTC)
	lan := member("Lan", "moderator", "m1")
	if got := factsText(at, lan, true, "account a1"); got != "Time: 2026-11-27 09:30 UTC\nStaff member: Lan (moderator, id m1)\n"+
		"This conversation is about account a1." {
		t.Errorf("first facts %q", got)
	}
	if got := factsText(at, lan, false, ""); got != "Time: 2026-11-27 09:30 UTC" {
		t.Errorf("later facts %q", got)
	}
	if got := steerText(""); got != "Written while you worked." {
		t.Errorf("own steer %q", got)
	}
	if got := steerText(lan); got != "Written while you worked, by Lan (moderator, id m1)." {
		t.Errorf("another's steer %q", got)
	}
	if s := instructionsOf(repository.Agent{Instructions: "Help.\n"}); !strings.HasPrefix(s, "Help.\n\n<console>\n") ||
		!strings.Contains(s, "</console>\n\n<shopnexus>\n") || !strings.HasSuffix(s, "</shopnexus>") {
		t.Errorf("instructions %q", s)
	}
	if strings.Contains(instructionsOf(repository.Agent{}), "web page") {
		t.Error("an agent without web search is told to link web pages")
	}
	web := repository.Agent{Runtime: domain.AgentRuntime{Egress: true, WebSearch: true}}
	if s := instructionsOf(web); !strings.Contains(s, webConvention+"</console>\n\n<shopnexus>") {
		t.Errorf("web search instructions %q", s)
	}
}

// The agent links every record a console page asks from as a chip.
// UC-MOD-06.
func TestPromptRecordKinds(t *testing.T) {
	t.Parallel()
	s := instructionsOf(repository.Agent{})
	if !strings.Contains(s, "account, ticket, order, listing, report or feedback") {
		t.Errorf("record kinds in %q", s)
	}
}

// The agent writes a hidden value's mark where it means it, which the
// console draws as a chip that reveals the value. NFR-PRIV-02.
func TestPromptHiddenMark(t *testing.T) {
	t.Parallel()
	if s := instructionsOf(repository.Agent{}); !strings.Contains(s, domain.GuardMark("NAME")+" is one only the user sees") {
		t.Errorf("hidden mark in %q", s)
	}
}

// A decided approval reaches the model as its call's outcome: the output
// of an approved change, the answer of a failed one, a decline for a
// rejected one, and the request for a row from before calls were kept.
func TestDecisionOf(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	ok, conflict := 200, 409
	s := &Agent{}
	decisionOf := func(a repository.Approval) api.Decision { return s.decisionOf(context.Background(), a) }
	approved := decisionOf(repository.Approval{
		Operation: "suspendAccount", Status: domain.ApprovalApproved, ResultStatus: &ok, DecidedAt: &at,
		ResultBody: json.RawMessage(`{"status":"suspended"}`), CallID: "c-1", CallInput: json.RawMessage(`{"id":"a1"}`),
	})
	c := approved.Call
	if c.ID != "c-1" || c.Source != "shopnexus" || c.Tool != "suspendAccount" || string(c.Input) != `{"id":"a1"}` || string(approved.Output) != `{"status":"suspended"}` ||
		!approved.At.Equal(at) || approved.Error != "" || approved.Declined != nil {
		t.Errorf("approved %+v", approved)
	}
	failed := decisionOf(repository.Approval{
		Operation: "suspendAccount", Status: domain.ApprovalFailed, ResultStatus: &conflict, CallID: "c-2",
		CallInput: json.RawMessage(`{}`), ResultBody: json.RawMessage(`{"code":"account_suspended"}`),
	})
	if failed.Error != `409 Conflict: {"code":"account_suspended"}` || failed.Output != nil {
		t.Errorf("failed %+v", failed)
	}
	old := repository.Approval{Operation: "suspendAccount", Status: domain.ApprovalRejected, Body: json.RawMessage(`{"reason":"spam"}`)}
	old.ID = [16]byte{1}
	rejected := decisionOf(old)
	if rejected.Declined == nil || rejected.Call.ID != old.ID.String() || string(rejected.Call.Input) != `{"reason":"spam"}` {
		t.Errorf("rejected %+v", rejected)
	}
	tool := decisionOf(repository.Approval{
		Kind: domain.ApprovalMCP, CallSource: "crm", Operation: "close_ticket", Status: domain.ApprovalFailed, CallID: "c-3",
		CallInput: json.RawMessage(`{"id":7}`), ResultBody: json.RawMessage(`"ticket 7 is closed already"`),
	})
	if tool.Call.Source != "crm" || tool.Call.Tool != "close_ticket" || tool.Error != "ticket 7 is closed already" {
		t.Errorf("a connector's failed call %+v", tool)
	}
}
