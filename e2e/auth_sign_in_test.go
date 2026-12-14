package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/provider/firebase/firebasetest"
)

func TestSignUpThenSignIn(t *testing.T) {
	t.Parallel()
	first, phone := newAccount(t)
	if !first.Account.IsNew || first.TokenType != "Bearer" || first.AccessToken == "" || first.RefreshToken == "" {
		t.Fatalf("%+v", first)
	}
	if second := signInWith(t, phone); second.Account.ID != first.Account.ID || second.Account.IsNew {
		t.Fatalf("second %+v", second.Account)
	}
}

// A retry of the key gets the first session with a new refresh token, and
// a retried sign-up still answers is_new.
func TestSignInReplayedKeyGetsTheSameSession(t *testing.T) {
	t.Parallel()
	token, key := issuer.SMSToken(newPhone()), newKey()
	a, b := signInCall(t, token, key), signInCall(t, token, key)
	sa, sb := decode[signIn](t, a), decode[signIn](t, b)
	if a.Status != 200 || b.Status != 200 || sa.Account.ID != sb.Account.ID || !sa.Account.IsNew || !sb.Account.IsNew ||
		sb.RefreshToken == sa.RefreshToken || sessionOf(t, sa.AccessToken) != sessionOf(t, sb.AccessToken) {
		t.Fatalf("a %d %s, b %d %s", a.Status, a.Body, b.Status, b.Body)
	}
	expectStatus(t, refresh(t, sb.RefreshToken), 200) // the replay's refresh token
}

// A key someone else used, sent with a token for another number, runs on
// its own and never returns the first number's session.
func TestSignInKeyIsBoundToTheNumber(t *testing.T) {
	t.Parallel()
	key := newKey()
	victim := decode[signIn](t, signInCall(t, issuer.SMSToken(newPhone()), key))
	res := signInCall(t, issuer.SMSToken(newPhone()), key)
	if res.Status != 200 || decode[signIn](t, res).Account.ID == victim.Account.ID {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
}

// Replaying the sign-in of a signed-out session must not bring it back.
func TestSignInReplayAfterSignOutIsRefused(t *testing.T) {
	t.Parallel()
	token, key := issuer.SMSToken(newPhone()), newKey()
	first := decode[signIn](t, signInCall(t, token, key))
	expectStatus(t, call(t, "DELETE", "/v1/auth/sessions/current", nil, bearer(first.AccessToken)), 204)
	if res := signInCall(t, token, key); res.Status != 401 || errorOf(t, res).Code != "session_revoked" {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
}

// A suspended account signs in, refreshes and reads why; it writes only in
// its support tickets, and signs out.
// UC-ACC-01 A4 · UC-ACC-02 A4 · UC-MOD-09 A4 · BR-MOD-02.
func TestSuspendedAccountKeepsOnlySupport(t *testing.T) {
	t.Parallel()
	a, phone := newAccount(t)
	other, _ := newAccount(t)
	suspend(t, a.Account.ID)
	in := expect[signIn](t, signInCall(t, issuer.SMSToken(phone)), http.StatusOK)
	if in.Account.ID != a.Account.ID || in.Account.IsNew {
		t.Fatalf("sign-in: %+v", in.Account)
	}
	next := expect[tokens](t, refresh(t, in.RefreshToken), http.StatusOK)
	me := expect[struct {
		Status     string `json:"status"`
		Suspension *struct {
			Reason string  `json:"reason"`
			Until  *string `json:"until"`
		} `json:"suspension"`
	}](t, call(t, "GET", "/v1/accounts/me", nil, bearer(next.AccessToken)), http.StatusOK)
	if me.Status != "suspended" || me.Suspension == nil || me.Suspension.Reason != "e2e" || me.Suspension.Until != nil {
		t.Fatalf("me: %+v", me)
	}
	tk := openTicket(t, next.AccessToken, map[string]any{"kind": "other", "text": "Vì sao tôi bị khoá?"}, http.StatusCreated)
	expectStatus(t, call(t, "POST", "/v1/conversations/"+tk.ConversationID+"/messages", map[string]any{"text": "Tôi chờ trả lời"},
		bearer(next.AccessToken), newKey()), http.StatusCreated)
	check(t, "edit the profile", call(t, "PATCH", "/v1/accounts/me", map[string]any{"bio": "x"}, bearer(next.AccessToken)),
		403, "account_suspended")
	check(t, "follow", call(t, "POST", "/v1/follows", map[string]any{"account_id": other.Account.ID}, bearer(next.AccessToken)),
		403, "account_suspended")
	expectStatus(t, call(t, "DELETE", "/v1/auth/sessions/current", nil, bearer(next.AccessToken)), http.StatusNoContent)
	check(t, "refresh after sign-out", refresh(t, next.RefreshToken), 401, "session_revoked")
}

func TestSignInRefusals(t *testing.T) {
	t.Parallel()
	stranger, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	phone := newPhone()
	for name, c := range map[string]struct {
		body   map[string]string
		status int
		code   string
	}{
		"forged":         {map[string]string{"phone_token": issuer.SMSToken(phone, firebasetest.SignedWith(jwt.SigningMethodRS256, stranger))}, 401, "invalid_phone_token"},
		"stale":          {map[string]string{"phone_token": issuer.SMSToken(phone, firebasetest.Claim("auth_time", time.Now().Add(-6*time.Minute).Unix()))}, 401, "invalid_phone_token"},
		"foreign number": {map[string]string{"phone_token": issuer.SMSToken("+14155550100")}, 422, "invalid_phone"},
		"pnv keys down":  {map[string]string{"phone_token": issuer.PNVToken(phone)}, 503, "unavailable"},
		"empty token":    {map[string]string{"phone_token": ""}, 400, "invalid_request"},
		"unknown field":  {map[string]string{"phone_token": "x", "code": "123456"}, 400, "invalid_request"},
	} {
		if res := call(t, "POST", "/v1/auth/sign-in", c.body, newKey()); res.Status != c.status || errorOf(t, res).Code != c.code {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	check(t, "no Idempotency-Key", call(t, "POST", "/v1/auth/sign-in", map[string]string{"phone_token": issuer.SMSToken(phone)}), 400, "")
}

// Parallel first sign-ins of one number race to create its account: one
// wins, the others get try_again, and the number ends with one account.
func TestSignInRace(t *testing.T) {
	t.Parallel()
	for range 10 {
		phone := newPhone()
		token := issuer.SMSToken(phone)
		statuses := make([]int, 16)
		var wg sync.WaitGroup
		for i := range statuses {
			wg.Go(func() { statuses[i] = signInStatus(token) })
		}
		wg.Wait()
		for _, s := range statuses {
			if s != 200 && s != 409 {
				t.Fatalf("statuses %v", statuses)
			}
		}
		var n int
		if err := db.QueryRow(context.Background(), `SELECT count(*) FROM account.identities WHERE identifier = @phone`,
			pgx.StrictNamedArgs{"phone": phone}).Scan(&n); err != nil || n != 1 {
			t.Fatalf("identities of %s: %d %v", phone, n, err)
		}
		if slices.Contains(statuses, 409) {
			return
		}
	}
	t.Fatal("ten rounds of 16 parallel sign-ins never raced")
}
