// Package scammodel reads the signs of a scam that need the meaning of a chat
// message, in about a millisecond and inside the server. tools/ makes
// data/model.bin.gz.
package scammodel

import (
	_ "embed"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/shopnexus/server/internal/platform/textmodel"
	"github.com/shopnexus/server/internal/trust/domain"
)

//go:embed data/model.bin.gz
var packed []byte

// floors are the scores from which a code is shown, set on the tune chats.
var floors = map[domain.Code]float64{
	domain.CodePrepayment: 0.65, domain.CodeLink: 0.55, domain.CodeSensitive: 0.35, domain.CodeImpersonation: 0.2,
	domain.CodeFakeProof: 0.55, domain.CodeOffApp: 0.5, domain.CodePressure: 0.5,
}

const (
	// earlier is how many lines before the message are read with it.
	earlier = 4
	// maxOwn and maxEarlier bound the pieces read of the message and of
	// what each side said before.
	maxOwn, maxEarlier = 80, 60
)

// widths are how many pieces in a row each convolution looks at.
var widths = [...]int{1, 3, 5}

// Model reads messages. It never changes after New, so checks share one.
type Model struct {
	pieces  *textmodel.Pieces
	project textmodel.Layer
	convs   [len(widths)]textmodel.Layer
	said    textmodel.Layer
	hidden  textmodel.Layer
	out     textmodel.Layer
	size    int // of a projected vector
	codes   []domain.Code
}

// New loads the embedded model: six sizes, the codes, the pieces, then the
// layers, as tools/train.py writes them.
func New() (*Model, error) {
	f, err := textmodel.Open(packed)
	if err != nil {
		return nil, fmt.Errorf("the model: %w", err)
	}
	pieces, dims, size, wide, hidden, codes := f.Size(), f.Size(), f.Size(), f.Size(), f.Size(), f.Size()
	m := &Model{size: size}
	for range codes {
		m.codes = append(m.codes, domain.Code(f.Text()))
	}
	m.pieces = f.Pieces(pieces, dims)
	m.project = f.Layer(dims, size)
	for i, w := range widths {
		m.convs[i] = f.Layer(size*w, wide)
	}
	m.said = f.Layer(dims, size)
	m.hidden = f.Layer(len(widths)*wide+2*size, hidden)
	m.out = f.Layer(hidden, codes)
	if err = f.Close(); err != nil {
		return nil, fmt.Errorf("the model: %w", err)
	}
	return m, nil
}

var link = regexp.MustCompile(`<url:[^>]*>`)

// plain is a redacted text as the model was trained to read it.
func plain(text string) string {
	text = link.ReplaceAllString(strings.ToLower(text), " [link] ")
	return strings.NewReplacer("<bank_number>", " [bank] ", "<phone>", " [phone] ", "<email>", " [mail] ").Replace(text)
}

// Scores is how likely, from 0 to 1, the last of lines shows each code, read
// with the lines before it. The texts are redacted.
func (m *Model) Scores(lines []domain.Line) map[domain.Code]float64 {
	if len(lines) == 0 {
		return nil
	}
	last := lines[len(lines)-1]
	own := m.pieces.IDs(plain(last.Text))
	own = own[:min(len(own), maxOwn)]

	// Room for the widest convolution to stand on the first and last piece.
	edge := widths[len(widths)-1] / 2
	row := make([]float32, (len(own)+2*edge)*m.size)
	for i, id := range own {
		v := make([]float32, m.pieces.Dims())
		m.pieces.Add(v, id)
		copy(row[(i+edge)*m.size:], m.project.Apply(v))
	}
	var in []float32
	for i, w := range widths {
		var best []float32
		for at := range own {
			from := (at + edge - w/2) * m.size
			got := textmodel.ReLU(m.convs[i].Apply(row[from : from+w*m.size]))
			if best == nil {
				best = got
			}
			for j, v := range got {
				best[j] = max(best[j], v)
			}
		}
		if best == nil {
			return nil
		}
		in = append(in, best...)
	}

	var said [2][]int // by the message's sender, then by the other
	for _, l := range lines[max(0, len(lines)-1-earlier) : len(lines)-1] {
		who := 0
		if l.Side != last.Side {
			who = 1
		}
		said[who] = append(said[who], m.pieces.IDs(plain(l.Text))...)
	}
	for _, ids := range said {
		ids = ids[max(0, len(ids)-maxEarlier):]
		mean := make([]float32, m.pieces.Dims())
		for _, id := range ids {
			m.pieces.Add(mean, id)
		}
		for i := range mean {
			mean[i] /= float32(max(1, len(ids)))
		}
		in = append(in, textmodel.ReLU(m.said.Apply(mean))...)
	}

	scores := make(map[domain.Code]float64, len(m.codes))
	for i, z := range m.out.Apply(textmodel.ReLU(m.hidden.Apply(in))) {
		scores[m.codes[i]] = 1 / (1 + math.Exp(-float64(z)))
	}
	return scores
}

// Codes are the codes the last of lines shows.
func (m *Model) Codes(lines []domain.Line) []domain.Code {
	scores := m.Scores(lines)
	var out []domain.Code
	for _, c := range m.codes {
		if scores[c] >= floors[c] {
			out = append(out, c)
		}
	}
	return out
}
