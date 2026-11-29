package service

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
)

// QuickRetry is how long a quick account that cannot go yet waits before
// the next try: an open order, or a suspension in force.
const QuickRetry = 24 * time.Hour

// ExpireQuick erases a quick account once accountdomain.QuickLifetime has
// passed since its sign-up. It returns how long to wait before calling it
// again: until the lifetime ends, QuickRetry while an order of the account
// is open or a suspension refuses the erase, and 0 when the account is
// erased or is no live quick account.
func (s *Erasure) ExpireQuick(ctx context.Context, id uuid.UUID) (time.Duration, error) {
	since, err := s.d.Accounts.QuickSince(ctx, id)
	if err != nil || since == nil {
		return 0, err //nolint:wrapcheck // QuickSince wraps its own error.
	}
	if due := since.Add(accountdomain.QuickLifetime).Sub(s.d.Now()); due > 0 {
		return due, nil
	}
	open, err := s.d.Deals.OpenOrders(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("check open orders: %w", err)
	}
	if open {
		return QuickRetry, nil
	}
	err = s.d.Accounts.Erase(ctx, id)
	if errors.Is(err, accountdomain.ErrSuspended) {
		return QuickRetry, nil
	}
	if err != nil {
		return 0, fmt.Errorf("erase account: %w", err)
	}
	return 0, nil
}
