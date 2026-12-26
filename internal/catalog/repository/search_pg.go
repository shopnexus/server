package repository

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/pgvec"
)

type pgSearches struct{ db *pgxpool.Pool }

func NewSearches(db *pgxpool.Pool) Searches { return pgSearches{db} }

// query assembles one ParadeDB query from fixed fragments and generated
// parameter names; no caller value reaches the SQL text. Every parameter
// carries its type, which ParadeDB's overloaded builders need.
type query struct {
	args pgx.StrictNamedArgs
	n    int
}

func (q *query) arg(v any, cast string) string {
	name := fmt.Sprintf("p%d", q.n)
	q.n++
	q.args[name] = v
	return "@" + name + "::" + cast
}

func array(items []string) string {
	return "ARRAY[" + strings.Join(items, ", ") + "]::paradedb.searchqueryinput[]"
}

// box matches the points in domain.Box around p.
func (q *query) box(p domain.Point, km float64) string {
	lo, hi := domain.Box(p, km)
	return `paradedb.boolean(must => ` + array([]string{
		`paradedb.range('lat', numrange(` + q.arg(lo.Lat, "numeric") + `, ` + q.arg(hi.Lat, "numeric") + `, '[]'))`,
		`paradedb.range('lng', numrange(` + q.arg(lo.Lng, "numeric") + `, ` + q.arg(hi.Lng, "numeric") + `, '[]'))`,
	}) + `)`
}

// priceRange matches prices between lo and hi; 0 leaves that end open.
func (q *query) priceRange(lo, hi int64) string {
	var low, high any
	if lo > 0 {
		low = lo
	}
	if hi > 0 {
		high = hi
	}
	return `paradedb.range('price', int8range(` + q.arg(low, "bigint") + `, ` + q.arg(high, "bigint") + `, '[]'))`
}

// must is the filters, and with phrases the rule that one of them matches.
func (q *query) must(s domain.Search) []string {
	f := s.Filters
	out := []string{`paradedb.term('status', ` + q.arg(string(domain.StatusActive), "text") + `)`}
	if f.CategoryRoot != "" {
		out = append(out, `paradedb.term('category_root', `+q.arg(f.CategoryRoot, "text")+`)`)
	}
	if f.CategoryCode != "" {
		out = append(out, `paradedb.term('category_code', `+q.arg(f.CategoryCode, "text")+`)`)
	}
	if f.PriceMin > 0 || f.PriceMax > 0 {
		out = append(out, q.priceRange(f.PriceMin, f.PriceMax))
	}
	if len(f.Conditions) > 0 {
		conds := make([]string, 0, len(f.Conditions))
		for _, c := range f.Conditions {
			conds = append(conds, `paradedb.term('condition', `+q.arg(string(c), "text")+`)`)
		}
		out = append(out, `paradedb.boolean(should => `+array(conds)+`)`)
	}
	if f.OffersOnly {
		out = append(out, `paradedb.term('allow_offers', true)`)
	}
	if f.Province != "" {
		out = append(out, `paradedb.term_set(ARRAY(SELECT paradedb.term('commune_code', code) FROM region.communes WHERE province_code = `+
			q.arg(f.Province, "text")+`))`)
	}
	if f.Origin != nil && f.RadiusKm > 0 {
		out = append(out, q.box(*f.Origin, float64(f.RadiusKm)))
	}
	if len(s.Phrases) > 0 {
		var phrases []string
		for _, p := range s.Phrases {
			switch {
			case p.Weight > 0 && p.AllWords:
				phrases = append(phrases, q.allWords(p))
			case p.Weight > 0:
				phrases = append(phrases, q.phrase(p)...)
			default:
			}
		}
		if len(phrases) == 0 {
			phrases = []string{`paradedb.empty()`}
		}
		out = append(out, `paradedb.boolean(should => `+array(phrases)+`)`)
	}
	return out
}

const (
	// fuzzyRunes is the length from which a word may match with one edit.
	fuzzyRunes = 5
	// fuzzyWords is the longest phrase whose words may: a longer one has other
	// words to match by, and the edits took two thirds of its time.
	fuzzyWords = 3
)

