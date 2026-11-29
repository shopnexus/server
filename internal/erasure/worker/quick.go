// Package worker holds module erasure's Restate handlers.
package worker

import (
	"fmt"
	"time"
	"uuid"

	restate "github.com/restatedev/sdk-go"

	"github.com/shopnexus/server/internal/erasure/service"
	"github.com/shopnexus/server/internal/platform/events"
)

// QuickExpiry erases quick accounts when their lifetime ends: Mount
// subscribes Created to account.created, and each try sends the next one
// as a delayed Expire. A try that finds no live quick account ends.
type QuickExpiry struct {
	Prefix  string
	Erasure service.Service
}

func (w QuickExpiry) ServiceName() string { return w.Prefix + "QuickExpiry" }

// Created starts the timer of the account e names.
func (w QuickExpiry) Created(ctx restate.Context, e events.Event) error {
	return w.Expire(ctx, e.SubjectID)
}

// Expire erases the account if it is due, or sends itself again for when
// it is.
func (w QuickExpiry) Expire(ctx restate.Context, id uuid.UUID) error {
	wait, err := restate.Run(ctx, func(rc restate.RunContext) (time.Duration, error) {
		return w.Erasure.ExpireQuick(rc, id)
	})
	if err != nil {
		return fmt.Errorf("expire quick account %s: %w", id, err)
	}
	if wait > 0 {
		restate.ServiceSend(ctx, w.ServiceName(), "Expire").Send(id, restate.WithDelay(wait))
	}
	return nil
}
