package domain_test

import (
	"testing"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/discovery/domain"
)

func TestWeights(t *testing.T) {
	t.Parallel()
	if domain.FuseQuery != (catalogdomain.Weights{BM25: 1, Text: 1, Photo: 0.5, Boost: 0.75}) ||
		domain.FusePhoto != (catalogdomain.Weights{Photo: 1}) {
		t.Fatal("weights drifted from the spec")
	}
}
