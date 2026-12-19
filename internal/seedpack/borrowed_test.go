package seedpack_test

import (
	"slices"
	"testing"

	"github.com/shopnexus/server/internal/seedpack"
)

func TestDropBorrowed(t *testing.T) {
	t.Parallel()
	cat := &seedpack.Listing{Key: "cat", Photos: []string{"c"}}
	keyboard := &seedpack.Listing{Key: "keyboard", Photos: []string{"k", "c", "k2"}}
	hub := &seedpack.Listing{Key: "hub", Photos: []string{"h", "s"}}
	charger := &seedpack.Listing{Key: "charger", Photos: []string{"s", "c"}}
	ls := []*seedpack.Listing{cat, keyboard, hub, charger}
	if got := seedpack.Borrowed(ls); !slices.Equal(got[1], []int{1}) || got[0] != nil || !slices.Equal(got[2], []int{1}) || !slices.Equal(got[3], []int{1}) {
		t.Fatalf("Borrowed = %v", got)
	}
	if n := seedpack.DropBorrowed(ls); n != 3 {
		t.Fatalf("dropped %d, want 3", n)
	}
	// First photos stay even when shared; own later photos stay.
	for _, c := range []struct {
		l    *seedpack.Listing
		want []string
	}{{cat, []string{"c"}}, {keyboard, []string{"k", "k2"}}, {hub, []string{"h"}}, {charger, []string{"s"}}} {
		if !slices.Equal(c.l.Photos, c.want) {
			t.Errorf("%s photos %v, want %v", c.l.Key, c.l.Photos, c.want)
		}
	}
}
