package domain_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/shopnexus/server/internal/assist/domain"
	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
)

func TestStripPhones(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, out string
		removed bool
	}{
		{"Liên hệ 0909 123 456 hoặc zalo 0909123456.", "Liên hệ hoặc zalo.", true},
		{"Gọi 0909.123.456, có ship.", "Gọi, có ship.", true},
		{"SĐT +84 909 123 456", "SĐT", true},
		{"Máy zin.\nLH 0976-421-234\nCó bớt", "Máy zin.\nLH\nCó bớt", true},
		{"Giá 4.500.000đ, pin 4700mAh, 1.200.000.000 đồng", "Giá 4.500.000đ, pin 4700mAh, 1.200.000.000 đồng", false},
		{"IMEI 012345678901234", "IMEI 012345678901234", false},
		{"Dùng 3 năm, màn 6.1 inch", "Dùng 3 năm, màn 6.1 inch", false},
	}
	for _, tc := range cases {
		out, removed := domain.StripPhones(tc.in)
		if out != tc.out || removed != tc.removed {
			t.Errorf("%q: %q %v, want %q %v", tc.in, out, removed, tc.out, tc.removed)
		}
	}
}

func TestAdDraft(t *testing.T) {
	t.Parallel()
	specs := []catalogdomain.CategorySpec{{Key: "storage", Name: "Dung lượng"}}
	r := domain.AdReply{Reply: item("iPhone 11 64GB Trắng", "Máy zin. Liên hệ 0912 345 678."), Specs: map[string]string{"storage": "64GB"}}
	d, removed, err := domain.AdDraft(r, 4_500_000, specs)
	if err != nil || !removed || d.Description != "Máy zin. Liên hệ." || d.Price == nil || *d.Price != 4_500_000 || len(d.Photos) != 0 ||
		!slices.Equal(d.Specs, []catalogdomain.Spec{{Key: "storage", Label: "Dung lượng", Value: "64GB"}}) {
		t.Fatalf("%+v %v %v", d, removed, err)
	}
	if d, removed, err = domain.AdDraft(domain.AdReply{Reply: item("iPhone 11", "Máy zin.")}, 5_000, specs); err != nil || removed ||
		d.Price != nil || len(d.Specs) != 0 {
		t.Fatalf("a price under 10,000: %+v %v %v", d, removed, err)
	}
	if _, _, err = domain.AdDraft(domain.AdReply{}, 4_500_000, specs); !errors.Is(err, domain.ErrNoItem) {
		t.Fatalf("no item: %v", err)
	}
}
