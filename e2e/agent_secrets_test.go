package e2e

import (
	"net/http"
	"strings"
	"testing"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

type agentSecret struct {
	Name      string `json:"name"`
	CreatedBy string `json:"created_by"`
}

func TestConsoleAgentSecrets(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	hoa := signInMember(t, consoledomain.RoleModerator)
	own := newConversation(t, lan)
	path := agentPath + "/conversations/" + own.ID + "/secrets"

	check(t, "a secret without a value", consoleCall(t, lan, "PUT", path+"/STRIPE_KEY", map[string]any{}), 400, "")
	check(t, "a secret too short", consoleCall(t, lan, "PUT", path+"/STRIPE_KEY", map[string]string{"value": "short"}), 422,
		"agent_secret_invalid")
	check(t, "a secret the sandbox sets", consoleCall(t, lan, "PUT", path+"/PATH", map[string]string{"value": "/usr/local/bin"}), 422,
		"agent_secret_invalid")
	check(t, "a secret in another member's conversation", consoleCall(t, hoa, "PUT", path+"/STRIPE_KEY",
		map[string]string{"value": "sk_test_0123456789"}), 404, "agent_conversation_not_found")
	set := expect[agentSecret](t, consoleCall(t, lan, "PUT", path+"/STRIPE_KEY", map[string]string{"value": "sk_test_0123456789"}),
		http.StatusOK)
	if set.Name != "STRIPE_KEY" || set.CreatedBy != lan.ID {
		t.Fatalf("set %+v", set)
	}
	expect[agentSecret](t, consoleCall(t, lan, "PUT", path+"/STRIPE_KEY", map[string]string{"value": "sk_test_9876543210"}), http.StatusOK)
	listed := consoleCall(t, lan, "GET", path, nil)
	got := expect[page[agentSecret]](t, listed, http.StatusOK)
	if len(got.Items) != 1 || got.Items[0].Name != "STRIPE_KEY" {
		t.Fatalf("listed %+v", got)
	}
	if strings.Contains(string(listed.Body), "sk_test_") {
		t.Fatalf("the list shows a value: %s", listed.Body)
	}
	check(t, "the secrets of another member's conversation", consoleCall(t, hoa, "GET", path, nil), 404, "agent_conversation_not_found")

	// The turn gets the value it opens, the newest one.
	started := ask(t, lan, own.ID, "Gọi thử API Stripe")
	waitTurn(t, lan, started.TurnID)
	if sent := agentStub.ran(started.TurnID).Secrets; len(sent) != 1 || sent["STRIPE_KEY"] != "sk_test_9876543210" {
		t.Fatalf("the turn's secrets %+v", sent)
	}

	for i := range 19 {
		expectStatus(t, consoleCall(t, lan, "PUT", path+"/KEY_"+string(rune('A'+i)), map[string]string{"value": "value-0123456789"}),
			http.StatusOK)
	}
	check(t, "a 21st secret", consoleCall(t, lan, "PUT", path+"/ONE_MORE", map[string]string{"value": "value-0123456789"}), 409,
		"agent_secrets_full")

	expectStatus(t, consoleCall(t, lan, "DELETE", path+"/STRIPE_KEY", nil), http.StatusNoContent)
	check(t, "a secret deleted twice", consoleCall(t, lan, "DELETE", path+"/STRIPE_KEY", nil), 404, "agent_secret_not_found")
	next := ask(t, lan, own.ID, "Lại lần nữa")
	waitTurn(t, lan, next.TurnID)
	if sent := agentStub.ran(next.TurnID).Secrets; len(sent) != 19 || sent["STRIPE_KEY"] != "" {
		t.Fatalf("the turn after the delete got %d secrets", len(sent))
	}

	signedOut := consoleSession{}
	expectStatus(t, consoleCall(t, signedOut, "GET", path, nil), 401)
	expectStatus(t, consoleCall(t, signedOut, "PUT", path+"/X_KEY", map[string]string{"value": "value-0123456789"}), 401)
	expectStatus(t, consoleCall(t, signedOut, "DELETE", path+"/X_KEY", nil), 401)
}