// textFields are the index's title, description and specs fields for p:
// as written, or with diacritics folded away (migration 0076).
func textFields(p domain.Phrase) (title, description, specs string) {
	if p.Folded {
		return "'title_folded'", "'description_folded'", "'specs_folded'"
	}
	return "'title'", "'description'", "'specs_text'"
}

// phrase matches the title at twice its weight, description and specs at
// its weight, and unless p is exact or over fuzzyWords the title's long words
// with one edit at half of it, in the fields textFields names.
func (q *query) phrase(p domain.Phrase) []string {
	text := q.arg(p.Text, "text")
	title, description, specs := textFields(p)
	out := []string{
		`paradedb.boost(` + q.arg(2*p.Weight, "real") + `, paradedb.match(` + title + `, ` + text + `))`,
		`paradedb.boost(` + q.arg(p.Weight, "real") + `, paradedb.match(` + description + `, ` + text + `))`,
		`paradedb.boost(` + q.arg(p.Weight, "real") + `, paradedb.match(` + specs + `, ` + text + `))`,
	}
	words := strings.Fields(p.Text)
	if p.Exact || len(words) > fuzzyWords {
		return out
	}
	var long []string
	for _, w := range words {
		if utf8.RuneCountInString(w) >= fuzzyRunes {
			long = append(long, w)
		}
	}
	if len(long) > 0 {
		out = append(out, `paradedb.boost(`+q.arg(p.Weight/2, "real")+`, paradedb.match(`+title+`, `+
			q.arg(strings.Join(long, " "), "text")+`, distance => 1))`)
	}
	return out
}

