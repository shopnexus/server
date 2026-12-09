package service

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/account/repository"
)

// PersonalData is an account's contact data as it stood before its
// erasure: what other modules may hold copies of.
type PersonalData struct {
	Phones  []string
	Emails  []string
	Streets []string
}

// PersonalForgetter forgets another module's copies of an erased account's
// contact data. It must be idempotent: Erase calls it again on a retry.
type PersonalForgetter interface {
	ForgetPersonal(ctx context.Context, p PersonalData) error
}

// forgetPersonal hands the account's phones, emails and streets to
// Deps.Forget while they are still stored.
func (s *Account) forgetPersonal(ctx context.Context, id uuid.UUID) error {
	if s.d.Forget == nil {
		return nil
	}
	var p PersonalData
	cr, err := s.d.Credentials.Get(ctx, id)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return fmt.Errorf("get credentials: %w", err)
	}
	for _, i := range cr.Identities() {
		switch i.Kind() {
		case domain.KindPhone:
			p.Phones = append(p.Phones, i.Value())
		case domain.KindEmail:
			p.Emails = append(p.Emails, i.Value())
		default:
		}
	}
	addresses, err := s.d.Addresses.List(ctx, id)
	if err != nil {
		return fmt.Errorf("list addresses: %w", err)
	}
	for i := range addresses {
		a := &addresses[i].Address
		p.Phones = append(p.Phones, a.Phone())
		p.Streets = append(p.Streets, a.Street())
	}
	if err = s.d.Forget.ForgetPersonal(ctx, p); err != nil {
		return fmt.Errorf("forget the account's personal data: %w", err)
	}
	return nil
}
