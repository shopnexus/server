package service

import (
	"context"
	"slices"
	"uuid"

	"github.com/shopnexus/server/internal/chotot/domain"
)

// Drafts is UC-LST-04 A1: the imports that wait as drafts, read from
// ShopNexus alone, so Nháp lists them while Chợ Tốt is down.
func (c *Chotot) Drafts(ctx context.Context, account uuid.UUID) (ImportListView, error) {
	_, linked, err := c.d.Links.Get(ctx, account)
	if err != nil {
		return ImportListView{}, err //nolint:wrapcheck // the store names it
	}
	// Posting a draft needs the link, so an unlinked account lists none.
	if !linked {
		return ImportListView{Items: []ImportView{}}, nil
	}
	imps, err := c.d.Imports.List(ctx, account)
	if err != nil {
		return ImportListView{}, err //nolint:wrapcheck // the store names it
	}
	now := c.d.Now()
	drafts := make([]domain.Import, 0, len(imps))
	for i := range imps {
		if imps[i].WaitsAsDraft(now) {
			drafts = append(drafts, imps[i])
		}
	}
	slices.SortStableFunc(drafts, func(a, b domain.Import) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	items, err := c.d.importViews(ctx, account, drafts, now)
	if err != nil {
		return ImportListView{}, err
	}
	return ImportListView{Items: items}, nil
}

// DeleteDraft is UC-LST-04 A7: it forgets the import while it waits as a
// draft, so the listing is importable again; its photos expire on their
// own. Any other import, or none, changes nothing.
func (c *Chotot) DeleteDraft(ctx context.Context, account uuid.UUID, listID int64) error {
	return c.d.Imports.DeleteDraft(ctx, account, listID) //nolint:wrapcheck // the store names it
}