// allWords matches a listing holding every word of p, each in its title,
// description or specs. A word is a run of letters and digits; a phrase of
// none matches nothing.
func (q *query) allWords(p domain.Phrase) string {
	fields := strings.FieldsFunc(p.Text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	words := make([]string, 0, len(fields))
	title, description, specs := textFields(p)
	for _, w := range fields {
		text := q.arg(w, "text")
		words = append(words, `paradedb.boolean(should => `+array([]string{
			`paradedb.match(` + title + `, ` + text + `)`,
			`paradedb.match(` + description + `, ` + text + `)`,
			`paradedb.match(` + specs + `, ` + text + `)`,
		})+`)`)
	}
	if len(words) == 0 {
		return `paradedb.empty()`
	}
	return `paradedb.boolean(must => ` + array(words) + `)`
}

// should is the boosts as constant scores, and the demoted phrases.
func (q *query) should(s domain.Search) []string {
	var out []string
	for _, p := range s.Phrases {
		if p.Weight < 0 {
			out = append(out, q.phrase(p)...)
		}
	}
	for _, b := range s.Boosts {
		var clause string
		switch b.Kind {
		case domain.BoostCategory:
			clause = `paradedb.term('category_code', ` + q.arg(b.Code, "text") + `)`
		case domain.BoostCategoryRoot:
			clause = `paradedb.term('category_root', ` + q.arg(b.Code, "text") + `)`
		case domain.BoostPrice:
			clause = q.priceRange(b.PriceMin, b.PriceMax)
		case domain.BoostCondition:
			clause = `paradedb.term('condition', ` + q.arg(string(b.Condition), "text") + `)`
		case domain.BoostOffers:
			clause = `paradedb.term('allow_offers', true)`
		case domain.BoostNear:
			clause = q.box(b.Near, b.RadiusKm)
		case domain.BoostFresh:
			clause = `paradedb.range('published_at', tstzrange(` + q.arg(b.Since, "timestamptz") + `, NULL, '[]'))`
		default:
			continue // a kind nothing here knows cannot reach the query
		}
		out = append(out, `paradedb.const_score(`+q.arg(b.Weight, "real")+`, `+clause+`)`)
	}
	return out
}

// Every search finds active listings only, so a suspended seller's listings
// are all out. NOT IN keeps ParadeDB from its top-K scan; the array allows
// it, but slows a scan of every match by a third (pg_search 0.26).
const (
	notSuspended     = `seller_id NOT IN (SELECT id FROM account.suspended_accounts)`
	notSuspendedTopK = `seller_id <> ALL(ARRAY(SELECT id FROM account.suspended_accounts))`
)

// where is the search's condition, the index's and the plain ones, with
// notSuspendedTopK for a top-K scan or notSuspended.
func (q *query) where(s domain.Search, suspended string) string {
	sql := `id @@@ paradedb.boolean(must => ` + array(q.must(s))
	if should := q.should(s); len(should) > 0 {
		sql += `, should => ` + array(should)
	}
	sql += `)`
	return sql + ` AND ` + strings.Join(append(q.plain(s, ""), suspended), " AND ")
}

// distanceSQL is the great-circle distance in km from the origin parameters.
const distanceSQL = `(12742 * asin(sqrt(power(sin(radians(lat - @olat) / 2), 2)
       + cos(radians(@olat)) * cos(radians(lat)) * power(sin(radians(lng - @olng) / 2), 2))))`

// matches selects cols of the listings where matches, for an outer ORDER
// BY. OFFSET 0 keeps the sort out of ParadeDB, for orders its top-K cannot
// keep stable: with the ID as a tie-break it slows with every match
// (pg_search 0.26).
func matches(cols, where string) string {
	return `(SELECT ` + cols + ` FROM catalog.listings WHERE ` + where + ` OFFSET 0) AS m`
}

// closeShare is the share of the best match's score a listing needs to stay
// in a search sorted by something else. A phrase matches any of its words, so
// "balo nam vải canvas" matched a fifth of the catalog and its cheapest were
// pens. At 0.6 a price page holds as many of the words as a relevance page
// (2026-12-27).
const closeShare = 0.6

// closeOnly reports whether s sorts by something else than the score, and the
// score says how well a listing matches: phrases, none needing every word.
func closeOnly(s domain.Search) bool {
	switch s.Sort { //nolint:exhaustive // the rest go by relevance
	case domain.SortNewest, domain.SortPriceAsc, domain.SortPriceDesc, domain.SortNearest:
		return len(s.Phrases) > 0 && !slices.ContainsFunc(s.Phrases, func(p domain.Phrase) bool { return p.AllWords })
	default:
		return false
	}
}

// best selects cols of the listings where matches that score near the best
// one, at most MaxResults, for another order to sort.
func (q *query) best(cols, where string) string {
	q.args["most"], q.args["close"] = domain.MaxResults, closeShare
	return `(SELECT ` + cols + `, score FROM (SELECT ` + cols + `, score, max(score) OVER () AS top FROM (
SELECT ` + cols + `, paradedb.score(id) AS score FROM catalog.listings WHERE ` + where + `
ORDER BY score DESC LIMIT @most) AS s) AS t WHERE score >= @close::float8 * top) AS m`
}

// photosPerListing is how many photo rows the photo list reads for each
// listing it keeps, before it groups them by listing, up to maxPhotoRows:
// from 1200 rows of 110,000 Postgres compares every photo instead of using
// the index, 450 ms against 80 (2026-12-27).
const (
	photosPerListing = 4
	maxPhotoRows     = 800
)

// A relevance page needs the top of each list; a listing deep in every list
// rarely outranks the page. Short lists keep the top-K scans fast: ParadeDB's
// BM25 took 172 ms at 500 and 44 ms at 100.
const (
	listDepthFactor = 3
	minListDepth    = 60
	// topKMargin is how many more listings ParadeDB's top-K keeps than the
	// page or list needs, so a tie at its cut rarely changes what it holds.
	topKMargin = 20
)

// listDepth is how many listings each list of a hybrid search reads.
func listDepth(s domain.Search) int {
	switch s.Sort { //nolint:exhaustive // relevance and the default read by the page
	case domain.SortNewest, domain.SortPriceAsc, domain.SortPriceDesc, domain.SortNearest:
		return domain.MaxResults
	default:
		return min(max(listDepthFactor*(s.Offset+s.Limit), minListDepth), domain.MaxResults)
	}
}

// filters is the person's filters and the plain conditions as SQL on the
// listings alias l, for the vector lists. The BM25 list gets the same
// filters through must and plain.
func (q *query) filters(s domain.Search) string {
	f := s.Filters
	out := []string{`l.status = ` + q.arg(string(domain.StatusActive), "text")}
	if f.CategoryRoot != "" {
		out = append(out, `l.category_root = `+q.arg(f.CategoryRoot, "text"))
	}
	if f.CategoryCode != "" {
		out = append(out, `l.category_code = `+q.arg(f.CategoryCode, "text"))
	}
	if f.PriceMin > 0 {
		out = append(out, `l.price >= `+q.arg(f.PriceMin, "bigint"))
	}
	if f.PriceMax > 0 {
		out = append(out, `l.price <= `+q.arg(f.PriceMax, "bigint"))
	}
	if len(f.Conditions) > 0 {
		out = append(out, `l.condition = ANY(`+q.arg(f.Conditions, "text[]")+`)`)
	}
	if f.OffersOnly {
		out = append(out, `l.allow_offers`)
	}
	if f.Origin != nil && f.RadiusKm > 0 {
		out = append(out, distanceSQL+` <= @radius`)
	}
	return strings.Join(append(append(out, q.plain(s, "l.")...), `l.`+notSuspended), " AND ")
}

// plain is the conditions the index does not hold, as plain SQL on the
// listings alias: the province off the BM25 scan, the seller, the IDs filter, the listings
// and sellers left out.
func (q *query) plain(s domain.Search, alias string) []string {
	var out []string
	// The index holds the province for the BM25 scan, which passes no alias.
	if s.Filters.Province != "" && alias != "" {
		out = append(out, alias+`commune_code IN (SELECT code FROM region.communes WHERE province_code = `+q.arg(s.Filters.Province, "text")+`)`)
	}
	if s.Filters.Seller != (uuid.UUID{}) {
		out = append(out, alias+`seller_id = `+q.arg(s.Filters.Seller, "uuid"))
	}
	if len(s.Filters.IDs) > 0 {
		out = append(out, alias+`id = ANY(`+q.arg(s.Filters.IDs, "uuid[]")+`)`)
	}
	if len(s.ExcludeListings) > 0 {
		out = append(out, alias+`id <> ALL(`+q.arg(s.ExcludeListings, "uuid[]")+`)`)
	}
	if len(s.ExcludeSellers) > 0 {
		out = append(out, alias+`seller_id <> ALL(`+q.arg(s.ExcludeSellers, "uuid[]")+`)`)
	}
	return out
}

// points is a listing's boost points as plain SQL on l: each boost's
// weight when it matches.
func (q *query) points(boosts []domain.Boost) string {
	terms := make([]string, 1, 1+len(boosts))
	terms[0] = "0"
	for _, b := range boosts {
		var cond string
		switch b.Kind {
		case domain.BoostCategory:
			cond = `l.category_code = ` + q.arg(b.Code, "text")
		case domain.BoostCategoryRoot:
			cond = `l.category_root = ` + q.arg(b.Code, "text")
		case domain.BoostPrice:
			var c []string
			if b.PriceMin > 0 {
				c = append(c, `l.price >= `+q.arg(b.PriceMin, "bigint"))
			}
			if b.PriceMax > 0 {
				c = append(c, `l.price <= `+q.arg(b.PriceMax, "bigint"))
			}
			if len(c) == 0 {
				continue
			}
			cond = strings.Join(c, " AND ")
		case domain.BoostCondition:
			cond = `l.condition = ` + q.arg(string(b.Condition), "text")
		case domain.BoostOffers:
			cond = `l.allow_offers`
		case domain.BoostNear:
			lo, hi := domain.Box(b.Near, b.RadiusKm)
			cond = `l.lat BETWEEN ` + q.arg(lo.Lat, "float8") + ` AND ` + q.arg(hi.Lat, "float8") +
				` AND l.lng BETWEEN ` + q.arg(lo.Lng, "float8") + ` AND ` + q.arg(hi.Lng, "float8")
		case domain.BoostFresh:
			cond = `l.published_at >= ` + q.arg(b.Since, "timestamptz")
		default:
			continue
		}
		terms = append(terms, `CASE WHEN `+cond+` THEN `+q.arg(b.Weight, "float8")+` ELSE 0 END`)
	}
	return strings.Join(terms, " + ")
}

// hybrid is the WITH clause of a hybrid search: one CTE per list, each at
// most depth listings ranked from 1, and fused, the weighted RRF score of
// every listing a list found.
func (q *query) hybrid(s domain.Search, depth int) string {
	// Strict named args refuse a parameter the SQL does not use: the origin
	// goes in only with a radius or the nearest sort, the list size only
	// with a list.
	if o := s.Filters.Origin; o != nil && (s.Filters.RadiusKm > 0 || s.Sort == domain.SortNearest) {
		q.args["olat"], q.args["olng"] = o.Lat, o.Lng
		if s.Filters.RadiusKm > 0 {
			q.args["radius"] = s.Filters.RadiusKm
		}
	}
	var ctes, lists []string
	share := func(name string, w float64) {
		q.args["list"] = depth
		lists = append(lists, name)
		ctes = append(ctes, name+`_share AS (SELECT id, `+q.arg(w, "float8")+` / (`+
			strconv.Itoa(domain.RRFK)+` + rank) AS share FROM `+name+`)`)
	}
	if s.Weights.BM25 > 0 && len(s.Phrases) > 0 {
		where := q.where(s, notSuspendedTopK)
		if s.Filters.Origin != nil && s.Filters.RadiusKm > 0 {
			where += ` AND ` + distanceSQL + ` <= @radius`
		}
		// ParadeDB keeps the top by score alone and the outer sort breaks ties:
		// its top-K with the ID slows with every match (pg_search 0.26), and
		// sorting every match here took 100 ms for a title of common words.
		// An order other than relevance shows what each list found, so the
		// distant matches of words go, as in a search of words alone.
		if closeOnly(s) {
			ctes = append(ctes, `bm25 AS (SELECT id, row_number() OVER (ORDER BY score DESC, id) AS rank FROM `+q.best("id", where)+`)`)
		} else {
			q.args["bm25k"] = depth + topKMargin
			ctes = append(ctes, `bm25 AS (SELECT id, row_number() OVER (ORDER BY score DESC, id) AS rank FROM (
SELECT id, score FROM (SELECT id, paradedb.score(id) AS score FROM catalog.listings WHERE `+where+
				` ORDER BY score DESC LIMIT @bm25k) AS m ORDER BY score DESC, id LIMIT @list) b)`)
		}
		share("bm25", s.Weights.BM25)
	}
	if s.Weights.Text > 0 && s.Vectors.Text != nil {
		q.args["tq"], q.args["tv"], q.args["tmax"] = pgvec.Format(s.Vectors.Text), s.Vectors.TextVersion, 1-s.Vectors.TextMin
		// The floor stands outside the list: inside, Postgres reads on for
		// listings above it when the list is short, and plans for that.
		ctes = append(ctes, `txt AS (SELECT id, row_number() OVER (ORDER BY d, id) AS rank FROM (
SELECT t.listing_id AS id, t.embedding <=> @tq::halfvec(1024) AS d
FROM catalog.listing_text_vectors AS t JOIN catalog.listings AS l ON l.id = t.listing_id
WHERE t.model_version = @tv AND `+q.filters(s)+`
ORDER BY t.embedding <=> @tq::halfvec(1024) LIMIT @list) v WHERE d <= @tmax)`)
		share("txt", s.Weights.Text)
	}
	if s.Weights.Photo > 0 && s.Vectors.Photo != nil {
		q.args["pq"], q.args["pv"], q.args["pmax"], q.args["scan"] =
			pgvec.Format(s.Vectors.Photo), s.Vectors.PhotoVersion, 1-s.Vectors.PhotoMin, min(photosPerListing*depth, maxPhotoRows)
		ctes = append(ctes, `img AS (SELECT id, row_number() OVER (ORDER BY d, id) AS rank FROM (
SELECT id, min(d) AS d FROM (
    SELECT p.listing_id AS id, p.embedding <=> @pq::halfvec(1152) AS d
    FROM catalog.listing_photo_vectors AS p JOIN catalog.listings AS l ON l.id = p.listing_id
    WHERE p.model_version = @pv AND `+q.filters(s)+`
    ORDER BY p.embedding <=> @pq::halfvec(1152) LIMIT @scan) x
WHERE d <= @pmax GROUP BY id ORDER BY d, id LIMIT @list) v)`)
		share("img", s.Weights.Photo)
	}
	if s.Weights.Boost > 0 && len(s.Boosts) > 0 && len(lists) > 0 {
		pool := make([]string, len(lists))
		for i, l := range lists {
			pool[i] = `SELECT id FROM ` + l
		}
		ctes = append(ctes, `boost AS (SELECT id, row_number() OVER (ORDER BY points DESC, id) AS rank FROM (
SELECT l.id, `+q.points(s.Boosts)+` AS points FROM catalog.listings AS l JOIN (`+strings.Join(pool, " UNION ")+`) AS c ON c.id = l.id) p
WHERE points > 0)`)
		share("boost", s.Weights.Boost)
	}
	if len(lists) == 0 {
		// Nothing to fuse, such as a photo search whose list was left out:
		// an empty page rather than every listing.
		ctes = append(ctes, `fused AS (SELECT NULL::uuid AS id, 0::float8 AS score WHERE false)`)
		return `WITH ` + strings.Join(ctes, ",\n")
	}
	shares := make([]string, len(lists))
	for i, l := range lists {
		shares[i] = `SELECT id, share FROM ` + l + `_share`
	}
	ctes = append(ctes, `fused AS (SELECT id, sum(share) AS score FROM (`+strings.Join(shares, " UNION ALL ")+`) s GROUP BY id)`)
	return `WITH ` + strings.Join(ctes, ",\n")
}

func (s pgSearches) Search(ctx context.Context, in domain.Search) ([]domain.Hit, error) {
	if in.Hybrid() {
		return s.hybridSearch(ctx, in)
	}
	if in.Sort == domain.SortBlend {
		return s.blend(ctx, in)
	}
	if len(in.Phrases) == 0 && (len(in.Filters.IDs) > 0 || in.Sort == domain.SortNewest && in.Filters.RadiusKm == 0) {
		return s.direct(ctx, in)
	}
	q := query{args: pgx.StrictNamedArgs{"limit": in.Limit, "offset": in.Offset}}
	// near is the radius, which ParadeDB's index cannot hold. In the scan's
	// WHERE it turned the scan into an index scan filtering each match: 117
	// ms against 27 ms after the scan, for 7,700 matches (2026-12-15).
	var near string
	if o := in.Filters.Origin; o != nil && (in.Filters.RadiusKm > 0 || in.Sort == domain.SortNearest) {
		q.args["olat"], q.args["olng"] = o.Lat, o.Lng
		if in.Filters.RadiusKm > 0 {
			q.args["radius"] = in.Filters.RadiusKm
			near = distanceSQL + ` <= @radius`
		}
	}
	// topWhere keeps the radius inside a top-K, so the corners of the box do
	// not take its places.
	topWhere := func() string {
		where := q.where(in, notSuspendedTopK)
		if near != "" {
			where += ` AND ` + near
		}
		return where
	}
	// top is the order ParadeDB's top-K keeps by, when its result is stable:
	// prices tie too often for that, and distance is not in the index.
	var key, order, top string
	switch in.Sort { //nolint:exhaustive // relevance is the default order
	case domain.SortNewest:
		key, order, top = `fresh_at`, `fresh_at DESC, id DESC`, `fresh_at DESC`
	case domain.SortPriceAsc:
		key, order = `price`, `price ASC, id`
	case domain.SortPriceDesc:
		key, order = `price`, `price DESC, id`
	case domain.SortNearest:
		order = distanceSQL + `, id`
	default:
		key, order, top = `paradedb.score(id) AS score`, `score DESC, id`, `score DESC`
	}
	var from string
	switch {
	case closeOnly(in):
		cols := `id, lat, lng`
		if key != "" {
			cols += `, ` + key
		}
		from = q.best(cols, topWhere())
	case top != "":
		// The outer sort breaks the top-K's ties; it took half the time of
		// sorting every match, with the same pages (2026-12-10).
		q.args["k"] = in.Offset + in.Limit + topKMargin
		from = `(SELECT id, lat, lng, ` + key + ` FROM catalog.listings WHERE ` + topWhere() + ` ORDER BY ` + top + ` LIMIT @k) AS m`
	default:
		cols := `id, lat, lng`
		if key != "" {
			cols += `, ` + key
		}
		from = matches(cols, q.where(in, notSuspended))
		if near != "" {
			from += ` WHERE ` + near
		}
	}
	// Planning a ParadeDB query took 7 to 13 ms each time, and its plan does
	// not depend on the words, so the connection keeps one per query text.
	return s.hitsWith(ctx, `set_config('plan_cache_mode', 'force_generic_plan', true)`,
		`SELECT id, lat, lng FROM `+from+` ORDER BY `+order+` LIMIT @limit OFFSET @offset`, q.args)
}

// direct runs a search without words on the listings table, past ParadeDB:
// one in a list of IDs reads them by key, in their order for relevance, and
// one newest first without a radius reads a btree index (migration 0123).
// ParadeDB read every match to sort them, 45 ms for a category of 7,000
// listings against 0.1 ms here; a radius keeps it, whose box finds the few
// listings near.
func (s pgSearches) direct(ctx context.Context, in domain.Search) ([]domain.Hit, error) {
	q := query{args: pgx.StrictNamedArgs{"limit": in.Limit, "offset": in.Offset}}
	if o := in.Filters.Origin; o != nil && (in.Filters.RadiusKm > 0 || in.Sort == domain.SortNearest) {
		q.args["olat"], q.args["olng"] = o.Lat, o.Lng
		if in.Filters.RadiusKm > 0 {
			q.args["radius"] = in.Filters.RadiusKm
		}
	}
	from := `catalog.listings AS l`
	var order string
	switch in.Sort { //nolint:exhaustive // relevance is the order of the IDs
	case domain.SortNewest:
		order = `l.fresh_at DESC, l.id DESC`
	case domain.SortPriceAsc:
		order = `l.price ASC, l.id`
	case domain.SortPriceDesc:
		order = `l.price DESC, l.id`
	case domain.SortNearest:
		order = distanceSQL + `, l.id`
	default:
		// Walking the IDs in order stops at the page: 0.1 ms for the first
		// page of 500, where sorting them by array_position took 4 ms.
		from = `unnest(` + q.arg(in.Filters.IDs, "uuid[]") + `) WITH ORDINALITY AS r (id, n) JOIN ` + from + ` ON l.id = r.id`
		order = `r.n`
		in.Filters.IDs = nil
	}
	rows, err := s.db.Query(ctx, `SELECT l.id, l.lat, l.lng FROM `+from+` WHERE `+q.filters(in)+
		` ORDER BY `+order+` LIMIT @limit OFFSET @offset`, q.args)
	if err != nil {
		return nil, fmt.Errorf("search directly: %w", err)
	}
	return collectHits(rows)
}

// blend runs a SortBlend search. A stream's k-th listing takes the slot
// (k-½)/weight, and the outer query orders by slot. A stream gives at most
// offset+limit listings to the first offset+limit, so each branch reads
// that many, newest first through a btree index (migration 0123). The
// branches share one binding of the filters.
func (s pgSearches) blend(ctx context.Context, in domain.Search) ([]domain.Hit, error) {
	if len(in.Phrases) > 0 {
		return nil, fmt.Errorf("sort %s takes no phrases", in.Sort)
	}
	q := query{args: pgx.StrictNamedArgs{"limit": in.Limit, "offset": in.Offset, "branch": in.Offset + in.Limit}}
	var codes []string
	weights := map[string]float64{}
	for _, b := range in.Boosts {
		if b.Kind != domain.BoostCategory {
			return nil, fmt.Errorf("sort %s takes category boosts only, not %s", in.Sort, b.Kind)
		}
		if b.Weight <= 0 {
			return nil, fmt.Errorf("sort %s takes positive weights, not %v", in.Sort, b.Weight)
		}
		if _, ok := weights[b.Code]; !ok {
			codes = append(codes, b.Code)
		}
		weights[b.Code] += b.Weight
	}
	rest := 1.0 // the listings outside weigh as much as the heaviest boost
	if len(codes) > 0 {
		rest = slices.Max(slices.Collect(maps.Values(weights)))
	}
	if o := in.Filters.Origin; o != nil && in.Filters.RadiusKm > 0 {
		q.args["olat"], q.args["olng"], q.args["radius"] = o.Lat, o.Lng, in.Filters.RadiusKm
	}
	shared := q.filters(in)
	branch := func(cond string, weight float64) string {
		return `(SELECT id, lat, lng, fresh_at, (row_number() OVER (ORDER BY fresh_at DESC, id DESC) - 0.5) / ` +
			q.arg(weight, "float8") + ` AS slot
FROM (SELECT l.id, l.lat, l.lng, l.fresh_at FROM catalog.listings AS l WHERE ` + shared + cond +
			` ORDER BY l.fresh_at DESC, l.id DESC LIMIT @branch) b)`
	}
	branches := make([]string, 0, len(codes)+1)
	for _, code := range codes {
		if in.Filters.CategoryCode != "" && in.Filters.CategoryCode != code {
			continue // the filter leaves this subcategory out
		}
		branches = append(branches, branch(` AND l.category_code = `+q.arg(code, "text"), weights[code]))
	}
	outside := ""
	if len(codes) > 0 {
		outside = ` AND l.category_code <> ALL(` + q.arg(codes, "text[]") + `)`
	}
	branches = append(branches, branch(outside, rest))
	rows, err := s.db.Query(ctx, `SELECT id, lat, lng FROM (`+strings.Join(branches, " UNION ALL ")+`) AS c
ORDER BY slot, fresh_at DESC, id DESC LIMIT @limit OFFSET @offset`, q.args)
	if err != nil {
		return nil, fmt.Errorf("search by blend: %w", err)
	}
	return collectHits(rows)
}

// collectHits reads rows of a listing's ID and point.
func collectHits(rows pgx.Rows) ([]domain.Hit, error) {
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Hit, error) {
		var h domain.Hit
		return h, row.Scan(&h.ID, &h.Point.Lat, &h.Point.Lng)
	})
	if err != nil {
		return nil, fmt.Errorf("read hits: %w", err)
	}
	return hits, nil
}

