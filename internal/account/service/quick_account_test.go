package service_test

import (
	"context"
	"net/netip"
	"testing"
	"time"
	"uuid"

	restate "github.com/restatedev/sdk-go"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/account/repository"
	"github.com/shopnexus/server/internal/account/service"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// quick signs up a quick account from ip under key.
func (e *signInEnv) quick(t *testing.T, ip string, key uuid.UUID) service.SignInResult {
	t.Helper()
	res, err := e.run.Request(context.Background(), service.ProvenSignIn{Quick: &service.QuickSignUp{IP: netip.MustParseAddr(ip)}, Key: key},
		restate.WithIdempotencyKey(key.String()))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestQuickSignUpMakesAQuickAccount(t *testing.T) {
	t.Parallel()
	e := startSignIn(t)
	key := uuid.NewV7()
	res := e.quick(t, "203.0.113.1", key)
	if res.Refused != nil || !res.IsNew || !res.Quick {
		t.Fatalf("%+v", res)
	}
	a, err := repository.NewAccounts(e.db).Get(context.Background(), res.AccountID)
	if err != nil || !a.Quick() || a.DisplayName() != domain.QuickName(key) {
		t.Fatalf("stored quick %v named %q, %v", a.Quick(), a.DisplayName(), err)
	}
	c, err := repository.NewCredentials(e.db).Get(context.Background(), res.AccountID)
	if err != nil || !c.Has(domain.KindPhone) {
		t.Fatalf("a quick account signs in with a phone: %v", err)
	}
	if kinds := pgtest.EventKinds(t, e.db, res.AccountID); len(kinds) != 1 || kinds[0] != "account.created" {
		t.Fatalf("events %v", kinds)
	}
}

func TestQuickSignUpLimits(t *testing.T) {
	t.Parallel()
	e := startSignIn(t)
	// 20 a day from one address, one after another, with no hourly cap.
	for i := range 20 {
		if res := e.quick(t, "203.0.113.1", uuid.NewV7()); res.Refused != nil {
			t.Fatalf("sign-up %d: %+v", i+1, res.Refused)
		}
		e.clock.Add(time.Minute)
	}
	res := e.quick(t, "203.0.113.1", uuid.NewV7())
	refused(t, res, "quick_account_limit")
	// The first sign-up leaves the day 20 minutes on.
	if res.Refused.Details.RetryAfter == nil || *res.Refused.Details.RetryAfter != int((24*time.Hour-20*time.Minute).Seconds()) {
		t.Fatalf("retry_after %+v", res.Refused.Details)
	}
	// Another address has its own quota; a day after the first sign-up the first one too.
	if res := e.quick(t, "203.0.113.2", uuid.NewV7()); res.Refused != nil {
		t.Fatalf("another address: %+v", res.Refused)
	}
	e.clock.Add(24*time.Hour - 20*time.Minute)
	if res := e.quick(t, "203.0.113.1", uuid.NewV7()); res.Refused != nil {
		t.Fatalf("a day later: %+v", res.Refused)
	}
	if n := e.count(t, "account.accounts"); n != 22 {
		t.Fatalf("%d accounts, want 22", n)
	}
}

// A retry of the key draws the same number and finds the account it made.
func TestQuickSignUpRetriedKey(t *testing.T) {
	t.Parallel()
	e := startSignIn(t)
	key := uuid.NewV7()
	first := e.quick(t, "203.0.113.1", key)
	// A new invocation under the same client key, as a retried request is.
	again, err := e.run.Request(context.Background(), service.ProvenSignIn{Quick: &service.QuickSignUp{IP: netip.MustParseAddr("203.0.113.1")}, Key: key},
		restate.WithIdempotencyKey(uuid.NewV7().String()))
	if err != nil || again.Refused != nil || again.AccountID != first.AccountID || !again.IsNew || !again.Quick {
		t.Fatalf("%+v, first %+v, %v", again, first, err)
	}
	if n := e.count(t, "account.accounts"); n != 1 {
		t.Fatalf("%d accounts", n)
	}
}

func TestQuickSignUpKeepsOffAndKeepsOthersOff(t *testing.T) {
	t.Parallel()
	e := startSignIn(t)
	// A new key whose number a real account holds tries again.
	key := uuid.NewV7()
	held := domain.QuickPhone(key).Value()
	e.signIn(t, held)
	refused(t, e.quick(t, "203.0.113.1", key), "try_again")

	// A proof of a number a quick account holds signs in to nothing.
	other := uuid.NewV7()
	if res := e.quick(t, "203.0.113.1", other); res.Refused != nil {
		t.Fatal(res.Refused)
	}
	refused(t, e.signIn(t, domain.QuickPhone(other).Value()), "quick_account_number")
}
