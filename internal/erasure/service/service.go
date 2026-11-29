// Package service holds module erasure's use cases: a person deletes
// their account, and a quick account expires. It sits above account and
// deal, since deal imports account and account cannot ask deal about open
// orders.
package service

import (
	"context"
	"time"
	"uuid"

	accountsvc "github.com/shopnexus/server/internal/account/service"
	dealsvc "github.com/shopnexus/server/internal/deal/service"
	"github.com/shopnexus/server/internal/platform/authn"
)

// Service is module erasure's contract.
type Service interface {
	// DeleteAccount deletes the caller's account after a recent sign-in,
	// unless an order of theirs is requested or shipped.
	//
	// UC-ACC-09 · BR-ACC-04
	DeleteAccount(ctx context.Context, p authn.Principal) error
	// ExpireQuick erases a quick account whose lifetime has passed and
	// returns how long to wait before trying again; 0 is done.
	ExpireQuick(ctx context.Context, id uuid.UUID) (time.Duration, error)
}

// Deps is what New builds Erasure from.
type Deps struct {
	Accounts accountsvc.Service
	Deals    dealsvc.Service
	Now      func() time.Time
}

// Erasure implements Service in this process.
type Erasure struct{ d Deps }

var _ Service = (*Erasure)(nil)

func New(d Deps) *Erasure { return &Erasure{d: d} }
