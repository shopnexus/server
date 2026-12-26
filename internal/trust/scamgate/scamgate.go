// Package scamgate tells in about a millisecond whether a chat message could
// be part of a scam, so the paid classifier reads only those. It lets one
// ordinary message in twenty through and is no verdict on its own. tools/
// makes data/model.bin.gz.
package scamgate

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

const (
	// Floor is the score from which a message is worth asking about.
	Floor = 0.005
	// earlier is how many lines before the message are read with it.
	earlier = 4
	// maxOwn and maxEarlier bound the pieces read of the message and of
	// what each side said before.
	maxOwn, maxEarlier = 80, 60
)

// widths are how many pieces in a row each convolution looks at.
var widths = [...]int{1, 3, 5}

// Gate scores messages. It never changes after New, so checks share one.
type Gate struct {
	pieces  *textmodel.Pieces
	project textmodel.Layer
	convs   [len(widths)]textmodel.Layer
	said    textmodel.Layer
	hidden  textmodel.Layer
	out     textmodel.Layer
	size    int // of a projected vector
	strong  []bool
}

// New loads the embedded model: six sizes, the codes, the pieces, then the
// layers, as tools/train.py writes them.
func New() (*Gate, error) {
	f, err := textmodel.Open(packed)
	if err != nil {
		return nil, fmt.Errorf("the model: %w", err)
	}
	pieces, dims, size, wide, hidden, codes := f.Size(), f.Size(), f.Size(), f.Size(), f.Size(), f.Size()
	g := &Gate{size: size}
	for range codes {
		g.strong = append(g.strong, domain.Code(f.Text()).Strong())
	}
	g.pieces = f.Pieces(pieces, dims)
	g.project = f.Layer(dims, size)
	for i, w := range widths {
		g.convs[i] = f.Layer(size*w, wide)
	}
	g.said = f.Layer(dims, size)
	g.hidden = f.Layer(len(widths)*wide+2*size, hidden)
	g.out = f.Layer(hidden, codes)
	if err = f.Close(); err != nil {
		return nil, fmt.Errorf("the model: %w", err)
	}
	return g, nil
}

var link = regexp.MustCompile(`<url:[^>]*>`)

// plain is a redacted text as the model was trained to read it.
func plain(text string) string {
	text = link.ReplaceAllString(strings.ToLower(text), " [link] ")
	return strings.NewReplacer("<bank_number>", " [bank] ", "<phone>", " [phone] ", "<email>", " [mail] ").Replace(text)
}

// Score is how likely, from 0 to 1, the last of lines shows a strong code,
// read with the lines before it. The texts are redacted.
func (g *Gate) Score(lines []domain.Line) float64 {
	if len(lines) == 0 {
		return 0
	}
	last := lines[len(lines)-1]
	own := g.pieces.IDs(plain(last.Text))
	own = own[:min(len(own), maxOwn)]

	// Room for the widest convolution to stand on the first and last piece.
	edge := widths[len(widths)-1] / 2
	row := make([]float32, (len(own)+2*edge)*g.size)
	for i, id := range own {
		v := make([]float32, g.pieces.Dims())
		g.pieces.Add(v, id)
		copy(row[(i+edge)*g.size:], g.project.Apply(v))
	}
	var in []float32
	for i, w := range widths {
		var best []float32
		for at := range own {
			from := (at + edge - w/2) * g.size
			got := textmodel.ReLU(g.convs[i].Apply(row[from : from+w*g.size]))
			if best == nil {
				best = got
			}
			for j, v := range got {
				best[j] = max(best[j], v)
			}
		}
		if best == nil {
			return 0
		}
		in = append(in, best...)
	}

	var said [2][]int // by the message's sender, then by the other
	for _, l := range lines[max(0, len(lines)-1-earlier) : len(lines)-1] {
		who := 0
		if l.Side != last.Side {
			who = 1
		}
		said[who] = append(said[who], g.pieces.IDs(plain(l.Text))...)
	}
	for _, ids := range said {
		ids = ids[max(0, len(ids)-maxEarlier):]
		mean := make([]float32, g.pieces.Dims())
		for _, id := range ids {
			g.pieces.Add(mean, id)
		}
		for i := range mean {
			mean[i] /= float32(max(1, len(ids)))
		}
		in = append(in, textmodel.ReLU(g.said.Apply(mean))...)
	}

	top := math.Inf(-1)
	for i, z := range g.out.Apply(textmodel.ReLU(g.hidden.Apply(in))) {
		if g.strong[i] {
			top = max(top, float64(z))
		}
	}
	return 1 / (1 + math.Exp(-top))
}

// Suspicious reports whether the last of lines is worth asking the
// classifier about.
func (g *Gate) Suspicious(lines []domain.Line) bool { return g.Score(lines) >= Floor }
