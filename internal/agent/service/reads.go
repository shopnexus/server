package service

import (
	"context"
	"fmt"
	"uuid"

	accountsvc "github.com/shopnexus/server/internal/account/service"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
)

// sweepBatch is how many rows one delete or blank changes, so a sweep
// after a long stop does not hold the table.
const sweepBatch = 10_000

// RecordRead records what a record page read of people for the member
// who opened it (NFR-PRIV-02).
func (s *Agent) RecordRead(ctx context.Context, member uuid.UUID, tool string, kind domain.SubjectKind, ids []uuid.UUID) error {
	if err := s.d.Reads.Insert(ctx, repository.Read{
		ID: uuid.NewV7(), MemberID: member, Tool: tool, SubjectKind: kind, SubjectIDs: ids, At: s.d.Now(),
	}); err != nil {
		return fmt.Errorf("record the agent's read: %w", err)
	}
	return nil
}

// conversationBatch is how many conversations one delete takes; each
// cascades to its messages, turns, events, approvals and calls.
const conversationBatch = 100

// SweepReads deletes the reads and the agent's API calls past
// ReadsKeptFor, blanks the command outputs as old, which hold what the
// agent read, and erases the hidden values unseen as long, sweepBatch at a time, and the memory notes forgotten past
// domain.ForgottenKeptFor; then it deletes the conversations idle past
// ConversationsKeptFor.
func (s *Agent) SweepReads(ctx context.Context) error {
	now := s.d.Now()
	before := now.Add(-ReadsKeptFor)
	for {
		n, err := s.d.Memory.PurgeNotes(ctx, now.Add(-domain.ForgottenKeptFor), sweepBatch)
		if err != nil {
			return fmt.Errorf("sweep the forgotten memory notes: %w", err)
		}
		if n < sweepBatch {
			break
		}
	}
	for {
		n, err := s.d.Reads.DeleteBefore(ctx, before, sweepBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's reads: %w", err)
		}
		if n < sweepBatch {
			break
		}
	}
	for {
		n, err := s.d.Conversations.DeleteCallsBefore(ctx, before, sweepBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's API calls: %w", err)
		}
		if n < sweepBatch {
			break
		}
	}
	for {
		n, err := s.d.Conversations.DeleteLimitsBefore(ctx, before, sweepBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's rate limits: %w", err)
		}
		if n < sweepBatch {
			break
		}
	}
	for {
		n, err := s.d.Conversations.BlankOutputsBefore(ctx, before, sweepBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's command outputs: %w", err)
		}
		if n < sweepBatch {
			break
		}
	}
	for {
		n, err := s.d.Guard.EraseHiddenBefore(ctx, before, sweepBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's hidden values: %w", err)
		}
		if n < sweepBatch {
			break
		}
	}
	idle := now.Add(-ConversationsKeptFor)
	for {
		n, err := s.d.Conversations.DeleteIdleConversations(ctx, idle, conversationBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's idle conversations: %w", err)
		}
		if n < conversationBatch {
			return nil
		}
	}
}

// ForgetPersonal erases an erased account's phones, emails and streets
// from every conversation that hid them (account's PersonalForgetter).
func (s *Agent) ForgetPersonal(ctx context.Context, p accountsvc.PersonalData) error {
	var digests [][]byte
	for _, list := range []struct {
		kind   domain.PersonalKind
		values []string
	}{{domain.PersonalPhone, p.Phones}, {domain.PersonalEmail, p.Emails}, {domain.PersonalAddress, p.Streets}} {
		for _, v := range list.values {
			if kept, ok := domain.KeptForm(list.kind, v); ok {
				digests = append(digests, s.digestOf(list.kind, kept))
			}
		}
	}
	if len(digests) == 0 {
		return nil
	}
	if err := s.d.Guard.EraseHiddenDigests(ctx, digests); err != nil {
		return fmt.Errorf("erase the account's hidden values: %w", err)
	}
	return nil
}

// AccountDeleted blanks the command outputs of the conversation about a
// deleted account and erases its hidden values; the worker calls it on
// account.deleted.
func (s *Agent) AccountDeleted(ctx context.Context, account uuid.UUID) error {
	if err := s.d.Conversations.BlankAccountOutputs(ctx, account); err != nil {
		return fmt.Errorf("blank the deleted account's command outputs: %w", err)
	}
	if err := s.d.Guard.EraseAccountHidden(ctx, account); err != nil {
		return fmt.Errorf("erase the deleted account's hidden values: %w", err)
	}
	return nil
}
