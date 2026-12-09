package domain

import (
	"crypto/rand"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shopnexus/server/internal/platform/apperr"
)

// The limits on a staff member's memory notes. MemoryBudget is the agent
// runtime's MEMORY_MAX_BYTES, its default, which the runtime's settings
// leave as it is.
const (
	MemoryBudget = 4 << 10
	MaxNoteRunes = 200
	// ForgottenKeptFor is how long a forgotten note can be restored
	// before the sweep deletes it.
	ForgottenKeptFor = 24 * time.Hour
)

var (
	ErrMemoryFull = apperr.New(apperr.KindConflict, "agent_memory_full",
		"the kept notes would not fit the agent's memory with this one")
	ErrNoteNotFound = apperr.New(apperr.KindNotFound, "agent_memory_note_not_found",
		"no such note, or one forgotten more than a day ago")
)

// ValidNote says whether text may be a note: one line of 1 to
// MaxNoteRunes characters, not only spaces.
func ValidNote(text string) bool {
	return strings.TrimSpace(text) != "" && !strings.ContainsAny(text, "\r\n") && utf8.RuneCountInString(text) <= MaxNoteRunes
}

// noteAlphabet is what a note id is made of: lowercase letters and digits
// the model cannot misread.
const noteAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// NewNoteID makes a note's id: "n" and six random characters.
func NewNoteID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	id := make([]byte, 0, 1+len(b))
	id = append(id, 'n')
	for _, x := range b {
		id = append(id, noteAlphabet[int(x)%len(noteAlphabet)])
	}
	return string(id)
}
