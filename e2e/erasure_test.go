package e2e

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/platform/testenv"
)

func TestDeleteMyAccount(t *testing.T) {
	t.Parallel()
	me, phone := newAccount(t)

	p, _ := accountdomain.NewVerifier(keys).Verify(me.AccessToken, time.Now())
	s, _ := accountdomain.NewSession(p.SessionID, p.AccountID, "", false, time.Now().Add(-20*time.Minute), time.Now())
	stale, _, _ := accountdomain.NewSigner(keys).Sign(s, time.Now())
	check(t, "stale sign-in", call(t, "DELETE", "/v1/accounts/me", nil, bearer(stale)), 428, "reauth_required")
	check(t, "signed out", call(t, "DELETE", "/v1/accounts/me", nil), 401, "unauthenticated")

	check(t, "delete", call(t, "DELETE", "/v1/accounts/me", nil, bearer(me.AccessToken)), 204, "")
	check(t, "refresh", refresh(t, me.RefreshToken), 401, "session_revoked")
	again := signInWith(t, phone)
	if again.Account.ID == me.Account.ID || !again.Account.IsNew {
		t.Fatalf("the phone signed in to %s, new %t", again.Account.ID, again.Account.IsNew)
	}
}

func TestDeleteMyAccountRefusals(t *testing.T) {
	t.Parallel()
	seller, _ := newAccount(t)
	buyer, _ := newAccount(t)
	pendingOrder(t, buyer.AccessToken, activeListing(t, seller.AccessToken, nil).ID)
	check(t, "open order", call(t, "DELETE", "/v1/accounts/me", nil, bearer(seller.AccessToken)), 409, "orders_open")
	check(t, "open order, buyer", call(t, "DELETE", "/v1/accounts/me", nil, bearer(buyer.AccessToken)), 409, "orders_open")

	suspended, _ := newAccount(t)
	suspend(t, suspended.Account.ID)
	check(t, "suspended", call(t, "DELETE", "/v1/accounts/me", nil, bearer(suspended.AccessToken)), 403, "account_suspended")
}

func TestDeletedSellersListingsGo(t *testing.T) {
	t.Parallel()
	seller, _ := newAccount(t)
	l := activeListing(t, seller.AccessToken, nil)
	check(t, "delete", call(t, "DELETE", "/v1/accounts/me", nil, bearer(seller.AccessToken)), 204, "")
	testenv.Eventually(t, 30*time.Second, func() error {
		if res := call(t, "GET", "/v1/screens/listing/"+l.ID, nil); res.Status != http.StatusNotFound {
			return fmt.Errorf("listing page: %d", res.Status)
		}
		return nil
	})
}

// UC-DSC-04 E1.
func TestDeletedAccountInOthersViews(t *testing.T) {
	t.Parallel()
	seller, _ := newAccount(t)
	buyer, _ := newAccount(t)
	l := activeListing(t, seller.AccessToken, nil)
	conv := openChat(t, buyer.AccessToken, l.ID, "Còn hàng không?")

	check(t, "delete", call(t, "DELETE", "/v1/accounts/me", nil, bearer(seller.AccessToken)), 204, "")
	check(t, "reply to a deleted account",
		call(t, "POST", "/v1/conversations/"+conv.ID+"/messages", map[string]any{"text": "Alo?"}, bearer(buyer.AccessToken), newKey()),
		409, "account_deleted")
	check(t, "follow a deleted account", call(t, "POST", "/v1/follows", map[string]any{"account_id": seller.Account.ID}, bearer(buyer.AccessToken)), 409, "account_deleted")
	check(t, "the deleted seller's page", call(t, "GET", "/v1/screens/seller/"+seller.Account.ID, nil), 404, "account_not_found")
	check(t, "a write with the deleted account's token",
		call(t, "POST", "/v1/support/tickets", map[string]any{"kind": "other", "text": "x"}, bearer(seller.AccessToken), newKey()), 401, "session_revoked")
	if row, ok := inboxRows(t, buyer.AccessToken)[seller.Account.ID]; !ok || !row.Other.Deleted {
		t.Fatalf("inbox row: %+v", row)
	}
}
