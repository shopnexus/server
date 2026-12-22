// Package repository stores module assist's reads in Postgres. Each method
// is its own transaction.
package repository

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/assist/domain"
)

// ErrConflict is a save that lost a race: the row changed meanwhile.
var ErrConflict = errors.New("assist: changed meanwhile")

// ListingReads persists reads of every source.
type ListingReads interface {
	// Insert stores a new read and notifies its account. It takes a share
	// lock on the account's row, so a deleted account gets
	// accountdomain.ErrSessionRevoked, and counts the account's reads of
	// r's source in the last domain.ReadWindow before r's start one insert
	// at a time: r.Source().Cap() of them is domain.ErrReadLimit. The read
	// takes in the seller's words waiting under its account and key and
	// deletes them; every insert deletes the waiting words older than
	// domain.WordsWait. The read claims the account's request key,
	// uuid.Nil() for none. A read already stored, or one that holds the
	// key, passes without a count or a notice and Insert returns its ID, so
	// a retried step or request finds the first read.
	Insert(ctx context.Context, r domain.ListingRead, key uuid.UUID) (uuid.UUID, error)
	// ByKey returns the ID of the read account started with key, or
	// domain.ErrNotFound.
	ByKey(ctx context.Context, account, key uuid.UUID) (uuid.UUID, error)
	// Save writes r as writeID when the row still has r's write ID, notifies
	// the account and records writeID on r. An ended read's words
	// become NULL. A row already at writeID passes without a notice; any
	// other row is ErrConflict.
	Save(ctx context.Context, r *domain.ListingRead, writeID uuid.UUID) error
	// Get returns domain.ErrNotFound for an unknown id.
	Get(ctx context.Context, id uuid.UUID) (domain.ListingRead, error)
	// Words are the seller's words of a read still reading: a video's
	// transcript or a photo's note; "" when there are none. An unknown id
	// is domain.ErrNotFound.
	Words(ctx context.Context, id uuid.UUID) (string, error)
	// SetWords gives a read still reading the words the server heard in its
	// video; a read that ended or is gone keeps none.
	SetWords(ctx context.Context, id uuid.UUID, text string) error
	// PutWords keeps text for the read account starts under requestKey,
	// until Insert takes it in or domain.WordsWait passes.
	// A second put under the same key replaces the first.
	PutWords(ctx context.Context, account uuid.UUID, requestKey, text string, at time.Time) error
	// DeleteWords removes what PutWords kept under account and
	// requestKey; an absent one is fine.
	DeleteWords(ctx context.Context, account uuid.UUID, requestKey string) error
	// Delete removes a read; an absent one is fine.
	Delete(ctx context.Context, id uuid.UUID) error
	// DeleteAccount removes every read of the account and its waiting
	// words.
	DeleteAccount(ctx context.Context, account uuid.UUID) error
}
