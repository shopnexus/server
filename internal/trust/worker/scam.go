// Package worker holds module trust's Restate handlers for the events it
// reacts to.
package worker

import (
	"fmt"
	"uuid"

	restate "github.com/restatedev/sdk-go"

	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/trust/service"
)

// ScamWorker reads each message with the scam rules, then starts the
// model's check of a suspicious one, and clears a deleted account's
// trust rows. Mount subscribes MessageSent to
// message.sent and AccountDeleted to account.deleted.
type ScamWorker struct {
	Prefix string
	Trust  service.Service
	// Model off starts no check: only the rules read messages.
	Model bool
}

func (w ScamWorker) ServiceName() string { return w.Prefix + "TrustScamWorker" }

// MessageSent runs the rules, then sends ScamCheck.Run for the message's
// conversation when they or the gate find the message worth it.
func (w ScamWorker) MessageSent(ctx restate.Context, e events.Event) error {
	ask, err := restate.Run(ctx, func(rc restate.RunContext) (uuid.UUID, error) {
		return w.Trust.CheckMessage(rc, e.SubjectID)
	})
	if err != nil {
		return fmt.Errorf("check message %s: %w", e.SubjectID, err)
	}
	if w.Model && ask != (uuid.UUID{}) {
		restate.ObjectSend(ctx, w.Prefix+service.ScamCheckName, ask.String(), "Run").Send(restate.Void{})
	}
	return nil
}

// AccountDeleted clears the trust rows of the account e names: its
// warnings, its helpful marks and its unresolved reports.
func (w ScamWorker) AccountDeleted(ctx restate.Context, e events.Event) error {
	if err := restate.RunVoid(ctx, func(rc restate.RunContext) error {
		return w.Trust.ClearAccount(rc, e.SubjectID)
	}); err != nil {
		return fmt.Errorf("account %s left: %w", e.SubjectID, err)
	}
	return nil
}
