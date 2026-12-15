package repository

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/locale"
)

// TreeTTL is how long a process keeps a category tree it read. Only
// migrations change the tree, so a minute bounds how long a process that
// outlives one shows the old tree.
const TreeTTL = time.Minute

type cachedTree struct {
	tree []domain.Category
	at   time.Time
}

type cachedCategories struct {
	Categories

	now   func() time.Time
	mu    sync.Mutex
	trees map[locale.Tag]cachedTree
	reads singleflight.Group
}

// CacheTree keeps each language's Tree from inner for TreeTTL; the
// requests that miss together share one read. Leaf and SpecNames go to
// inner.
func CacheTree(inner Categories, now func() time.Time) Categories {
	return &cachedCategories{Categories: inner, now: now, trees: map[locale.Tag]cachedTree{}}
}

func (c *cachedCategories) Tree(ctx context.Context, t locale.Tag) ([]domain.Category, error) {
	c.mu.Lock()
	hit, ok := c.trees[t]
	c.mu.Unlock()
	if ok && c.now().Sub(hit.at) < TreeTTL {
		return slices.Clone(hit.tree), nil
	}
	read := c.reads.DoChan(string(t), func() (any, error) {
		// A cancelled request must not fail the others waiting on this read.
		tree, err := c.Categories.Tree(context.WithoutCancel(ctx), t)
		if err != nil {
			return nil, fmt.Errorf("read the category tree: %w", err)
		}
		c.mu.Lock()
		c.trees[t] = cachedTree{tree: tree, at: c.now()}
		c.mu.Unlock()
		return tree, nil
	})
	select {
	case r := <-read:
		if r.Err != nil {
			return nil, r.Err
		}
		tree, ok := r.Val.([]domain.Category)
		if !ok {
			return nil, fmt.Errorf("the shared tree read returned %T", r.Val)
		}
		return slices.Clone(tree), nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for the category tree: %w", context.Cause(ctx))
	}
}
