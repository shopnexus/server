package e2e

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

type agentEgressAsk struct {
	ID       string   `json:"id"`
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Commands []string `json:"commands"`
	Status   string   `json:"status"`
	Scope    string   `json:"scope"`
	Reason   string   `json:"reason"`
}

// egressAsked is the answer the runtime got to an egress ask.
type egressAsked struct {
	res stubResult
	ok  bool
}

// askHost makes turn's runtime ask for host:port, as a command connecting
// to it does; the answer comes once a member gives it.
func askHost(turn, host string, port int) chan egressAsked {
	ch := make(chan egressAsked, 1)
	go func() {
		res, ok := agentStub.callOf(turn, "egress", "ask", map[string]any{"host": host, "port": port, "commands": []string{"curl https://" + host}})
		ch <- egressAsked{res, ok}
	}()
	return ch
}

// egressAskOf waits for the server to store turn's ask for host, and
// returns its id and status.
func egressAskOf(t *testing.T, turn, host, status string) string {
	t.Helper()
	for range 250 {
		var id, got string
		err := db.QueryRow(context.Background(), `SELECT id, status FROM agent_egress_asks WHERE turn_id = @turn AND host = @host`,
			pgx.StrictNamedArgs{"turn": turn, "host": host}).Scan(&id, &got)
		if err == nil && (status == "" || got == status) {
			return id
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no %q egress ask of turn %s for %s", status, turn, host)
	return ""
}

func TestConsoleAgentEgress(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	hoa := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	suffix := strings.ToLower(newID()[:8])
	web := expect[aiAgent](t, consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Web " + suffix, "slug": "web-" + suffix, "model": haiku, "instructions": "Browse.",
		"capabilities": []string{"accounts.read"}, "runtime": map[string]any{"egress": true, "egress_hosts": []string{"api.stripe.com"}},
	}), 201)
	conv := newConversation(t, lan)
	base := agentPath + "/conversations/" + conv.ID
	answer := func(s consoleSession, id string, body any) Response {
		return consoleCall(t, s, "POST", agentPath+"/egress-asks/"+id+"/answer", body)
	}

	held := hold(t, lan, conv.ID, web.ID)
	if e := agentStub.ran(held.TurnID).Egress; e == nil || !e.Ask || !slices.Equal(e.Hosts, []string{"api.stripe.com"}) {
		t.Fatalf("the turn's egress %+v", e)
	}

	// Allowed for the conversation: the connection goes on, and the
	// conversation's later turns reach the host without asking.
	first := askHost(held.TurnID, "api.github.com", 443)
	id := egressAskOf(t, held.TurnID, "api.github.com", "asked")
	check(t, "another member's ask", answer(hoa, id, map[string]any{"allow": true, "scope": "once"}), 404, "agent_egress_ask_not_found")
	check(t, "an allow without a scope", answer(lan, id, map[string]any{"allow": true}), 422, "agent_egress_answer_invalid")
	check(t, "an allow that is no boolean", answer(lan, id, map[string]any{"allow": "yes"}), 400, "")
	got := expect[agentEgressAsk](t, answer(lan, id, map[string]any{"allow": true, "scope": "conversation"}), http.StatusOK)
	if got.Status != "allowed" || got.Scope != "conversation" || got.Host != "api.github.com" || len(got.Commands) != 1 {
		t.Fatalf("the answer %+v", got)
	}
	if r := <-first; !r.ok || r.res.Declined != nil || r.res.Error != "" {
		t.Fatalf("the runtime got %+v", r)
	}
	check(t, "an ask answered twice", answer(lan, id, map[string]any{"allow": false}), 409, "agent_egress_answered")
	check(t, "an unknown ask", answer(lan, newID(), map[string]any{"allow": false}), 404, "agent_egress_ask_not_found")

	// Declined: the runtime gets the reason the agent reads.
	second := askHost(held.TurnID, "files.example.net", 8443)
	declined := expect[agentEgressAsk](t, answer(lan, egressAskOf(t, held.TurnID, "files.example.net", "asked"),
		map[string]any{"allow": false, "reason": "Không cần trang đó."}), http.StatusOK)
	if declined.Status != "declined" || declined.Port != 8443 {
		t.Fatalf("the decline %+v", declined)
	}
	if r := <-second; !r.ok || r.res.Declined == nil || r.res.Declined.Reason != "Không cần trang đó." {
		t.Fatalf("the runtime got %+v", r)
	}

	// An ask the turn's end leaves unanswered expires.
	askHost(held.TurnID, "slow.example.org", 443)
	egressAskOf(t, held.TurnID, "slow.example.org", "asked")
	expectStatus(t, consoleCall(t, lan, "POST", agentPath+"/turns/"+held.TurnID+"/stop", nil), http.StatusAccepted)
	waitTurn(t, lan, held.TurnID)
	egressAskOf(t, held.TurnID, "slow.example.org", "expired")
	events := string(consoleCall(t, lan, "GET", agentPath+"/turns/"+held.TurnID+"/events", nil).Body)
	if strings.Count(events, `"type":"egress.ask"`) != 3 || strings.Count(events, `"type":"egress.answered"`) != 3 {
		t.Errorf("the egress events in %s", events)
	}

	hosts := expect[page[struct {
		Host string `json:"host"`
	}]](t, consoleCall(t, lan, "GET", base+"/hosts", nil), http.StatusOK)
	if len(hosts.Items) != 1 || hosts.Items[0].Host != "api.github.com" {
		t.Fatalf("the conversation's hosts %+v", hosts)
	}
	check(t, "another member's hosts", consoleCall(t, hoa, "GET", base+"/hosts", nil), 404, "agent_conversation_not_found")
	next := ask(t, lan, conv.ID, "Tiếp", web.ID)
	waitTurn(t, lan, next.TurnID)
	if e := agentStub.ran(next.TurnID).Egress; e == nil || !slices.Equal(e.Hosts, []string{"api.stripe.com", "api.github.com"}) {
		t.Fatalf("the next turn's egress %+v", e)
	}
	expectStatus(t, consoleCall(t, lan, "DELETE", base+"/hosts/api.github.com", nil), http.StatusNoContent)
	check(t, "a host deleted twice", consoleCall(t, lan, "DELETE", base+"/hosts/api.github.com", nil), 404, "agent_host_not_found")

	// An agent without internet sends none.
	plain := ask(t, lan, newConversation(t, lan).ID, "Xin chào")
	waitTurn(t, lan, plain.TurnID)
	if e := agentStub.ran(plain.TurnID).Egress; e != nil {
		t.Fatalf("the Console assistant's egress %+v", e)
	}

	signedOut := consoleSession{}
	expectStatus(t, consoleCall(t, signedOut, "GET", base+"/hosts", nil), 401)
	expectStatus(t, consoleCall(t, signedOut, "DELETE", base+"/hosts/api.github.com", nil), 401)
	expectStatus(t, answer(signedOut, id, map[string]any{"allow": false}), 401)
}
