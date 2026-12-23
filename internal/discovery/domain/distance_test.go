package domain_test

import (
	"testing"

	"github.com/shopnexus/server/internal/discovery/domain"
)

func TestCutDistance(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]struct {
		rest string
		d    domain.Distance
	}{
		"máy tính dưới 2km":                {"máy tính", domain.Distance{Within: 2}},
		"máy tính trên 10km":               {"máy tính", domain.Distance{Beyond: 10}},
		"may tinh duoi 2 km":               {"may tinh", domain.Distance{Within: 2}},
		"xe đạp trong vòng 1,5km giá rẻ":   {"xe đạp giá rẻ", domain.Distance{Within: 2}},
		"ghế cách tôi dưới 5 cây số":       {"ghế", domain.Distance{Within: 5}},
		"xe máy đi dưới 20km":              {"xe máy đi dưới 20km", domain.Distance{}},
		"xe máy dưới 10000km":              {"xe máy dưới 10000km", domain.Distance{}},
		"máy tính dưới 2 triệu":            {"máy tính dưới 2 triệu", domain.Distance{}},
		"Bút soi quang 15km butsoisac15km": {"Bút soi quang 15km butsoisac15km", domain.Distance{}},
	} {
		if rest, d := domain.CutDistance(q); rest != want.rest || d != want.d {
			t.Errorf("%q: %q %+v", q, rest, d)
		}
	}
}
