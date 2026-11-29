package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/account/repository"
	"github.com/shopnexus/server/internal/platform/locale"
)

// QuickInput is a one-tap sign-up from the client address IP. Key is the
// client's Idempotency-Key, which also names the account's number.
type QuickInput struct {
	Key        uuid.UUID
	IP         netip.Addr
	DeviceName string
	Locale     locale.Tag
}

// QuickQuota is the QuickQuota schema: quick accounts the caller's address
// may still make, and seconds until the next one frees with none left.
type QuickQuota struct {
	Left       int `json:"left"`
	RetryAfter int `json:"retry_after,omitempty"`
}

// SignUpQuick has the SignIn service make a quick account, within the
// address's and the stack's quotas, then starts its session. A retry of
// the Idempotency-Key gets the account and session the first one made.
func (s *Account) SignUpQuick(ctx context.Context, in QuickInput) (SignedIn, error) {
	res, err := s.signIn.Call(ctx, ProvenSignIn{Quick: &QuickSignUp{IP: in.IP}, Key: in.Key})
	if err != nil {
		return SignedIn{}, err
	}
	if in.Locale != "" {
		if err = s.d.Accounts.SetLocale(ctx, res.AccountID, string(in.Locale)); err != nil {
			s.d.Log.WarnContext(ctx, "record the locale", "err", err)
		}
	}
	tokens, err := s.issueSession(ctx, uuid.NewV7(), res.AccountID, in.Key, in.DeviceName, res.Quick)
	if err != nil {
		return SignedIn{}, err
	}
	return SignedIn{Tokens: tokens, Account: SignedInAccount{ID: res.AccountID, IsNew: res.IsNew}}, nil
}

// QuickLeft reads the address's and the stack's quotas without spending.
func (s *Account) QuickLeft(ctx context.Context, ip netip.Addr) (QuickQuota, error) {
	now := s.d.Now()
	out := QuickQuota{Left: -1}
	for _, c := range []struct {
		key   string
		rules []domain.Rule
	}{{"quick:" + addressKey(ip), quickAddressRules}, {"quick:all", quickStackRules}} {
		q, err := s.d.Quotas.Get(ctx, c.key)
		if err != nil {
			return QuickQuota{}, fmt.Errorf("get quota: %w", err)
		}
		left, wait := q.Left(now, c.rules...)
		if out.Left < 0 || left < out.Left {
			out.Left = left
		}
		if left == 0 {
			out.RetryAfter = max(out.RetryAfter, int((wait+time.Second-1)/time.Second))
		}
	}
	return out, nil
}

func (s *Account) QuickSince(ctx context.Context, id uuid.UUID) (*time.Time, error) {
	a, err := s.d.Accounts.Get(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, nil //nolint:nilnil // an account that is gone is no quick account
	}
	if err != nil {
		return nil, fmt.Errorf("get account: %w", err)
	}
	if !a.Quick() || a.DeletedAt() != nil {
		return nil, nil //nolint:nilnil // nil is "not a live quick account"
	}
	at := a.CreatedAt()
	return &at, nil
}
