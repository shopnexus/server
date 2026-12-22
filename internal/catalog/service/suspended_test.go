package service_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"uuid"

	"github.com/shopnexus/server/internal/account/accounttest"
	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/service"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/platform/page"
)

// While a seller's suspension is in force, their active listings show to
// no one else: not in searches, the seller's page or a direct read, and
// other modules read them as hidden. A reserved one keeps its order. They
// show again as soon as the suspension is lifted or ends.
//
// BR-MOD-02.
func TestASuspendedSellersListingsShowToNoOneElse(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller, other := e.seller(t), e.account(t)
	active := e.active(t, seller).ID
	reserved := e.active(t, seller).ID
	if err := e.catalog.Reserve(ctx, reserved, uuid.NewV7()); err != nil {
		t.Fatal(err)
	}

	shown := func(step string, want bool) {
		t.Helper()
		cards, err := e.catalog.Search(ctx, domain.Search{Filters: domain.Filters{Seller: seller}, Sort: domain.SortNewest, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if found := slices.ContainsFunc(cards, func(c service.SearchCard) bool { return c.ID == active }); found != want {
			t.Errorf("%s: search finds it: %v, want %v", step, found, want)
		}
		pg, err := e.catalog.SellerListings(ctx, seller, domain.Near{}, nil, page.Request{})
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]uuid.UUID, 0, len(pg.Items))
		for _, c := range pg.Items {
			ids = append(ids, c.ID)
		}
		if want && !slices.Equal(ids, []uuid.UUID{reserved, active}) || !want && !slices.Equal(ids, []uuid.UUID{reserved}) {
			t.Errorf("%s: the seller's page: %v", step, ids)
		}
		if _, err = e.catalog.Get(ctx, &other, active, locale.Vietnamese); (err == nil) != want || err != nil && !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: someone else reads it: %v", step, err)
		}
		if _, err = e.catalog.Similar(ctx, active); (err == nil) != want || err != nil && !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: listings like it: %v", step, err)
		}
		wantStatus := domain.StatusActive
		if !want {
			wantStatus = domain.StatusHidden
		}
		got, err := e.catalog.Summaries(ctx, []uuid.UUID{active, reserved})
		if err != nil || got[active].Status != wantStatus || got[reserved].Status != domain.StatusReserved {
			t.Errorf("%s: summaries: %+v %v", step, got, err)
		}
		if v, err := e.catalog.Get(ctx, &seller, active, locale.Vietnamese); err != nil || v.Status != domain.StatusActive {
			t.Errorf("%s: the seller reads it: %+v %v", step, v, err)
		}
	}

	shown("before", true)
	accounttest.Suspend(t, e.accounts, seller)
	shown("suspended", false)
	if _, err := e.accounts.Unsuspend(ctx, seller, audit.ByCLI("test")); err != nil {
		t.Fatal(err)
	}
	shown("lifted", true)
	accounttest.Suspend(t, e.accounts, seller)
	if _, err := e.db.Exec(ctx, `UPDATE account.accounts SET suspended_until = now() - interval '1 second' WHERE id = $1`, seller); err != nil {
		t.Fatal(err)
	}
	shown("ended", true)
}
