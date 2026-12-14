package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

type guardrails struct {
	HidePersonalData bool `json:"hide_personal_data"`
}

type hiddenValue struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type guardAnswer struct {
	Text    *string      `json:"text"`
	Secrets []stubSecret `json:"secrets"`
}

func secretsOf(list []stubSecret) map[string]string {
	out := map[string]string{}
	for _, s := range list {
		out[s.Name] = s.Value
	}
	return out
}

// guardCheck asks the server's guard about a text a held turn's model is
// about to read, as den does.
func guardCheck(t *testing.T, turn, text string) guardAnswer {
	t.Helper()
	res, ok := agentStub.callOf(turn, "guard", "check", map[string]string{"text": text})
	if !ok || res.Error != "" {
		t.Fatalf("guard check: %+v", res)
	}
	var ans guardAnswer
	if len(res.Output) > 0 {
		if err := json.Unmarshal(res.Output, &ans); err != nil {
			t.Fatalf("guard answer %s: %v", res.Output, err)
		}
	}
	return ans
}

// The agent reads a customer's phone as PHONE_1, in a tool's result and in
// a command's output, and the name stays the value's in the conversation;
// a member who may open it reveals the value, and the next turn gets it
// as a secret.
func TestConsoleAgentGuard(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	hoa := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	customer, phone := newAccount(t)
	conversation := newConversation(t, lan, "account", customer.Account.ID)

	started := hold(t, lan, conversation.ID)
	if !agentStub.ran(started.TurnID).Guard {
		t.Fatal("the turn has no guard")
	}
	res := turnCall(t, started.TurnID, "getAccount", map[string]string{"id": customer.Account.ID})
	if res.Error != "" || strings.Contains(string(res.Output), phone) || !strings.Contains(string(res.Output), "[hidden: PHONE_1]") ||
		!json.Valid(res.Output) {
		t.Fatalf("the account as the agent reads it: %+v", res)
	}
	if got := secretsOf(res.Secrets); len(got) != 1 || got["PHONE_1"] != phone {
		t.Fatalf("the result's secrets %+v", res.Secrets)
	}

	// The same phone written another way keeps its name; a new email
	// takes the next. Both are marks, and both secrets are given again.
	national := "0" + phone[3:6] + " " + phone[6:9] + " " + phone[9:]
	ans := guardCheck(t, started.TurnID, "khách: "+national+", lan.khach@example.com, đơn SN-7, 1.250.000 ₫")
	if ans.Text == nil || *ans.Text != "khách: [hidden: PHONE_1], [hidden: EMAIL_1], đơn SN-7, 1.250.000 ₫" {
		t.Fatalf("the checked text %v", ans.Text)
	}
	if got := secretsOf(ans.Secrets); len(got) != 2 || got["PHONE_1"] != phone || got["EMAIL_1"] != "lan.khach@example.com" {
		t.Fatalf("the check's secrets %+v", ans.Secrets)
	}
	if ans = guardCheck(t, started.TurnID, "order 0198f1a2-7b3c-7def-8123-456789abcdef created 2026-12-09T08:15:42Z"); ans.Text != nil || ans.Secrets != nil {
		t.Fatalf("nothing personal %+v", ans)
	}

	path := agentPath + "/conversations/" + conversation.ID + "/hidden/"
	if v := expect[hiddenValue](t, consoleCall(t, hoa, "GET", path+"PHONE_1", nil), http.StatusOK); v.Value != phone || v.Kind != "phone" {
		t.Fatalf("revealed %+v", v)
	}
	check(t, "a name the guard never gave", consoleCall(t, lan, "GET", path+"PHONE_9", nil), 404, "agent_hidden_not_found")

	// A reveal is a read of the subject's personal data, or of the
	// conversation's when it has no subject.
	own := newConversation(t, lan)
	ownTurn := hold(t, lan, own.ID)
	guardCheck(t, ownTurn.TurnID, "gọi "+national)
	expect[hiddenValue](t, consoleCall(t, lan, "GET", agentPath+"/conversations/"+own.ID+"/hidden/PHONE_1", nil), http.StatusOK)
	expectStatus(t, control(t, lan, ownTurn.TurnID, "stop", nil), 202)
	waitTurn(t, lan, ownTurn.TurnID)
	for _, r := range []struct {
		member  string
		kind    string
		subject string
	}{{hoa.ID, "account", customer.Account.ID}, {lan.ID, "conversation", own.ID}} {
		var n int
		if err := db.QueryRow(context.Background(), `SELECT count(*) FROM agent.console_agent_reads
WHERE member_id = @member AND tool_name = 'console_hidden_value' AND subject_kind = @kind AND subject_ids = ARRAY[@subject::uuid]`,
			pgx.StrictNamedArgs{"member": r.member, "kind": r.kind, "subject": r.subject}).Scan(&n); err != nil || n != 1 {
			t.Errorf("the %s reveal's read: %d %v", r.kind, n, err)
		}
	}
	check(t, "another member's conversation", consoleCall(t, hoa, "GET", agentPath+"/conversations/"+own.ID+"/hidden/PHONE_1", nil),
		404, "agent_conversation_not_found")
	expectStatus(t, consoleCall(t, consoleSession{}, "GET", path+"PHONE_1", nil), 401)
	check(t, "a member's secret of the guard's name", consoleCall(t, lan, "PUT", agentPath+"/conversations/"+conversation.ID+"/secrets/PHONE_1",
		map[string]string{"value": "value-0123456789"}), 422, "agent_secret_invalid")

	expectStatus(t, control(t, lan, started.TurnID, "stop", nil), 202)
	waitTurn(t, lan, started.TurnID)
	next := ask(t, lan, conversation.ID, "Gọi lại khách")
	waitTurn(t, lan, next.TurnID)
	if sent := agentStub.ran(next.TurnID).Secrets; sent["PHONE_1"] != phone || sent["EMAIL_1"] != "lan.khach@example.com" {
		t.Fatalf("the next turn's secrets %+v", sent)
	}

	a := expect[agentActivity](t, consoleCall(t, minh, "GET", settings+"/agents/activity", nil), 200)
	counts := map[string]int{}
	for _, h := range a.Hidden {
		counts[h.Kind] = h.Values
	}
	if len(a.Hidden) != 5 || counts["phone"] < 1 || counts["email"] < 1 {
		t.Fatalf("hidden counts %+v", a.Hidden)
	}
}

