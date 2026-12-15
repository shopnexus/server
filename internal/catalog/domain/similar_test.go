package domain_test

import (
	"bytes"
	"testing"

	"github.com/shopnexus/server/internal/catalog/domain"
)

func TestSimilarTerms(t *testing.T) {
	t.Parallel()
	src := domain.SimilarSource{Title: "Xe đạp Asama", Category: "vehicles.bicycle", Price: 1_000_000}
	phrases, boosts := src.Terms()
	if len(phrases) != 1 || phrases[0].Text != "Xe đạp Asama" || phrases[0].Weight != 1 || !phrases[0].Exact {
		t.Fatalf("%+v", phrases)
	}
	if len(boosts) != 2 || boosts[0].Kind != domain.BoostCategory || boosts[0].Code != "vehicles.bicycle" ||
		boosts[1].Kind != domain.BoostPrice || boosts[1].PriceMin != 700_000 || boosts[1].PriceMax != 1_300_000 {
		t.Fatalf("%+v", boosts)
	}
	if domain.FuseSimilar != (domain.Weights{BM25: 0.5, Text: 1, Photo: 1, Boost: 0.5}) {
		t.Fatal("weights drifted from the spec")
	}
}

func TestSimilarBasis(t *testing.T) {
	t.Parallel()
	src := domain.SimilarSource{
		Title: "Xe đạp Asama", Category: "vehicles.bicycle", Price: 1_000_000, TextHash: []byte{1},
		Photos: []string{"a", "b"}, TextVersion: "t1", PhotoVersion: "p1", TextMin: 0.5, PhotoMin: 0.6,
	}
	reordered := src
	reordered.Photos = []string{"b", "a"}
	if !bytes.Equal(src.Basis(), reordered.Basis()) {
		t.Fatal("the photos' order moved the basis")
	}
	for name, change := range map[string]func(*domain.SimilarSource){
		"title":    func(s *domain.SimilarSource) { s.Title = "Xe đạp Martin" },
		"category": func(s *domain.SimilarSource) { s.Category = "vehicles.motorbike" },
		"price":    func(s *domain.SimilarSource) { s.Price = 900_000 },
		"text":     func(s *domain.SimilarSource) { s.TextHash = []byte{2} },
		"no text":  func(s *domain.SimilarSource) { s.TextHash = nil },
		"photos":   func(s *domain.SimilarSource) { s.Photos = []string{"a"} },
		"version":  func(s *domain.SimilarSource) { s.TextVersion = "t2" },
		"floor":    func(s *domain.SimilarSource) { s.PhotoMin = 0.7 },
	} {
		moved := src
		moved.Photos = []string{"a", "b"}
		change(&moved)
		if bytes.Equal(src.Basis(), moved.Basis()) {
			t.Errorf("%s: the basis did not move", name)
		}
	}
}
