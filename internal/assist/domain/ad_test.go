package domain_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/shopnexus/server/internal/assist/domain"
	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
)

func TestAdCondition(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]catalogdomain.Condition{
		"Đã sử dụng (chưa sửa chữa)": catalogdomain.ConditionUsed,
		"Đã sử dụng (qua sửa chữa)":  catalogdomain.ConditionUsed,
		"Mới":                        catalogdomain.ConditionNew,
		"Như mới":                    catalogdomain.ConditionLikeNew,
		"Mới 99%":                    catalogdomain.ConditionLikeNew,
		"Đang cập nhật":              "",
	} {
		got, ok := domain.AdCondition([]catalogdomain.Spec{{Label: "Hãng", Value: "Apple"}, {Label: "Tình trạng", Value: value}})
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", value, got, ok, want)
		}
	}
	if _, ok := domain.AdCondition([]catalogdomain.Spec{{Label: "Hãng", Value: "Mới"}}); ok {
		t.Error("no condition field")
	}
}

// The schema asks for each of the category's specs by key; without specs
// it is the read's. The answer keeps the category's keys with a value, in
// its order, cut to catalog's length.
func TestAdSpecs(t *testing.T) {
	t.Parallel()
	specs := []catalogdomain.CategorySpec{{Key: "brand", Name: "Hãng"}, {Key: "screen_size", Name: "Kích thước"}, {Key: "refresh_rate", Name: "Tần số quét"}}
	var schema struct {
		Required   []string `json:"required"`
		Properties struct {
			Specs struct {
				Required   []string                     `json:"required"`
				Properties map[string]map[string]string `json:"properties"`
			} `json:"specs"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(domain.AdReplySchema(specs), &schema); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(schema.Required, "specs") || !slices.Equal(schema.Properties.Specs.Required, []string{"brand", "screen_size", "refresh_rate"}) ||
		schema.Properties.Specs.Properties["screen_size"]["description"] != "Kích thước" {
		t.Fatalf("%+v", schema)
	}
	if !bytes.Equal(domain.AdReplySchema(nil), domain.ReplySchema) {
		t.Fatal("a category without specs asks for specs")
	}

	rep, err := domain.ParseAdReply(`{"subject":"màn hình","found":true,"title":"Màn hình Asus VG279Q1A 165Hz","description":"Màn hình.",` +
		`"specs":{"refresh_rate":" 165Hz ","brand":"Asus","screen_size":"","ram":"8 GB"},"reason":""}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []catalogdomain.Spec{{Key: "brand", Label: "Hãng", Value: "Asus"}, {Key: "refresh_rate", Label: "Tần số quét", Value: "165Hz"}}
	if got := domain.SpecValues(rep.Specs, specs); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	long := strings.Repeat("a", catalogdomain.MaxSpecText+5)
	if got := domain.SpecValues(map[string]string{"brand": long}, specs); len(got) != 1 || len(got[0].Value) != catalogdomain.MaxSpecText {
		t.Fatalf("%+v", got)
	}
	if got := domain.SpecValues(map[string]string{"brand": "Không rõ"}, specs); len(got) != 0 {
		t.Fatalf("an unknown value stays: %+v", got)
	}
	if got := domain.SpecValues(nil, specs); got == nil || len(got) != 0 {
		t.Fatalf("no specs: %#v", got)
	}
}
