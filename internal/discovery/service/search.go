package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	"github.com/shopnexus/server/internal/discovery/domain"
	"github.com/shopnexus/server/internal/discovery/repository"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/provider/embed"
)

const (
	// SortNearby is the nearby feed, a sort search adds to catalog's: the
	// distance rings and freshness score the listings, with no q, photo or
	// like.
	SortNearby catalogdomain.SortOrder = "nearby"
	// nearRadiusKm bounds a nearest or nearby search that names no radius.
	nearRadiusKm = 50
)

// SearchInput is a search as the person shaped it.
type SearchInput struct {
	Query              string
	Category           string    // a root or a subcategory code
	Province           string    // a province code, empty for every province
	Seller             uuid.UUID // one seller's listings, zero for every seller
	PriceMin, PriceMax int64
	Conditions         []catalogdomain.Condition
	RadiusKm           int
	OffersOnly         bool
	Sort               catalogdomain.SortOrder // empty picks relevance with a query, newest without; or SortNearby
	Off                []string
	Near               catalogdomain.Near
	Cursor             string
	Limit              int
	Photo, Like        uuid.UUID // zero for none
	// Watch is a watch of the viewer's, zero for none; it brings its query
	// and filters, and goes with Sort, Off, Cursor and Limit alone.
	Watch uuid.UUID
	// Locale is the language of the chips; empty reads as the default.
	Locale locale.Tag
}

// SearchItem is a listing of a search page, and whether the viewer saved
// it.
type SearchItem struct {
	catalogsvc.SearchCard

	Saved bool `json:"saved"`
}

