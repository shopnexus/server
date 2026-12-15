package repository

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/cache"
	"github.com/shopnexus/server/internal/platform/locale"
)

// TreeTTL is how long a process keeps a category tree it read. Only
// migrations change the tree, so a minute bounds how long a process that
// outlives one shows the old tree.
const TreeTTL = time.Minute

type cachedCategories struct {
	Categories

	trees *cache.Map[[]domain.Category]
}

// CacheTree keeps each language's Tree from inner for TreeTTL; the
// requests that miss together share one read. Leaf and SpecNames go to
// inner.
func CacheTree(inner Categories, now func() time.Time) Categories {
	return &cachedCategories{Categories: inner, trees: cache.New[[]domain.Category](TreeTTL, len(locale.Supported), now)}
}

func (c *cachedCategories) Tree(ctx context.Context, t locale.Tag) ([]domain.Category, error) {
	tree, err := c.trees.Load(ctx, string(t), func(ctx context.Context) ([]domain.Category, error) {
		read, err := c.Categories.Tree(ctx, t)
		if err != nil {
			return nil, fmt.Errorf("read the category tree: %w", err)
		}
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("load the category tree: %w", err)
	}
	return slices.Clone(tree), nil
}
