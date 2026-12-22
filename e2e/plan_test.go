package e2e

import (
	"fmt"
	"net/http"
	"testing"
	"time"
	"uuid"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
	"github.com/shopnexus/server/internal/platform/testenv"
)

type termView struct {
	ID         string     `json:"id"`
	Plan       string     `json:"plan"`
	Days       int        `json:"days"`
	Price      int64      `json:"price"`
	Boosts     int        `json:"boosts"`
	BoostsLeft int        `json:"boosts_left"`
	Status     string     `json:"status"`
	PaymentURL string     `json:"payment_url"`
	StartsAt   *time.Time `json:"starts_at"`
	EndsAt     *time.Time `json:"ends_at"`
}

type myPlan struct {
	Plan       string     `json:"plan"`
	BoostsLeft int        `json:"boosts_left"`
	EndsAt     *time.Time `json:"ends_at"`
	Terms      []termView `json:"terms"`
}

func buyPlan(t *testing.T, token, plan string, key [2]string, status int) termView {
	t.Helper()
	return expect[termView](t, call(t, "POST", "/v1/plan-terms", map[string]any{"plan": plan}, bearer(token), key), status)
}

// payTerm pays a term at the fake gateway, opened with query, and checks
// the return page leads to want.
func payTerm(t *testing.T, term termView, result, query, want string) {
	t.Helper()
	payFrom(t, boostView{ID: term.ID, PaymentURL: term.PaymentURL}, result, query, want)
}

func termIn(t *testing.T, token, id, status string) termView {
	t.Helper()
	var v termView
	testenv.Eventually(t, 30*time.Second, func() error {
		if v = expect[termView](t, call(t, "GET", "/v1/plan-terms/"+id, nil, bearer(token)), http.StatusOK); v.Status != status {
			return fmt.Errorf("term %s is %s, want %s", id, v.Status, status)
		}
		return nil
	})
	return v
}

func mine(t *testing.T, token string) myPlan {
	t.Helper()
	return expect[myPlan](t, call(t, "GET", "/v1/plans/mine", nil, bearer(token)), http.StatusOK)
}

func boostWithCredit(t *testing.T, token, listing string) Response {
	t.Helper()
	return call(t, "POST", "/v1/boosts", map[string]any{"listing_id": listing, "credit": true}, bearer(token), newKey())
}

// A seller buys a month of Plus and pays at the fake gateway, renews it
// from the website, and spends one of its boosts on a listing, which moves
// up at once. Another plan is refused while one is paid or awaits payment.
//
// UC-LST-05 A1, A2, A3, E5, E6, E8, E9; UC-LST-03 A8.
func TestSellerPlan(t *testing.T) {
	t.Parallel()
	seller, _ := newAccount(t)
	token := seller.AccessToken
	older := activeListing(t, token, nil)
	newer := activeListing(t, token, nil)

	plans := expect[struct {
		Items []struct {
			ID     string `json:"id"`
			Price  int64  `json:"price"`
			Boosts int    `json:"boosts"`
		} `json:"items"`
		Credit struct {
			ID string `json:"id"`
		} `json:"credit"`
		Available bool `json:"available"`
	}](t, call(t, "GET", "/v1/plans", nil), http.StatusOK)
	if !plans.Available || len(plans.Items) != 2 || plans.Items[0].ID != "plus" || plans.Items[0].Price != 49_000 ||
		plans.Items[0].Boosts != 4 || plans.Credit.ID != "3d" {
		t.Fatalf("plans %+v", plans)
	}
	if m := mine(t, token); m.Plan != "basic" || m.BoostsLeft != 0 || len(m.Terms) != 0 {
		t.Fatalf("before %+v", m)
	}
	check(t, "a plan boost without a plan", boostWithCredit(t, token, older.ID), http.StatusConflict, "no_boost_credit")

	key := newKey()
	term := buyPlan(t, token, "plus", key, http.StatusCreated)
	if term.Status != "awaiting_payment" || term.Price != 49_000 || term.Boosts != 4 || term.PaymentURL == "" {
		t.Fatalf("bought %+v", term)
	}
	if again := buyPlan(t, token, "plus", key, http.StatusOK); again.ID != term.ID {
		t.Fatalf("same key %+v", again)
	}
	if again := buyPlan(t, token, "plus", newKey(), http.StatusOK); again.ID != term.ID {
		t.Fatalf("same plan %+v", again)
	}
	check(t, "another plan awaiting payment",
		call(t, "POST", "/v1/plan-terms", map[string]any{"plan": "shop"}, bearer(token), newKey()), http.StatusConflict, "plan_pending")
	payTerm(t, term, "pay", "", "shopnexus://plan/"+term.ID)
	paid := termIn(t, token, term.ID, "active")
	if paid.StartsAt == nil || paid.EndsAt == nil || !paid.EndsAt.Equal(paid.StartsAt.Add(30*24*time.Hour)) || paid.BoostsLeft != 4 {
		t.Fatalf("paid %+v", paid)
	}
	check(t, "another plan while one runs",
		call(t, "POST", "/v1/plan-terms", map[string]any{"plan": "shop"}, bearer(token), newKey()), http.StatusConflict, "plan_active")

	// A renewal bought from the website starts when the paid month ends.
	renewal := buyPlan(t, token, "plus", newKey(), http.StatusCreated)
	payTerm(t, renewal, "pay", "?to=web", websiteOrigin+"/plan/"+renewal.ID)
	renewed := termIn(t, token, renewal.ID, "active")
	if renewed.StartsAt == nil || !renewed.StartsAt.Equal(*paid.EndsAt) {
		t.Fatalf("renewal %+v after %+v", renewed, paid)
	}
	if m := mine(t, token); m.Plan != "plus" || m.BoostsLeft != 4 || m.EndsAt == nil || !m.EndsAt.Equal(*renewed.EndsAt) || len(m.Terms) != 2 {
		t.Fatalf("renewed %+v", m)
	}

	// A plan boost runs the credit package at once, for nothing.
	b := expect[struct {
		boostView

		Credit bool `json:"credit"`
	}](t, boostWithCredit(t, token, older.ID), http.StatusCreated)
	if !b.Credit || b.Status != "active" || b.Price != 0 || b.Package != "3d" || b.Bumps != 1 || b.PaymentURL != "" {
		t.Fatalf("plan boost %+v", b)
	}
	if got := sellerOrder(t, seller.Account.ID); len(got) != 2 || got[0] != older.ID || got[1] != newer.ID {
		t.Fatalf("after the plan boost: %v", got)
	}
	if m := mine(t, token); m.BoostsLeft != 3 {
		t.Fatalf("after the plan boost %+v", m)
	}
	check(t, "a plan boost while one runs", boostWithCredit(t, token, older.ID), http.StatusConflict, "boost_active")

	mod := signInMember(t, consoledomain.RoleModerator)
	list := expect[page[struct {
		Boost   boostView       `json:"boost"`
		Payment *map[string]any `json:"payment"`
	}]](t, consoleCall(t, mod, "GET", "/v1/console/listings/"+older.ID+"/boosts", nil), http.StatusOK)
	if len(list.Items) != 1 || list.Items[0].Boost.ID != b.ID || list.Items[0].Payment != nil {
		t.Fatalf("console %+v", list)
	}
}

