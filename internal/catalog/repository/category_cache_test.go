package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/repository"
	"github.com/shopnexus/server/internal/platform/locale"
)

type countingTree struct {
	repository.Categories

	reads map[locale.Tag]int
	fail  error
}

func (c *countingTree) Tree(_ context.Context, t locale.Tag) ([]domain.Category, error) {
	c.reads[t]++
	if c.fail != nil {
		return nil, c.fail
	}
	return []domain.Category{{Code: "dien-thoai", DisplayName: string(t)}}, nil
}

func TestCacheTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	inner := &countingTree{reads: map[locale.Tag]int{}}
	cache := repository.CacheTree(inner, func() time.Time { return now })

	for range 3 {
		tree, err := cache.Tree(ctx, locale.Vietnamese)
		if err != nil || len(tree) != 1 || tree[0].DisplayName != string(locale.Vietnamese) {
			t.Fatalf("Tree = %v, %v", tree, err)
		}
	}
	if inner.reads[locale.Vietnamese] != 1 {
		t.Fatalf("reads within the TTL = %d, want 1", inner.reads[locale.Vietnamese])
	}

	tree, _ := cache.Tree(ctx, locale.Vietnamese)
	tree[0].DisplayName = "changed by a caller"
	if again, _ := cache.Tree(ctx, locale.Vietnamese); again[0].DisplayName != string(locale.Vietnamese) {
		t.Fatalf("a caller's change reached the cache: %q", again[0].DisplayName)
	}

	if _, err := cache.Tree(ctx, locale.English); err != nil || inner.reads[locale.English] != 1 {
		t.Fatalf("English read = %d, %v; want its own read", inner.reads[locale.English], err)
	}

	now = now.Add(repository.TreeTTL)
	if _, err := cache.Tree(ctx, locale.Vietnamese); err != nil || inner.reads[locale.Vietnamese] != 2 {
		t.Fatalf("reads after the TTL = %d, %v; want 2", inner.reads[locale.Vietnamese], err)
	}

	now = now.Add(repository.TreeTTL)
	inner.fail = errors.New("db down")
	if _, err := cache.Tree(ctx, locale.Vietnamese); err == nil {
		t.Fatal("a failed read returned no error")
	}
	inner.fail = nil
	if _, err := cache.Tree(ctx, locale.Vietnamese); err != nil || inner.reads[locale.Vietnamese] != 4 {
		t.Fatalf("reads after a failure = %d, %v; want 4, the failure not kept", inner.reads[locale.Vietnamese], err)
	}
}
