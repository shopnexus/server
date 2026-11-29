package service_test

import (
	"context"
	"testing"
	"time"
	"uuid"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/erasure/service"
)

func TestExpireQuick(t *testing.T) {
	t.Parallel()
	due, early := now.Add(-accountdomain.QuickLifetime), now.Add(-accountdomain.QuickLifetime+time.Hour)
	for _, tc := range []struct {
		name     string
		since    *time.Time
		open     bool
		eraseErr error
		wait     time.Duration
		erased   int
	}{
		{"no quick account", nil, false, nil, 0, 0},
		{"not yet", &early, false, nil, time.Hour, 0},
		{"due", &due, false, nil, 0, 1},
		{"open order", &due, true, nil, service.QuickRetry, 0},
		{"suspended", &due, false, accountdomain.ErrSuspended, service.QuickRetry, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var erased []uuid.UUID
			svc := service.New(service.Deps{
				Accounts: accounts{erased: &erased, err: tc.eraseErr, since: tc.since}, Deals: deals{open: tc.open},
				Now: func() time.Time { return now },
			})
			wait, err := svc.ExpireQuick(context.Background(), uuid.NewV7())
			if err != nil || wait != tc.wait || len(erased) != tc.erased {
				t.Fatalf("wait %v, err %v, erased %v", wait, err, erased)
			}
		})
	}
}
