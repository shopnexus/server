package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"uuid"

	chatdomain "github.com/shopnexus/server/internal/chat/domain"
	"github.com/shopnexus/server/internal/trust/domain"
	"github.com/shopnexus/server/internal/trust/repository"
)

// CheckMessage applies the rules to one message, and names its conversation
// when the rules or the gate find it worth a ScamCheck. It runs apart from
// that check, so a slow or failing model never holds up a warning the rules
// can give. A retry finds nothing new to write.
func (t *Trust) CheckMessage(ctx context.Context, id uuid.UUID) (ask uuid.UUID, err error) {
	m, found, err := t.d.Chats.MessageFacts(ctx, id)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("read the message: %w", err)
	}
	// A support chat is with ShopNexus, which asks for no deposit.
	if !found || m.Kind == chatdomain.KindSupport {
		return uuid.UUID{}, nil
	}
	now := t.d.Now()
	w, _, err := t.d.Chats.Window(ctx, m.ConversationID, id, domain.WindowSize)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("read the window: %w", err)
	}

	// What the sender wrote before stays theirs until the other one answers.
	before, other := "", ""
	var codes []domain.Code
	facts := domain.Window{Lines: make([]domain.Line, 0, len(w.Lines))}
	for _, l := range w.Lines {
		side := domain.SideA
		if l.SenderID == w.AccountB {
			side = domain.SideB
		}
		facts.Lines = append(facts.Lines, domain.Line{MessageID: l.ID, Side: side, Text: domain.Redact(l.Text), ListingID: l.ListingID})
		if l.ID == id {
			continue
		}
		if l.SenderID != m.SenderID {
			before, other = "", l.Text
		} else {
			before = l.Text
			for _, c := range t.d.Rules.Read(domain.Said{Text: l.Text}).Codes {
				if !c.Strong() {
					codes = append(codes, c)
				}
			}
		}
	}

	var qr []string
	for _, key := range m.PhotoKeys {
		photo, readErr := t.d.Media.ReadPhoto(ctx, key)
		if readErr != nil {
			t.d.Log.WarnContext(ctx, "read a chat photo for the scam rules", "message", id, "err", readErr)
			continue
		}
		in, qrErr := readQR(photo)
		if qrErr != nil {
			t.d.Log.WarnContext(ctx, "read a chat photo's QR codes", "message", id, "err", qrErr)
		}
		qr = append(qr, in...)
	}
	read := t.d.Rules.Read(domain.Said{Text: m.Text, Before: before, Other: other, QR: qr})
	// The model reads text only, and the window ends on this message when it
	// has some.
	if strings.TrimSpace(m.Text) != "" && (read.Ask || len(read.Codes) > 0 || t.d.Gate.Suspicious(facts.Lines)) {
		ask = m.ConversationID
	}

	marks := make([]domain.Mark, len(read.Contacts))
	for i, c := range read.Contacts {
		marks[i] = domain.Mark{Hash: c.Hash(t.d.MarkKey), Kind: c.Kind, AccountID: m.SenderID, ConversationID: m.ConversationID, SeenAt: now}
	}
	own, err := t.d.Marks.Save(ctx, marks, now.Add(-domain.MarkRetention))
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("save the marks: %w", err)
	}
	// A member who repeats the other's number to ask about it shows no sign.
	read = read.Without(func(c domain.Contact) bool {
		return !slices.ContainsFunc(own, func(h []byte) bool { return bytes.Equal(h, c.Hash(t.d.MarkKey)) })
	})
	codes = append(codes, read.Codes...)
	reported, others, err := t.d.Marks.Known(ctx, m.SenderID, own)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("read the marks: %w", err)
	}
	if reported {
		codes = append(codes, domain.CodeReported)
	}

	warning, err := t.d.Scams.Get(ctx, m.ConversationID, m.RecipientID)
	if errors.Is(err, repository.ErrNotFound) {
		warning, err = domain.NewWarning(m.ConversationID, m.RecipientID), nil
	}
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("read the warning: %w", err)
	}
	// BR-TRS-06
	if !warning.Raised() && !slices.ContainsFunc(codes, domain.Code.Strong) {
		return ask, nil
	}
	signals := factSignals(ctx, t.d.Facts, m.SenderID, facts, now, t.d.Log)
	if s, ok := domain.SharedSignal(others); ok {
		signals = append(signals, s)
	}
	if !warning.Raise(codes, signals, now, &id) {
		return ask, nil
	}
	if err = t.d.Scams.Raise(ctx, repository.WarningWrite{Warning: &warning, WriteID: uuid.NewV7()}); err != nil {
		return uuid.UUID{}, fmt.Errorf("save the warning: %w", err)
	}
	return ask, nil
}
