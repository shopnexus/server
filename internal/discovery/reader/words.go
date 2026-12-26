package reader

import (
	"cmp"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/shopnexus/server/internal/platform/textkey"

	"golang.org/x/text/unicode/norm"
)

//go:embed data
var data embed.FS

// start stands before a title's first word in the pairs.
const start = "^"

const (
	// titles is about how many listings the counts come from.
	titles = 80_000
	// known is how often titles must use a word for it to be spelt right,
	// and common for a slip to be read as it.
	known  = 3
	common = 20
)

var word = regexp.MustCompile(`[\pL\pN]+(?:[.\-/][\pL\pN]+)*`)

// small are the English words between an item's names.
var small = map[string]bool{"for": true, "with": true, "and": true, "the": true, "of": true, "in": true}

// words is what listings' titles say of the language: how often each word
// and pair of words is used, and the names of items and brands.
type words struct {
	uses  map[string]int      // by the word as written
	pairs map[[2]string]int   // two words in a row
	forms map[string][]string // a folded word's written forms, most used first
	plain map[string]int      // uses by the folded word
	terms map[string]string   // English item names in Vietnamese
	term  map[string]bool     // the words of terms' keys
	brand map[string]bool     // the folded words of brands
}

func loadWords() (*words, error) {
	w := &words{
		uses: map[string]int{}, pairs: map[[2]string]int{}, forms: map[string][]string{}, plain: map[string]int{},
		terms: map[string]string{}, term: map[string]bool{}, brand: map[string]bool{},
	}
	err := rows("words.tsv.gz", 2, func(f []string) error {
		n, atoiErr := strconv.Atoi(f[1])
		if atoiErr != nil {
			return fmt.Errorf("a word's uses: %w", atoiErr)
		}
		key := textkey.Fold(f[0])
		w.uses[f[0]] = n
		w.plain[key] += n
		w.forms[key] = append(w.forms[key], f[0])
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, forms := range w.forms {
		slices.SortStableFunc(forms, func(a, b string) int { return cmp.Or(w.uses[b]-w.uses[a], strings.Compare(a, b)) })
	}
	err = rows("pairs.tsv.gz", 3, func(f []string) error {
		n, atoiErr := strconv.Atoi(f[2])
		if atoiErr != nil {
			return fmt.Errorf("a pair's uses: %w", atoiErr)
		}
		w.pairs[[2]string{f[0], f[1]}] = n
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = rows("terms.tsv", 2, func(f []string) error {
		w.terms[f[0]] = f[1]
		for p := range strings.FieldsSeq(f[0]) {
			w.term[p] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = rows("brands.txt", 1, func(f []string) error {
		for p := range strings.FieldsSeq(textkey.Fold(f[0])) {
			w.brand[p] = true
		}
		return nil
	})
	return w, err
}

// rows gives each line of a data file, split on tabs into n fields.
func rows(name string, n int, each func([]string) error) error {
	b, err := file(name)
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(b)) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != n {
			return fmt.Errorf("reader data %s: line %q has %d fields, not %d", name, line, len(f), n)
		}
		if err = each(f); err != nil {
			return fmt.Errorf("reader data %s: %w", name, err)
		}
	}
	return nil
}

// file reads an embedded data file, unpacked when its name ends in .gz.
func file(name string) ([]byte, error) {
	f, err := data.Open("data/" + name)
	if err != nil {
		return nil, fmt.Errorf("open the reader's data: %w", err)
	}
	defer func() { _ = f.Close() }()
	var in io.Reader = f
	if strings.HasSuffix(name, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			return nil, fmt.Errorf("unpack %s: %w", name, err)
		}
	}
	b, err := io.ReadAll(in)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return b, nil
}

// fix is s with its typos fixed and, when s is typed in plain letters, its
// diacritics put back or its English item names in Vietnamese.
func (w *words) fix(s string) string {
	ws := word.FindAllString(strings.ToLower(norm.NFC.String(s)), -1)
	if len(ws) == 0 {
		return s
	}
	for i := range ws {
		ws[i] = w.spell(ws[i])
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r > 0x7f }) {
		return strings.Join(ws, " ")
	}
	// The words are English when the dictionary knows more of them than
	// titles know as Vietnamese typed without diacritics.
	english, vietnamese := 0, 0
	for _, t := range ws {
		if _, ok := w.terms[t]; ok || small[t] || t == "like" {
			english++
		}
		if forms := w.forms[t]; len(forms) > 1 && forms[0] != t {
			vietnamese++
		}
	}
	if out, found := w.translate(ws); found && english >= vietnamese {
		return strings.Join(slices.DeleteFunc(out, func(t string) bool { return small[t] }), " ")
	}
	for i := range ws {
		ws[i] = textkey.Fold(ws[i])
	}
	return strings.Join(w.accent(ws), " ")
}

// spell is t, or the common word one slip away when titles do not know t.
func (w *words) spell(t string) string {
	f := textkey.Fold(t)
	if len(f) < 4 || strings.ContainsAny(f, "0123456789") || w.plain[f] >= known || w.brand[f] || w.term[t] {
		return t
	}
	if _, ok := w.terms[f]; ok {
		return t
	}
	best, uses := "", 0
	try := func(s string) {
		if n := w.plain[s]; n > uses || n == uses && n > 0 && s < best {
			best, uses = s, n
		}
	}
	// The first letter is taken as right, but for a swap.
	for i := range len(f) {
		if i > 0 {
			try(f[:i] + f[i+1:])
		}
		if i+1 < len(f) {
			try(f[:i] + f[i+1:i+2] + f[i:i+1] + f[i+2:])
		}
		for c := 'a'; c <= 'z'; c++ {
			try(f[:i+1] + string(c) + f[i+1:])
			if i > 0 {
				try(f[:i] + string(c) + f[i+1:])
			}
		}
	}
	if uses < common {
		return t
	}
	return w.forms[best][0]
}

// translate puts the dictionary's terms of ws in Vietnamese, longest first,
// and reports whether it knew any.
func (w *words) translate(ws []string) ([]string, bool) {
	var out []string
	found := false
	for i := 0; i < len(ws); {
		n := min(4, len(ws)-i)
		for ; n > 0; n-- {
			key := strings.Join(ws[i:i+n], " ")
			if to, ok := w.terms[key]; ok && len(key) > 2 && (n > 1 || !w.brand[key]) {
				out, found = append(out, to), true
				break
			}
		}
		if n == 0 {
			out, n = append(out, ws[i]), 1
		}
		i += n
	}
	return out, found
}

// accent is the likeliest written form of folded words, by the pairs
// titles use.
func (w *words) accent(ws []string) []string {
	type path struct {
		score float64
		words []string
	}
	paths := map[string]path{start: {}}
	for _, t := range ws {
		forms := w.forms[t]
		// A brand stays plain, unless its word is mostly something else
		// without its marks ("may" of "máy").
		if len(forms) == 0 || w.brand[t] && forms[0] == t {
			forms = []string{t}
		}
		// In order, so equal scores always give the same words.
		last := slices.Sorted(maps.Keys(paths))
		next := make(map[string]path, len(forms))
		for _, form := range forms {
			alone := (float64(w.uses[form]) + 0.1) / 1e6
			best := path{score: math.Inf(-1)}
			from := ""
			for _, p := range last {
				uses := float64(titles)
				if p != start {
					uses = float64(w.uses[p]) + 1
				}
				score := paths[p].score + math.Log(0.9*float64(w.pairs[[2]string{p, form}])/uses+0.1*alone)
				if score > best.score {
					best.score, from = score, p
				}
			}
			best.words = append(slices.Clone(paths[from].words), form)
			next[form] = best
		}
		paths = next
	}
	best := path{score: math.Inf(-1)}
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if paths[p].score > best.score {
			best = paths[p]
		}
	}
	return best.words
}
