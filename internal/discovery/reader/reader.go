// Package reader reads a search query on the CPU in well under a
// millisecond: rules for the price, place and condition, the titles' own
// words for typos and diacritics, and a small classifier for the category.
// tools/ makes the files in data/.
package reader

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/shopnexus/server/internal/discovery/domain"
)

const (
	// maxGuesses and minGuess bound the categories of a reading.
	maxGuesses = 4
	minGuess   = 0.1
	// maxQuery is how many letters are read; the rest is searched as typed.
	maxQuery = 200
)

// Reader reads queries. It never changes after New, so searches share one.
type Reader struct {
	words *words
	model *model
}

// New loads the reader's embedded data.
func New() (*Reader, error) {
	w, err := loadWords()
	if err != nil {
		return nil, err
	}
	m, err := loadModel()
	if err != nil {
		return nil, err
	}
	return &Reader{words: w, model: m}, nil
}

// Read reads q. The same q always reads the same.
func (r *Reader) Read(q string) domain.Reading {
	head, tail := q, ""
	if l := []rune(q); len(l) > maxQuery {
		head, tail = string(l[:maxQuery]), string(l[maxQuery:])
	}
	out := rules(head)
	out.Text = r.words.fix(out.Typed)
	out.Categories = r.categories(out.Text)
	out.Typed, out.Text = out.Typed+tail, out.Text+tail
	return out
}

func (r *Reader) categories(text string) []domain.Guess {
	p := r.model.probabilities(clean(text))
	var out []domain.Guess
	for i, code := range r.model.labels {
		if code != noCategory && p[i] >= minGuess {
			out = append(out, domain.Guess{Code: code, P: math.Round(p[i]*100) / 100})
		}
	}
	slices.SortStableFunc(out, func(a, b domain.Guess) int {
		return cmp.Or(cmp.Compare(b.P, a.P), strings.Compare(a.Code, b.Code))
	})
	return out[:min(len(out), maxGuesses)]
}