// With hide_personal_data off a turn has no guard and reads the values as
// they are. Only an admin sets it.
func TestConsoleAgentGuardOff(t *testing.T) { //nolint:paralleltest // turns the guardrails off for every turn while it runs
	minh := signInMember(t, consoledomain.RoleAdmin)
	lan := signInMember(t, consoledomain.RoleModerator)
	path := settings + "/guardrails"
	if g := expect[guardrails](t, consoleCall(t, minh, "GET", path, nil), 200); !g.HidePersonalData {
		t.Fatalf("the default %+v", g)
	}
	check(t, "guardrails not a boolean", consoleCall(t, minh, "PUT", path, map[string]any{"hide_personal_data": "no"}), 400, "")
	expectStatus(t, consoleCall(t, lan, "GET", path, nil), 403)
	expectStatus(t, consoleCall(t, lan, "PUT", path, guardrails{}), 403)
	expectStatus(t, consoleCall(t, consoleSession{}, "GET", path, nil), 401)
	expectStatus(t, consoleCall(t, consoleSession{}, "PUT", path, guardrails{}), 401)

	if g := expect[guardrails](t, consoleCall(t, minh, "PUT", path, guardrails{}), 200); g.HidePersonalData {
		t.Fatalf("set %+v", g)
	}
	defer func() {
		expect[guardrails](t, consoleCall(t, minh, "PUT", path, guardrails{HidePersonalData: true}), 200)
	}()
	customer, phone := newAccount(t)
	started := hold(t, lan, newConversation(t, lan, "account", customer.Account.ID).ID)
	if agentStub.ran(started.TurnID).Guard {
		t.Fatal("a turn with the guardrails off has a guard")
	}
	res := turnCall(t, started.TurnID, "getAccount", map[string]string{"id": customer.Account.ID})
	if !strings.Contains(string(res.Output), phone) || len(res.Secrets) > 0 {
		t.Fatalf("the account with the guardrails off: %+v", res)
	}
	expectStatus(t, control(t, lan, started.TurnID, "stop", nil), 202)
	waitTurn(t, lan, started.TurnID)
}

// Deleting an account erases its phone and street from every conversation
// that hid them, whatever record it is about.
func TestConsoleAgentGuardForgetsADeletedAccount(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	customer, phone := newAccount(t)
	other, _ := newAccount(t)
	street := phone[8:] + " Ngõ Huế"
	body := addressBody()
	body["street"], body["phone"] = street, "0"+phone[3:]
	expect[addressView](t, call(t, "POST", "/v1/addresses", body, bearer(customer.AccessToken), newKey()), http.StatusCreated)

	conversation := newConversation(t, lan, "account", other.Account.ID)
	started := hold(t, lan, conversation.ID)
	ans := guardCheck(t, started.TurnID, "khách gọi "+phone+", giao đến "+street+", Phường Bến Thành")
	if ans.Text == nil || *ans.Text != "khách gọi [hidden: PHONE_1], giao đến [hidden: ADDRESS_1], Phường Bến Thành" {
		t.Fatalf("the checked text %v", ans.Text)
	}
	expectStatus(t, control(t, lan, started.TurnID, "stop", nil), 202)
	waitTurn(t, lan, started.TurnID)

	path := agentPath + "/conversations/" + conversation.ID + "/hidden/"
	for _, name := range []string{"PHONE_1", "ADDRESS_1"} {
		expect[hiddenValue](t, consoleCall(t, lan, "GET", path+name, nil), http.StatusOK)
	}
	check(t, "delete", call(t, "DELETE", "/v1/accounts/me", nil, bearer(customer.AccessToken)), http.StatusNoContent, "")
	for _, name := range []string{"PHONE_1", "ADDRESS_1"} {
		check(t, "erased "+name, consoleCall(t, lan, "GET", path+name, nil), 404, "agent_hidden_not_found")
	}
}
