package domain_test

import (
	"testing"
	"uuid"

	"github.com/shopnexus/server/internal/catalog/domain"
)

func TestRepeatKey(t *testing.T) {
	t.Parallel()
	a, b := uuid.NewV7(), uuid.NewV7()
	if domain.RepeatKey(a, "iPhone 13") != domain.RepeatKey(a, " iphone  13") {
		t.Fatal("case and spaces make another listing")
	}
	if domain.RepeatKey(a, "iPhone 13") == domain.RepeatKey(b, "iPhone 13") {
		t.Fatal("another seller's listing is a repeat")
	}
	if domain.RepeatKey(a, "iPhone 13") == domain.RepeatKey(a, "iPhone 14") {
		t.Fatal("another title is a repeat")
	}
}