// The checks before a plan purchase, and a payment cancelled at the gateway.
//
// UC-LST-05 E2, E3, E4, E7.
func TestPlanRefusals(t *testing.T) {
	t.Parallel()
	seller, _ := newAccount(t)
	other, _ := newAccount(t)
	token := seller.AccessToken
	body := map[string]any{"plan": "plus"}

	check(t, "signed out", call(t, "POST", "/v1/plan-terms", body, newKey()), http.StatusUnauthorized, "")
	check(t, "an unknown plan", call(t, "POST", "/v1/plan-terms", map[string]any{"plan": "gold"}, bearer(token), newKey()),
		http.StatusUnprocessableEntity, "unknown_plan")
	emailOnly, _ := newEmailAccount(t)
	check(t, "no phone", call(t, "POST", "/v1/plan-terms", body, bearer(emailOnly.AccessToken), newKey()),
		http.StatusForbidden, "phone_required")
	suspended, _ := newAccount(t)
	suspend(t, suspended.Account.ID)
	check(t, "suspended", call(t, "POST", "/v1/plan-terms", body, bearer(suspended.AccessToken), newKey()),
		http.StatusForbidden, "account_suspended")
	check(t, "mine signed out", call(t, "GET", "/v1/plans/mine", nil), http.StatusUnauthorized, "")
	check(t, "malformed", call(t, "POST", "/v1/plan-terms", raw{"application/json", "{"}, bearer(token), newKey()),
		http.StatusBadRequest, "")

	cancelled := buyPlan(t, token, "plus", newKey(), http.StatusCreated)
	check(t, "another's term", call(t, "GET", "/v1/plan-terms/"+cancelled.ID, nil, bearer(other.AccessToken)),
		http.StatusNotFound, "plan_term_not_found")
	check(t, "no such term", call(t, "GET", "/v1/plan-terms/"+uuid.NewV7().String(), nil, bearer(token)),
		http.StatusNotFound, "plan_term_not_found")
	check(t, "a term signed out", call(t, "GET", "/v1/plan-terms/"+cancelled.ID, nil), http.StatusUnauthorized, "")
	payTerm(t, cancelled, "cancel", "", "shopnexus://plan/"+cancelled.ID)
	termIn(t, token, cancelled.ID, "failed")
	if m := mine(t, token); m.Plan != "basic" || len(m.Terms) != 0 {
		t.Fatalf("after a cancel %+v", m)
	}
	// Once the cancelled one closed, another plan may be bought.
	buyPlan(t, token, "shop", newKey(), http.StatusCreated)
}
