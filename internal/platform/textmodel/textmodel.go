// Package textmodel reads the small text models the server ships inside its
// binary: word pieces, their vectors as int8 and dense layers, run on the CPU.
package textmodel

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// unknown is what a letter outside the vocabulary costs a split.
const unknown = 25

// Layer is weights, a row of the input's length per output, and biases.
type Layer struct{ weights, biases []float32 }

// Apply is the layer's output for in.
func (l Layer) Apply(in []float32) []float32 {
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

// ReLU sets the negatives of v to 0.
func ReLU(v []float32) []float32 {
	for i := range v {
		v[i] = max(v[i], 0)
	}
	return v
}

type piece struct {
	id  int
	log float32
}

// Pieces is a vocabulary of word pieces with a vector each.
type Pieces struct {
	pieces  map[string]piece
	longest int // letters of the longest piece
	dims    int
	vectors []int8 // len(pieces) rows of dims, each scaled by scales
	scales  []float32
}

// Dims is a vector's length.
func (p *Pieces) Dims() int { return p.dims }

// Add adds the vector of piece id to sum.
func (p *Pieces) Add(sum []float32, id int) {
	for i, v := range p.vectors[id*p.dims : (id+1)*p.dims] {
		sum[i] += float32(v) * p.scales[id]
	}
}

// IDs are the pieces of text, in order.
func (p *Pieces) IDs(text string) []int {
	var out []int
	for w := range strings.FieldsSeq(apart(strings.ToLower(norm.NFKC.String(text)))) {
		out = append(out, p.split(w)...)
	}
	return out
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
func (p *Pieces) split(w string) []int {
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
		for j := i + 1; j <= min(len(letters), i+p.longest); j++ {
			at, ok := p.pieces[string(letters[i:j])]
			score := best[i].score + float64(at.log)
			if !ok {
				if j > i+1 {
					continue
				}
				at.id, score = -1, best[i].score-unknown
			}
			if score > best[j].score {
				best[j] = step{score, i, at.id}
			}
		}
	}
	var out []int
	for j := len(letters); j > 0; j = best[j].from {
		if best[j].id >= 0 {
			out = append(out, best[j].id)
		}
	}
	slices.Reverse(out)
	return out
}

// File reads a model from the front, numbers little-endian.
type File struct {
	b     []byte
	short bool
}

// Open unpacks a gzipped model.
func Open(packed []byte) (*File, error) {
	in, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, fmt.Errorf("unpack the model: %w", err)
	}
	b, err := io.ReadAll(in)
	if err != nil {
		return nil, fmt.Errorf("read the model: %w", err)
	}
	return &File{b: b}, nil
}

// Close reports a model shorter or longer than what was read of it.
func (f *File) Close() error {
	if f.short || len(f.b) > 0 {
		return errors.New("the model's sizes do not match its length")
	}
	return nil
}

func (f *File) take(n int) []byte {
	if n > len(f.b) {
		f.short, f.b = true, nil
		return make([]byte, n)
	}
	out := f.b[:n]
	f.b = f.b[n:]
	return out
}

func (f *File) float() float32 { return math.Float32frombits(binary.LittleEndian.Uint32(f.take(4))) }

func (f *File) floats(n int) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = f.float()
	}
	return out
}

// Size is the next number.
func (f *File) Size() int { return int(binary.LittleEndian.Uint32(f.take(4))) }

// Text is the next string.
func (f *File) Text() string { return string(f.take(int(f.take(1)[0]))) }

// Layer is the next layer.
func (f *File) Layer(in, out int) Layer { return Layer{f.floats(in * out), f.floats(out)} }

// Pieces are the next n pieces, each with a vector of dims.
func (f *File) Pieces(n, dims int) *Pieces {
	p := &Pieces{dims: dims, pieces: make(map[string]piece, n)}
	for id := range n {
		text := f.Text()
		p.pieces[text] = piece{id, f.float()}
		p.longest = max(p.longest, len([]rune(text)))
	}
	p.scales = f.floats(n)
	p.vectors = make([]int8, n*dims)
	for i, v := range f.take(n * dims) {
		p.vectors[i] = int8(v) //nolint:gosec // the byte is a signed number's
	}
	return p
}