// SearchView is a page of a search.
type SearchView struct {
	// SearchID names the response, for the search events clients send back.
	SearchID   uuid.UUID     `json:"search_id"`
	Items      []SearchItem  `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
	Chips      []domain.Chip `json:"chips,omitempty"`
	// WatchID is the viewer's watch of the query, nil for none.
	WatchID *uuid.UUID `json:"watch_id,omitempty"`
}

// Search is UC-DSC-01 (q and photo), UC-DSC-02 (browsing, filters and like),
// UC-DSC-06, step 5 (a watch) and UC-DSC-05 (the nearby feed). The reader
// says what q asks for, for guests too, and that moves listings up or down
// beside the person's own filters. A signed-in viewer's q also searches by
// meaning: BM25, its text vector and the reading are fused by RRF, and
// without the vector the words and the reading answer alone, as they do for
// a guest. photo searches by a photo of the viewer's alone, and like by a
// listing. SortNearby browses by distance and age. A
// signed-in viewer's first page with q is kept in the history; a failed
// write is logged and the search still answers. A search of one
// seller's listings keeps no history and names no watch.
func (d *Discovery) Search(ctx context.Context, viewer *uuid.UUID, in SearchInput) (SearchView, error) {
	// UC-DSC-06 E6: a watch brings its query and filters alone.
	if in.Watch != uuid.Nil() {
		if in.Query != "" || in.Category != "" || in.Province != "" || in.PriceMin != 0 || in.PriceMax != 0 || len(in.Conditions) > 0 ||
			in.RadiusKm != 0 || in.OffersOnly || in.Near != (catalogdomain.Near{}) || in.Photo != uuid.Nil() || in.Like != uuid.Nil() ||
			in.Seller != uuid.Nil() {
			return SearchView{}, domain.ErrSearchConflict
		}
		// UC-DSC-06 E7
		if viewer == nil {
			return SearchView{}, authn.ErrUnauthenticated
		}
		// UC-DSC-06 E5
		w, found, err := d.d.Watches.Get(ctx, in.Watch)
		if err != nil {
			return SearchView{}, fmt.Errorf("read the watch: %w", err)
		}
		if !found || w.Account != *viewer {
			return SearchView{}, domain.ErrWatchNotFound
		}
		in.Query, in.Category, in.PriceMin, in.PriceMax = w.Query, w.Category, w.PriceMin, w.PriceMax
		in.OffersOnly, in.RadiusKm, in.Near = w.OffersOnly, w.RadiusKm, catalogdomain.Near{Commune: w.Commune}
		in.Conditions = w.Conditions
	}
	q := strings.TrimSpace(in.Query)
	photo, like := in.Photo != uuid.Nil(), in.Like != uuid.Nil()
	// E2
	if photo && (q != "" || like) {
		return SearchView{}, domain.ErrSearchConflict
	}
	if in.Sort == SortNearby && (q != "" || photo || like) {
		return SearchView{}, domain.ErrSearchConflict
	}
	// E1
	if photo && viewer == nil {
		return SearchView{}, authn.ErrUnauthenticated
	}
	// UC-DSC-02 E2 · UC-DSC-05 E2
	origin, err := d.d.Catalog.Origin(ctx, in.Near)
	if err != nil {
		return SearchView{}, fmt.Errorf("read the position: %w", err)
	}
	// UC-DSC-02 E3
	if in.Province != "" {
		provinces, provErr := d.d.Catalog.Provinces(ctx)
		if provErr != nil {
			return SearchView{}, fmt.Errorf("read the provinces: %w", provErr)
		}
		if !slices.ContainsFunc(provinces, func(p catalogdomain.Province) bool { return p.Code == in.Province }) {
			return SearchView{}, catalogdomain.ErrInvalidProvince
		}
	}
	offset, limit, err := window(in.Cursor, in.Limit)
	if err != nil {
		return SearchView{}, err
	}
	// UC-DSC-02 E4
	if in.PriceMin > 0 && in.PriceMax > 0 && in.PriceMin > in.PriceMax {
		return SearchView{}, domain.ErrInvalidPriceRange
	}
	sort := in.Sort
	if sort == "" {
		sort = catalogdomain.SortNewest
		if q != "" || photo || like {
			sort = catalogdomain.SortRelevance
		}
	}
	near := sort == catalogdomain.SortNearest || sort == SortNearby
	radius := in.RadiusKm
	// words are q without a distance such as "dưới 2km", which bounds the
	// search instead of being looked for in titles.
	words, asked := domain.CutDistance(q)
	far := asked.Asked(origin, in.Off)
	if far && asked.Within > 0 && (radius == 0 || asked.Within < radius) {
		radius = asked.Within
	}
	// UC-DSC-02 E1 · UC-DSC-05 E1
	if (near || radius > 0) && origin == nil {
		return SearchView{}, domain.ErrPositionRequired
	}
	if near && radius == 0 {
		radius = nearRadiusKm
	}
	filters := catalogdomain.Filters{
		PriceMin: in.PriceMin, PriceMax: in.PriceMax, Conditions: in.Conditions, OffersOnly: in.OffersOnly,
		Origin: origin, RadiusKm: radius, Province: in.Province, Seller: in.Seller,
	}
	category(&filters, in.Category)
	search := catalogdomain.Search{Filters: filters, Sort: sort, Offset: offset, Limit: limit + 1}
	if sort == SortNearby {
		search.Sort, search.Boosts = catalogdomain.SortRelevance, domain.NearbyBoosts(*origin, d.d.Now())
	}
	search.Vectors.TextMin, search.Vectors.PhotoMin = d.d.TextMin, d.d.PhotoMin
	// BR-DSC-02
	if viewer != nil {
		if search.ExcludeListings, search.ExcludeSellers, err = d.exclusions(ctx, *viewer); err != nil {
			return SearchView{}, err
		}
	}
	view := SearchView{SearchID: uuid.NewV7()}

	// A5
	if photo {
		// Photo search needs the image model; with it off the search is
		// unavailable, as when the model fails.
		if d.d.Image == nil {
			return SearchView{}, domain.ErrSearchUnavailable
		}
		now := d.d.Now()
		// E3
		up, upErr := d.d.Media.QueryUpload(ctx, *viewer, in.Photo)
		if upErr != nil {
			return SearchView{}, fmt.Errorf("check the search photo: %w", upErr)
		}
		vec, found, cacheErr := d.d.PhotoVectors.Get(ctx, in.Photo, d.d.ImageVersion, now)
		if cacheErr != nil {
			d.d.Log.WarnContext(ctx, "read the cached photo vector", "err", cacheErr)
		}
		if !found {
			img, imgErr := d.d.Media.QueryImage(ctx, *viewer, in.Photo)
			if imgErr != nil {
				return SearchView{}, fmt.Errorf("read the search photo: %w", imgErr)
			}
			vs, embedErr := d.d.Image.Embed(ctx, []string{embed.ImageInput(img)})
			// E4
			if embedErr != nil {
				d.d.Log.WarnContext(ctx, "embed the search photo", "err", embedErr)
				return SearchView{}, domain.ErrSearchUnavailable
			}
			vec = vs[0]
			if putErr := d.d.PhotoVectors.Put(ctx, in.Photo, d.d.ImageVersion, vec, up.ExpiresAt, now); putErr != nil {
				d.d.Log.WarnContext(ctx, "cache the photo vector", "err", putErr)
			}
		}
		search.Vectors.Photo, search.Weights = vec, domain.FusePhoto
	}

	// UC-DSC-02 A1, E5: catalog keeps the ranking, the filters and the
	// viewer's exclusions apply to it here.
	if like {
		ids, simErr := d.d.Catalog.Similar(ctx, in.Like)
		if simErr != nil {
			return SearchView{}, fmt.Errorf("read similar listings: %w", simErr)
		}
		if len(ids) == 0 {
			view.Items = []SearchItem{}
			return view, nil
		}
		search.Filters.IDs = ids
		if viewer != nil {
			search.ExcludeSellers = append(search.ExcludeSellers, *viewer)
		}
	}

	// names are the categories' Vietnamese names, by code.
	var names map[string]string
	if q != "" {
		now := d.d.Now()
		categories, catErr := d.d.Catalog.Categories(ctx, locale.Vietnamese)
		if catErr != nil {
			return SearchView{}, fmt.Errorf("read categories: %w", catErr)
		}
		names = make(map[string]string, len(categories))
		for _, c := range categories {
			names[c.Code] = c.DisplayName
		}
		vocab := domain.Vocabulary{Categories: names, Locale: in.Locale}
		if in.Locale != "" && in.Locale != locale.Vietnamese {
			named, nameErr := d.d.Catalog.Categories(ctx, in.Locale)
			if nameErr != nil {
				return SearchView{}, fmt.Errorf("read category names: %w", nameErr)
			}
			vocab.Labels = make(map[string]string, len(named))
			for _, c := range named {
				vocab.Labels[c.Code] = c.DisplayName
			}
		}
		// 2, 5. The same words always read the same, so off turns chips off
		// on every page alike.
		read := d.d.Reader.Read(words).Without(in.Off)
		if read.Place != "" {
			var placeErr error
			if vocab.Places, placeErr = d.d.Catalog.FindPlaces(ctx, []string{read.Place}); placeErr != nil {
				d.d.Log.WarnContext(ctx, "resolve the place", "err", placeErr)
			}
		}
		// 3. A guest's search embeds nothing: a vector costs money, and
		// guests search without a limit per person.
		if !like && viewer != nil && d.d.Text != nil {
			// A hung model costs the search this much, and its list is left out.
			ectx, cancel := context.WithTimeout(ctx, d.d.ModelTimeout)
			search.Vectors.Text = d.queryVector(ectx, d.d.Text, d.d.TextVersion, read.Text)
			cancel()
		}
		if search.Vectors.Text != nil {
			search.Weights = read.Fuse()
		}
		c := domain.Compile(read, vocab, origin, now, search.Vectors.Text != nil)
		search.Phrases = append(search.Phrases, c.Phrases...)
		search.Boosts = append(search.Boosts, c.Boosts...)
		if far {
			search.Boosts = append(search.Boosts, asked.Boosts(*origin)...)
		}
		if radius > 0 {
			search.Boosts = append(search.Boosts, domain.RadiusBoosts(c, *origin)...)
		}
		view.Chips = c.Chips
		if far {
			chip := asked.Chip()
			view.Chips = append(slices.DeleteFunc(view.Chips, func(o domain.Chip) bool { return o.ID == chip.ID }), chip)
		}
		d.d.Log.InfoContext(ctx, "search terms", "search_id", view.SearchID, "query", q, "read", read, "lists", search.Weights)
	}

	// 3. A2: an empty page keeps its chips.
	cards, err := d.d.Catalog.Search(ctx, search)
	if err != nil {
		return SearchView{}, fmt.Errorf("search listings: %w", err)
	}
	cards, view.NextCursor = cut(cards, offset, limit)
	if view.Items, err = d.withSaved(ctx, viewer, cards); err != nil {
		return SearchView{}, err
	}
	// 4. The first page with q is kept in the history.
	// UC-DSC-02 A3: one seller's listings keep none.
	scoped := in.Seller != uuid.Nil()
	if viewer != nil && q != "" && in.Cursor == "" && !scoped {
		// The history keeps the Vietnamese name, whatever the chip says.
		entry := repository.HistoryEntry{Query: q, SearchedAt: d.d.Now()}
		for _, c := range view.Chips {
			if c.Kind == domain.AttrCategory {
				entry.Category, entry.CategoryCode = names[c.Code], c.Code
				break
			}
		}
		if len(view.Items) > 0 {
			entry.PhotoURL = view.Items[0].CoverThumbURL
		}
		if err = d.d.History.Remember(ctx, *viewer, entry); err != nil {
			d.d.Log.WarnContext(ctx, "remember the search", "err", err)
		}
	}
	// A3
	if viewer != nil && q != "" && !scoped {
		id, found, keyErr := d.d.Watches.ByKey(ctx, *viewer, domain.HistoryKey(q))
		switch {
		case keyErr != nil:
			d.d.Log.WarnContext(ctx, "read the watch of the query", "err", keyErr)
		case found:
			view.WatchID = &id
		default:
		}
	}
	// UC-DSC-06, step 5: the first page resets the new count.
	if in.Watch != uuid.Nil() && in.Cursor == "" {
		if err = d.d.Watches.Seen(ctx, *viewer, in.Watch); err != nil {
			d.d.Log.WarnContext(ctx, "see the watch", "err", err)
		}
	}
	return view, nil
}

// category sets f's root or subcategory from a code: a subcategory has a
// dot. Search and Sweep call it.
func category(f *catalogdomain.Filters, code string) {
	if strings.Contains(code, ".") {
		f.CategoryCode = code
	} else {
		f.CategoryRoot = code
	}
}

// queryVector embeds a search text with m, from the cache when the same text
// was embedded under version and the row is still kept. A model that fails
// gives nil, and the search runs without that list.
func (d *Discovery) queryVector(ctx context.Context, m embed.Model, version, text string) []float32 {
	now := d.d.Now()
	v, found, err := d.d.QueryVectors.Get(ctx, version, text, now)
	if err != nil {
		d.d.Log.WarnContext(ctx, "read the cached query vector", "err", err)
	}
	if found {
		return v
	}
	vs, err := m.Embed(ctx, []string{text})
	if err != nil {
		d.modelFailed(ctx, "embed the query", err, "version", version)
		return nil
	}
	if err = d.d.QueryVectors.Put(ctx, version, text, vs[0], now); err != nil {
		d.d.Log.WarnContext(ctx, "cache the query vector", "err", err)
	}
	d.startVectorSweep(ctx, now)
	return vs[0]
}

// budgetWarnEvery is how often a spent model budget is logged; search goes
// on without the model meanwhile.
const budgetWarnEvery = time.Minute

// modelFailed logs a model call that failed; a spent budget (402) once per
// budgetWarnEvery, since every search meets it until it resets.
func (d *Discovery) modelFailed(ctx context.Context, msg string, err error, args ...any) {
	if errors.Is(err, embed.ErrBudgetSpent) {
		now := d.d.Now().Unix()
		last := d.budgetWarned.Load()
		if now-last < int64(budgetWarnEvery/time.Second) || !d.budgetWarned.CompareAndSwap(last, now) {
			return
		}
		msg += "; the budget is spent"
	}
	d.d.Log.WarnContext(ctx, msg, append(args, "err", err)...)
}

// startVectorSweep starts the day's sweep of the text vectors once per
// process and day, after a write; Restate runs one per day.
func (d *Discovery) startVectorSweep(ctx context.Context, now time.Time) {
	day := now.UTC().Format(time.DateOnly)
	if d.d.Sweeps == nil || d.vectorDay.Swap(day) == day {
		return
	}
	if err := d.d.Sweeps.SweepVectors(ctx, day); err != nil {
		d.vectorDay.Store("")
		d.d.Log.WarnContext(ctx, "start the vector sweep", "err", err)
	}
}

// SweepVectors deletes the text vectors that fell out of use and the least
// used past domain.VectorCacheMax.
func (d *Discovery) SweepVectors(ctx context.Context) (int64, error) {
	n, err := d.d.QueryVectors.Sweep(ctx, d.d.Now(), domain.VectorKeepUnused, domain.VectorKeepUsed, domain.VectorCacheMax)
	if err != nil {
		return 0, fmt.Errorf("sweep the text vectors: %w", err)
	}
	d.d.Log.InfoContext(ctx, "swept the text vectors", "deleted", n)
	return n, nil
}

// window reads a cursor, the offset of the next page, and clips the limit so
// a search stops at catalogdomain.MaxResults. Links published before
// 2026-12-26 end their cursor with an r, which says nothing now.
func window(cursor string, limit int) (offset, size int, err error) {
	if cursor != "" {
		offset, err = strconv.Atoi(strings.TrimSuffix(cursor, "r"))
		if err != nil || offset < 0 || offset >= catalogdomain.MaxResults {
			return 0, 0, domain.ErrInvalidCursor
		}
	}
	size = limit
	if size <= 0 {
		size = page.DefaultLimit
	}
	return offset, min(size, catalogdomain.MaxResults-offset), nil
}

// cut drops the extra card a page read to learn whether another follows,
// and gives the next page's cursor.
func cut(cards []catalogsvc.SearchCard, offset, limit int) (kept []catalogsvc.SearchCard, next string) {
	if len(cards) <= limit {
		return cards, ""
	}
	if offset+limit >= catalogdomain.MaxResults {
		return cards[:limit], ""
	}
	return cards[:limit], strconv.Itoa(offset + limit)
}

// withSaved marks the cards the viewer saved, in one read.
func (d *Discovery) withSaved(ctx context.Context, viewer *uuid.UUID, cards []catalogsvc.SearchCard) ([]SearchItem, error) {
	out := make([]SearchItem, len(cards))
	for i := range cards {
		out[i] = SearchItem{SearchCard: cards[i]}
	}
	if viewer == nil || len(cards) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(cards))
	for i := range cards {
		ids[i] = cards[i].ID
	}
	saved, err := d.d.Saves.SavedAmong(ctx, *viewer, ids)
	if err != nil {
		return nil, fmt.Errorf("read saves: %w", err)
	}
	for i := range out {
		out[i].Saved = saved[out[i].ID]
	}
	return out, nil
}
