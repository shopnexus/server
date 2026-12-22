package e2e

import (
	"testing"
	"time"
	"uuid"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
)

type quickQuota struct {
	Left       int `json:"left"`
	RetryAfter int `json:"retry_after"`
}

// One test, as all of its quick accounts come from this address's quota
// of 20 a day. A quick account signs in with one call, has a name, keeps its flag
// through a refresh, and is refused what costs money but not the rest.
func TestQuickAccounts(t *testing.T) {
	t.Parallel()
	if q := expect[quickQuota](t, call(t, "GET", "/v1/dev/quick-accounts", nil), 200); q.Left != 20 {
		t.Fatalf("fresh quota %+v", q)
	}
	expectStatus(t, call(t, "POST", "/v1/dev/quick-accounts", map[string]any{"name": "x"}, newKey()), 400)

	// A quick account, refused what costs money after a refresh too.
	acc := expect[signIn](t, call(t, "POST", "/v1/dev/quick-accounts", map[string]any{"device_name": "e2e"}, newKey()), 200)
	p, err := accountdomain.NewVerifier(keys).Verify(acc.AccessToken, time.Now())
	if err != nil || !p.Quick || !acc.Account.IsNew {
		t.Fatalf("%+v %+v %v", acc, p, err)
	}
	if me := expect[struct {
		DisplayName string `json:"display_name"`
	}](t, call(t, "GET", "/v1/accounts/me", nil, bearer(acc.AccessToken)), 200); me.DisplayName == "" {
		t.Fatal("a quick account has a name")
	}
	token := decode[tokens](t, refresh(t, acc.RefreshToken)).AccessToken
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/v1/boosts", map[string]any{"listing_id": uuid.NewV7(), "package": "3d"}},
		{"POST", "/v1/plan-terms", map[string]any{"plan": "plus"}},
		{"PUT", "/v1/me/chotot", map[string]any{"profile_url": "https://www.chotot.com/user/abc"}},
		{"GET", "/v1/me/chotot/ads", nil},
		{"POST", "/v1/me/chotot/imports", map[string]any{"list_ids": []int{1}}},
	} {
		res := call(t, c.method, c.path, c.body, bearer(token), newKey())
		if res.Status != 403 || errorOf(t, res).Code != "quick_account" {
			t.Errorf("%s %s: %d %s", c.method, c.path, res.Status, res.Body)
		}
	}

	// A retry of a key whose session was signed out since.
	key := newKey()
	second := expect[signIn](t, call(t, "POST", "/v1/dev/quick-accounts", map[string]any{}, key), 200)
	expectStatus(t, call(t, "DELETE", "/v1/auth/sessions/current", nil, bearer(second.AccessToken)), 204)
	if res := call(t, "POST", "/v1/dev/quick-accounts", map[string]any{}, key); res.Status != 401 || errorOf(t, res).Code != "session_revoked" {
		t.Fatalf("retry: %d %s", res.Status, res.Body)
	}

	// A key whose number a real account holds tries again, and the real
	// number's owner keeps it.
	taken := uuid.NewV7()
	signInWith(t, accountdomain.QuickPhone(taken).Value())
	if res := call(t, "POST", "/v1/dev/quick-accounts", map[string]any{}, [2]string{"Idempotency-Key", taken.String()}); res.Status != 409 ||
		errorOf(t, res).Code != "try_again" {
		t.Fatalf("taken: %d %s", res.Status, res.Body)
	}

	// The rest of the day's 20, then the next one waits.
	for range 17 {
		expectStatus(t, call(t, "POST", "/v1/dev/quick-accounts", map[string]any{}, newKey()), 200)
	}
	res := call(t, "POST", "/v1/dev/quick-accounts", map[string]any{}, newKey())
	if res.Status != 429 || errorOf(t, res).Code != "quick_account_limit" {
		t.Fatalf("over: %d %s", res.Status, res.Body)
	}
	if q := expect[quickQuota](t, call(t, "GET", "/v1/dev/quick-accounts", nil), 200); q.Left != 0 || q.RetryAfter < 1 {
		t.Fatalf("spent quota %+v", q)
	}
}