// hitsWith runs sql with Postgres settings, as set_config calls that last
// until the batch's implicit transaction ends. It plans without parallel
// workers: two of them made a search a third faster for almost twice the CPU
// (2026-12-26), and many searches run at once.
func (s pgSearches) hitsWith(ctx context.Context, settings, sql string, args pgx.StrictNamedArgs) ([]domain.Hit, error) {
	var hits []domain.Hit
	b := &pgx.Batch{}
	b.Queue(`SELECT set_config('max_parallel_workers_per_gather', '0', true), ` + settings)
	b.Queue(sql, args).Query(func(rows pgx.Rows) error {
		var err error
		hits, err = collectHits(rows)
		return err
	})
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	return hits, nil
}

func (s pgSearches) hybridSearch(ctx context.Context, in domain.Search) ([]domain.Hit, error) {
	q := query{args: pgx.StrictNamedArgs{"limit": in.Limit, "offset": in.Offset}}
	sql := q.hybrid(in, listDepth(in)) + `
SELECT l.id, l.lat, l.lng FROM fused AS f JOIN catalog.listings AS l ON l.id = f.id`
	switch in.Sort { //nolint:exhaustive // relevance is the default order
	case domain.SortNewest:
		sql += ` ORDER BY l.fresh_at DESC, l.id DESC`
	case domain.SortPriceAsc:
		sql += ` ORDER BY l.price ASC, l.id`
	case domain.SortPriceDesc:
		sql += ` ORDER BY l.price DESC, l.id`
	case domain.SortNearest:
		sql += ` ORDER BY ` + distanceSQL + `, l.id`
	default:
		sql += ` ORDER BY f.score DESC, l.id`
	}
	// The lists filter after the vector index, so its scan keeps reading
	// until a list is full.
	// The default page cost is a spinning disk's. With it a list of photos
	// compared all 110,000 vectors, 446 ms against 20 through the index
	// (2026-12-27).
	return s.hitsWith(ctx, `set_config('hnsw.iterative_scan', 'relaxed_order', true), set_config('random_page_cost', '1.1', true)`, sql+` LIMIT @limit OFFSET @offset`, q.args)
}

// Words runs text through the tokenizer the listings index gives its text
// fields, so a listing not posted yet is matched word for word as one in
// the index would be.
func (s pgSearches) Words(ctx context.Context, text string) ([]string, error) {
	var words []string
	if err := s.db.QueryRow(ctx, `SELECT coalesce((@text::text)::pdb.unicode_words::text[], '{}')`,
		pgx.StrictNamedArgs{"text": text}).Scan(&words); err != nil {
		return nil, fmt.Errorf("split words: %w", err)
	}
	return words, nil
}
