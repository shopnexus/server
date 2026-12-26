package reader

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/shopnexus/server/internal/platform/textmodel"
)

// noCategory is the label of a query that names no item.
const noCategory = "none"

// model guesses a query's category: the sum of its pieces' vectors, one
// hidden layer, then a softmax over the labels.
type model struct {
	labels []string
	pieces *textmodel.Pieces
	hidden textmodel.Layer
	out    textmodel.Layer
}

// loadModel reads model.bin: four sizes, the labels, the pieces, then the
// layers, as tools/train.py writes them.
func loadModel() (*model, error) {
	b, err := data.ReadFile("data/model.bin.gz")
	if err != nil {
		return nil, fmt.Errorf("open the reader's model: %w", err)
	}
	f, err := textmodel.Open(b)
	if err != nil {
		return nil, fmt.Errorf("reader: %w", err)
	}
	pieces, dims, hidden, labels := f.Size(), f.Size(), f.Size(), f.Size()
	m := &model{}
	for range labels {
		m.labels = append(m.labels, f.Text())
	}
	m.pieces = f.Pieces(pieces, dims)
	m.hidden = f.Layer(dims, hidden)
	m.out = f.Layer(hidden, labels)
	if err = f.Close(); err != nil {
		return nil, fmt.Errorf("reader: %w", err)
	}
	return m, nil
}

// probabilities is how likely each label is for text.
func (m *model) probabilities(text string) []float64 {
	sum := make([]float32, m.pieces.Dims())
	for _, id := range m.pieces.IDs(text) {
		m.pieces.Add(sum, id)
	}
	var square float64
	for _, v := range sum {
		square += float64(v) * float64(v)
	}
	scale := float32(16 / (math.Sqrt(square) + 1e-6))
	for i := range sum {
		sum[i] *= scale
	}
	z := m.out.Apply(textmodel.ReLU(m.hidden.Apply(sum)))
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
