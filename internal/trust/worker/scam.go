// Package worker holds module trust's Restate handlers for the events it
// reacts to.
package worker

import (
	"fmt"
	"strings"
	"uuid"

	restate "github.com/restatedev/sdk-go"

	chatdomain "github.com/shopnexus/server/internal/chat/domain"
	chatsvc "github.com/shopnexus/server/internal/chat/service"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/trust/service"
)

// ScamWorker reads each message with the scam rules, then starts the
// model's check of a message with text, and clears a deleted account's
// trust rows. Mount subscribes MessageSent to
// message.sent and AccountDeleted to account.deleted.
type ScamWorker struct {
	Prefix string
	Chats  chatsvc.Service
	Trust  service.Service
	// Model off starts no check: only the rules read messages.
	Model bool
}

func (w ScamWorker) ServiceName() string { return w.Prefix + "TrustScamWorker" }

// MessageSent runs the rules, then sends ScamCheck.Run for the message's
// conversation. The steps return the conversation ID only, never the text.
func (w ScamWorker) MessageSent(ctx restate.Context, e events.Event) error {
	if err := restate.RunVoid(ctx, func(rc restate.RunContext) error { return w.Trust.CheckMessage(rc, e.SubjectID) }); err != nil {
		return fmt.Errorf("check message %s: %w", e.SubjectID, err)
	}
	if !w.Model {
		return nil
	}
	conversation, err := restate.Run(ctx, func(rc restate.RunContext) (uuid.UUID, error) {
		f, found, stepErr := w.Chats.MessageFacts(rc, e.SubjectID)
		if stepErr != nil {
			return uuid.UUID{}, fmt.Errorf("read message: %w", stepErr)
		}
		// A support chat is with ShopNexus, which asks for no deposit.
		if !found || strings.TrimSpace(f.Text) == "" || f.Kind == chatdomain.KindSupport {
			return uuid.UUID{}, nil
		}
		return f.ConversationID, nil
	})
	if err != nil {
		return fmt.Errorf("read the message: %w", err)
	}
	if conversation == (uuid.UUID{}) {
		return nil
	}
	restate.ObjectSend(ctx, w.Prefix+service.ScamCheckName, conversation.String(), "Run").Send(restate.Void{})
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
