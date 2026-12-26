package reader

import (
	"encoding/binary"
	"errors"
	"math"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// noCategory is the label of a query that names no item.
const noCategory = "none"

// unknown is what a letter outside the vocabulary costs a split.
const unknown = 25

// model guesses a query's category: the sum of its pieces' vectors, one
// hidden layer, then a softmax over the labels.
type model struct {
	labels  []string
	pieces  map[string]piece
	longest int // letters of the longest piece
	dims    int
	vectors []int8 // len(pieces) rows of dims, each scaled by scales
	scales  []float32
	hidden  layer
	out     layer
}

type piece struct {
	id  int
	log float32
}

// layer is weights, a row of the input's length per output, and biases.
type layer struct{ weights, biases []float32 }

func (l layer) apply(in []float32) []float32 {
	out := make([]float32, len(l.biases))
	for i := range out {
		row := l.weights[i*len(in) : (i+1)*len(in)]
		sum := l.biases[i]
		for j, x := range in {
			sum += row[j] * x
		}
		out[i] = sum
	}
	return out
}

// loadModel reads model.bin: four sizes, the labels, the pieces, then the
// numbers, little-endian, as tools/export.py writes them.
func loadModel() (*model, error) {
	b, err := file("model.bin.gz")
	if err != nil {
		return nil, err
	}
	r := &bin{b: b}
	pieces, dims, hidden, labels := r.size(), r.size(), r.size(), r.size()
	m := &model{dims: dims, pieces: make(map[string]piece, pieces)}
	for range labels {
		m.labels = append(m.labels, r.text())
	}
	for id := range pieces {
		text := r.text()
		m.pieces[text] = piece{id, r.float()}
		m.longest = max(m.longest, len([]rune(text)))
	}
	m.scales = r.floats(pieces)
	m.vectors = make([]int8, pieces*dims)
	for i, v := range r.take(pieces * dims) {
		m.vectors[i] = int8(v) //nolint:gosec // the byte is a signed number's
	}
	m.hidden = layer{r.floats(hidden * dims), r.floats(hidden)}
	m.out = layer{r.floats(labels * hidden), r.floats(labels)}
	if r.short || len(r.b) > 0 {
		return nil, errors.New("reader data model.bin.gz: its sizes do not match its length")
	}
	return m, nil
}

// bin reads a byte slice from the front; short once it ran out.
type bin struct {
	b     []byte
	short bool
}

func (r *bin) take(n int) []byte {
	if n > len(r.b) {
		r.short, r.b = true, nil
		return make([]byte, n)
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}
func (r *bin) size() int      { return int(binary.LittleEndian.Uint32(r.take(4))) }
func (r *bin) float() float32 { return math.Float32frombits(binary.LittleEndian.Uint32(r.take(4))) }
func (r *bin) text() string   { return string(r.take(int(r.take(1)[0]))) }
func (r *bin) floats(n int) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = r.float()
	}
	return out
}

// probabilities is how likely each label is for text.
func (m *model) probabilities(text string) []float64 {
	sum := make([]float32, m.dims)
	for w := range strings.FieldsSeq(apart(strings.ToLower(norm.NFKC.String(text)))) {
		for _, id := range m.split(w) {
			for i, v := range m.vectors[id*m.dims : (id+1)*m.dims] {
				sum[i] += float32(v) * m.scales[id]
			}
		}
	}
	var square float64
	for _, v := range sum {
		square += float64(v) * float64(v)
	}
	scale := float32(16 / (math.Sqrt(square) + 1e-6))
	for i := range sum {
		sum[i] *= scale
	}
	h := m.hidden.apply(sum)
	for i := range h {
		h[i] = max(h[i], 0)
	}
	z := m.out.apply(h)
	top := float64(z[0])
	for _, v := range z {
		top = max(top, float64(v))
	}
	p := make([]float64, len(z))
	var total float64
	for i, v := range z {
		p[i] = math.Exp(float64(v) - top)
		total += p[i]
	}
	for i := range p {
		p[i] /= total
	}
	return p
}

// apart puts a space either side of each ASCII punctuation mark.
func apart(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r > ' ' && r < 0x7f && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			b.WriteString(" " + string(r) + " ")
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// split is the likeliest way to write w as pieces, by their IDs. A letter
// no piece holds has none.
func (m *model) split(w string) []int {
	letters := []rune("▁" + w)
	type step struct {
		score    float64
		from, id int
	}
	best := make([]step, len(letters)+1)
	for i := 1; i < len(best); i++ {
		best[i].score = math.Inf(-1)
	}
	for i := range letters {
		for j := i + 1; j <= min(len(letters), i+m.longest); j++ {
			p, ok := m.pieces[string(letters[i:j])]
			score := best[i].score + float64(p.log)
			if !ok {
				if j > i+1 {
					continue
				}
				p.id, score = -1, best[i].score-unknown
			}
			if score > best[j].score {
				best[j] = step{score, i, p.id}
			}
		}
	}
	var out []int
	for j := len(letters); j > 0; j = best[j].from {
		if best[j].id >= 0 {
			out = append(out, best[j].id)
		}
	}
	return out
}

// amounts are the numbers with a unit the rules left in, which say nothing
// of the category.
var amounts = regexp.MustCompile(`(?i)((?:(?:dưới|duoi|trên|tren|từ|tu|đến|den|khoảng|khoang|tầm|tam|giá|under|below|over|above|around|max)\s*)*` +
	`\d+(?:[.,]\d+)?\s*(?:-|đến|den|to)?\s*\d*(?:[.,]\d+)?\s*(?:triệu|trieu|tr|củ|million|mil|vnd|đ|km|k|m)(?:\s*vnd)?)` + after)

// clean is text as the model was trained to read it.
func clean(text string) string {
	text = norm.NFC.String(text)
	s, _ := cut(amounts, text)
	if s = strings.Join(strings.Fields(strings.ToLower(s)), " "); s == "" {
		return strings.ToLower(text)
	}
	return s
}
