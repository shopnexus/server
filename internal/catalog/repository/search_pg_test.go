package repository_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/account/accounttest"
	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
	"github.com/shopnexus/server/internal/provider/embed/embedtest"
)

type item struct {
	title  string
	desc   string
	cat    string
	price  int64
	point  domain.Point
	age    time.Duration
	status domain.Status
	// commune is 00004, in Hà Nội, when empty.
	commune string
}

// put stores an item as a published listing of a fresh seller.
func put(t *testing.T, db *pgxpool.Pool, it item) uuid.UUID {
	t.Helper()
	status := it.status
	if status == "" {
		status = domain.StatusActive
	}
	commune := it.commune
	if commune == "" {
		commune = "00004"
	}
	at := time.Now().Add(-it.age)
	id := uuid.NewV7()
	var order uuid.UUID // a reserved listing names its order
	if status == domain.StatusReserved {
		order = uuid.NewV7()
	}
	l := domain.RestoreListing(domain.ListingState{
		ID: id, SellerID: accounttest.New(t, db), Title: it.title, Description: it.desc, Price: it.price, CategoryCode: it.cat,
		Condition: domain.ConditionUsed, AllowOffers: true, CommuneCode: commune,
		Photos: []domain.Photo{{UploadID: uuid.NewV7()}}, Status: status, ReservedFor: order, WriteID: id,
		CreatedAt: at, UpdatedAt: at, PublishedAt: &at, Lat: it.point.Lat, Lng: it.point.Lng,
	})
	if _, err := repository.NewListings(db).Insert(context.Background(), l, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSearch(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	hn := domain.Point{Lat: 21.03, Lng: 105.85}
	touring := put(t, db, item{title: "Xe đạp touring Giant", cat: "vehicles.bicycle", price: 2_500_000, point: hn, age: 24 * time.Hour})
	mtb := put(t, db, item{
		title: "Xe đạp địa hình", cat: "vehicles.bicycle", price: 1_800_000,
		point: domain.Point{Lat: 21.20, Lng: 105.85}, age: 20 * 24 * time.Hour,
	})
	lamp := put(t, db, item{title: "Đèn xe đạp", cat: "sports.other", price: 150_000, point: hn, age: time.Hour})
	put(t, db, item{title: "Xe đạp trẻ em", cat: "baby.toys", price: 900_000, point: hn, status: domain.StatusReserved})
	put(t, db, item{title: "iPhone 13", cat: "phones.iphone", price: 8_000_000, point: hn})

	ids := func(q domain.Search) []uuid.UUID {
		t.Helper()
		q.Limit = 20
		hits, err := s.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			out[i] = h.ID
		}
		return out
	}
	text := []domain.Phrase{{Text: "xe đạp", Weight: 1}}

	if got := ids(domain.Search{Phrases: text, Sort: domain.SortRelevance}); len(got) != 3 {
		t.Fatalf("only matching, active listings: %v", got)
	}
	got := ids(domain.Search{Phrases: text, Sort: domain.SortRelevance, Boosts: []domain.Boost{
		{Kind: domain.BoostCategory, Code: "vehicles.bicycle", Weight: 1.5},
		{Kind: domain.BoostCategoryRoot, Code: "sports", Weight: -1.5},
	}})
	if len(got) != 3 || got[2] != lamp {
		t.Fatalf("a demote puts the accessory last: %v", got)
	}
	got = ids(domain.Search{
		Phrases: text, Sort: domain.SortRelevance, Filters: domain.Filters{CategoryCode: "vehicles.bicycle"},
		Boosts: []domain.Boost{{Kind: domain.BoostNear, Near: hn, RadiusKm: 5, Weight: 2}},
	})
	if len(got) != 2 || got[0] != touring {
		t.Fatalf("a near ring puts the Hà Nội bike first: %v", got)
	}
	if got = ids(domain.Search{
		Phrases: text, Sort: domain.SortRelevance, Filters: domain.Filters{PriceMax: 2_000_000, CategoryRoot: "vehicles"},
	}); len(got) != 1 || got[0] != mtb {
		t.Fatalf("a narrow filter keeps its one match: %v", got)
	}
	if got = ids(domain.Search{Sort: domain.SortPriceAsc, Filters: domain.Filters{Origin: &hn, RadiusKm: 10}}); len(got) != 3 || got[0] != lamp {
		t.Fatalf("a browse by price inside 10 km: %v", got)
	}
	if got = ids(domain.Search{Sort: domain.SortNearest, Filters: domain.Filters{Origin: &hn, RadiusKm: 50, CategoryCode: "vehicles.bicycle"}}); len(got) != 2 || got[1] != mtb {
		t.Fatalf("nearest first: %v", got)
	}
	if got = ids(domain.Search{
		Sort: domain.SortRelevance, Filters: domain.Filters{CategoryRoot: "vehicles"},
		Boosts: []domain.Boost{{Kind: domain.BoostFresh, Since: time.Now().Add(-3 * 24 * time.Hour), Weight: 1}},
	}); len(got) != 2 || got[0] != touring {
		t.Fatalf("a fresh ring orders a browse: %v", got)
	}
	if got = ids(domain.Search{Phrases: []domain.Phrase{{Text: "xe đạp", Weight: 1}, {Text: "đèn", Weight: -2}}, Sort: domain.SortRelevance}); len(got) != 3 || got[2] != lamp {
		t.Fatalf("a demoted phrase puts the lamp last: %v", got)
	}
	if got = ids(domain.Search{Phrases: []domain.Phrase{{Text: "?!", Weight: 1}}, Sort: domain.SortRelevance}); len(got) != 0 {
		t.Fatalf("punctuation matches nothing: %v", got)
	}
	if got = ids(domain.Search{Phrases: []domain.Phrase{{Text: "giabt", Weight: 1}}, Sort: domain.SortRelevance}); len(got) != 1 || got[0] != touring {
		t.Fatalf("a typo in a long word matches through fuzzy: %v", got)
	}
	if got = ids(domain.Search{Phrases: []domain.Phrase{{Text: "giabt màu trắng", Weight: 1}}, Sort: domain.SortRelevance}); len(got) != 1 || got[0] != touring {
		t.Fatalf("a typo among three words still matches: %v", got)
	}
	if got = ids(domain.Search{Phrases: []domain.Phrase{{Text: "giabt màu trắng mới", Weight: 1}}, Sort: domain.SortRelevance}); len(got) != 0 {
		t.Fatalf("a phrase of four words matches as written: %v", got)
	}
}

// A browse without words reads newest first with the person's filters, and
// pages without repeats; a search in words keeps its pages too.
func TestSearchNewestBrowse(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	cat := "vehicles.bicycle"
	bikes := make([]uuid.UUID, 0, 5) // newest first
	for i := range 5 {
		bikes = append(bikes, put(t, db, item{title: "Xe đạp", cat: cat, price: int64(1_000_000 * (i + 1)), age: time.Duration(i+1) * time.Hour}))
	}
	put(t, db, item{title: "Xe đạp", cat: cat, price: 500_000, status: domain.StatusReserved})
	put(t, db, item{title: "iPhone 13", cat: "phones.iphone", price: 8_000_000})

	run := func(q domain.Search) []uuid.UUID {
		t.Helper()
		hits, err := s.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			out[i] = h.ID
		}
		return out
	}
	browse := domain.Search{Sort: domain.SortNewest, Filters: domain.Filters{CategoryCode: cat}, Limit: 20}
	if got := run(browse); !slices.Equal(got, bikes) {
		t.Fatalf("active listings of the category, newest first: %v", got)
	}
	priced := browse
	priced.Filters.PriceMin, priced.Filters.PriceMax = 2_000_000, 4_000_000
	if got := run(priced); !slices.Equal(got, bikes[1:4]) {
		t.Fatalf("the price filter: %v", got)
	}
	words := domain.Search{Phrases: []domain.Phrase{{Text: "xe đạp", Weight: 1}}, Filters: domain.Filters{CategoryCode: cat}}
	for _, q := range []domain.Search{browse, words, {Phrases: words.Phrases, Sort: domain.SortNewest}} {
		var pages []uuid.UUID
		for offset := 0; offset < 5; offset += 2 {
			q.Offset, q.Limit = offset, 2
			pages = append(pages, run(q)...)
		}
		seen := map[uuid.UUID]bool{}
		for _, id := range pages {
			seen[id] = true
		}
		if len(pages) != 5 || len(seen) != 5 {
			t.Fatalf("pages of 2 show each of 5 once: %v", pages)
		}
	}
}

// A search in a ranked list of IDs without words keeps the list's order for
// relevance, under the filters and exclusions, and sorts it otherwise.
func TestSearchInIDs(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	cat := "vehicles.bicycle"
	bikes := make([]uuid.UUID, 0, 4) // cheapest first
	for i := range 4 {
		bikes = append(bikes, put(t, db, item{title: "Xe đạp", cat: cat, price: int64(1_000_000 * (i + 1)), age: time.Duration(i+1) * time.Hour}))
	}
	reserved := put(t, db, item{title: "Xe đạp", cat: cat, price: 500_000, status: domain.StatusReserved})
	phone := put(t, db, item{title: "iPhone 13", cat: "phones.iphone", price: 8_000_000})
	ranked := []uuid.UUID{bikes[2], reserved, bikes[0], phone, bikes[3], bikes[1]}

	run := func(q domain.Search) []uuid.UUID {
		t.Helper()
		hits, err := s.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			out[i] = h.ID
		}
		return out
	}
	in := domain.Search{Filters: domain.Filters{IDs: ranked}, Sort: domain.SortRelevance, Limit: 20}
	if got, want := run(in), []uuid.UUID{bikes[2], bikes[0], phone, bikes[3], bikes[1]}; !slices.Equal(got, want) {
		t.Fatalf("the list's order, the active ones: %v, want %v", got, want)
	}
	filtered := in
	filtered.Filters.CategoryCode, filtered.Filters.PriceMax = cat, 3_000_000
	filtered.ExcludeListings = []uuid.UUID{bikes[0]}
	if got, want := run(filtered), []uuid.UUID{bikes[2], bikes[1]}; !slices.Equal(got, want) {
		t.Fatalf("the filters and exclusions: %v, want %v", got, want)
	}
	paged := filtered
	paged.Offset, paged.Limit = 1, 1
	if got := run(paged); !slices.Equal(got, []uuid.UUID{bikes[1]}) {
		t.Fatalf("the second page of 1: %v", got)
	}
	cheap := filtered
	cheap.Sort = domain.SortPriceAsc
	if got, want := run(cheap), []uuid.UUID{bikes[1], bikes[2]}; !slices.Equal(got, want) {
		t.Fatalf("cheapest first: %v, want %v", got, want)
	}
	newest := in
	newest.Sort = domain.SortNewest
	if got, want := run(newest), []uuid.UUID{phone, bikes[0], bikes[1], bikes[2], bikes[3]}; !slices.Equal(got, want) {
		t.Fatalf("newest first: %v, want %v", got, want)
	}
}

// AllWords needs every word of a phrase in the title, description or specs;
// the IDs filter and the exclusions hold in BM25 and in browsing.
// A folded phrase matches the text with diacritics folded away; the same
// words as written miss a title that has them.
func TestSearchFolded(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	bike := put(t, db, item{title: "Xe đạp đi làm Asama", cat: "vehicles.bicycle", price: 2_000_000})
	put(t, db, item{title: "Ổ cứng SSD 512GB", cat: "laptop.parts", price: 900_000, desc: "Đã dùng 2 tháng"})
	search := func(p domain.Phrase) []uuid.UUID {
		t.Helper()
		hits, err := s.Search(ctx, domain.Search{Phrases: []domain.Phrase{p}, Sort: domain.SortRelevance, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		out := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			out[i] = h.ID
		}
		return out
	}
	if got := search(domain.Phrase{Text: "dap asama", Weight: 1, Folded: true}); len(got) != 1 || got[0] != bike {
		t.Fatalf("folded: %v", got)
	}
	if got := search(domain.Phrase{Text: "dap", Weight: 1}); len(got) != 0 {
		t.Fatalf("as written, dap missed đạp: %v", got)
	}
	if got := search(domain.Phrase{Text: "xe dap di lam", Weight: 1, Folded: true, AllWords: true}); len(got) != 1 || got[0] != bike {
		t.Fatalf("every folded word: %v", got)
	}
}

func TestSearchAllWordsAndExclusions(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	hn := domain.Point{Lat: 21.03, Lng: 105.85}
	bike := put(t, db, item{title: "Xe đạp Asama", cat: "vehicles.bicycle", price: 1_500_000, point: hn})
	motor := put(t, db, item{title: "Xe máy Wave", cat: "vehicles.bicycle", price: 9_000_000, point: hn})
	split := put(t, db, item{title: "Đạp êm, còn mới", desc: "xe của con gái", cat: "vehicles.bicycle", price: 900_000, point: hn})
	byID := func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) }
	run := func(q domain.Search) []uuid.UUID {
		t.Helper()
		q.Limit = 20
		hits, err := s.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			out[i] = h.ID
		}
		slices.SortFunc(out, byID)
		return out
	}
	want := func(ids ...uuid.UUID) []uuid.UUID {
		slices.SortFunc(ids, byID)
		return ids
	}
	all := []uuid.UUID{bike, motor, split}
	words := domain.Search{Filters: domain.Filters{IDs: all}, Phrases: []domain.Phrase{{Text: "xe đạp", Weight: 1, AllWords: true}}}
	if got := run(words); !slices.Equal(got, want(bike, split)) {
		t.Fatalf("all words: %v", got)
	}
	ranked := domain.Search{Filters: domain.Filters{IDs: all}, Phrases: []domain.Phrase{{Text: "xe đạp", Weight: 1}}}
	if got := run(ranked); !slices.Contains(got, motor) {
		t.Fatalf("a ranked phrase matches any word: %v", got)
	}
	empty := domain.Search{Filters: domain.Filters{IDs: all}, Phrases: []domain.Phrase{{Text: "- / ...", Weight: 1, AllWords: true}}}
	if got := run(empty); len(got) != 0 {
		t.Fatalf("a phrase of no word matches nothing: %v", got)
	}
	if got := run(domain.Search{Filters: domain.Filters{IDs: []uuid.UUID{bike}}, Sort: domain.SortNewest}); !slices.Equal(got, []uuid.UUID{bike}) {
		t.Fatalf("ids: %v", got)
	}
	ex := domain.Search{Filters: domain.Filters{IDs: all}, Sort: domain.SortNewest, ExcludeListings: []uuid.UUID{bike}}
	if got := run(ex); !slices.Equal(got, want(motor, split)) {
		t.Fatalf("exclude listings: %v", got)
	}
	var seller uuid.UUID
	if err := db.QueryRow(ctx, `SELECT seller_id FROM catalog.listings WHERE id = $1`, motor).Scan(&seller); err != nil {
		t.Fatal(err)
	}
	ex = domain.Search{Filters: domain.Filters{IDs: all}, Phrases: []domain.Phrase{{Text: "xe", Weight: 1}}, ExcludeSellers: []uuid.UUID{seller}}
	if got := run(ex); slices.Contains(got, motor) || len(got) != 2 {
		t.Fatalf("exclude sellers: %v", got)
	}
}

// SortBlend interleaves each boosted subcategory and the rest, newest first
// in each, by weight; the rest weighs as much as the heaviest boost, and a
// tie goes to the newer. Without boosts it is the newest order. Filters
// hold, and any page matches the full order.
func TestSearchBlend(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	hn := domain.Point{Lat: 21.03, Lng: 105.85}
	toyOld := put(t, db, item{title: "Ngựa gỗ", cat: "baby.toys", price: 300_000, point: hn, age: 3 * time.Hour})
	toyNew := put(t, db, item{title: "Xếp hình", cat: "baby.toys", price: 200_000, point: hn, age: time.Hour})
	gym := put(t, db, item{title: "Tạ tay", cat: "sports.gym", price: 400_000, point: hn, age: 30 * time.Minute})
	phoneOld := put(t, db, item{title: "iPhone 12", cat: "phones.iphone", price: 7_000_000, point: hn, age: 2 * time.Hour})
	phoneNew := put(t, db, item{title: "iPhone 13", cat: "phones.iphone", price: 9_000_000, point: hn, age: 10 * time.Minute})
	hidden := put(t, db, item{title: "Búp bê", cat: "baby.toys", price: 100_000, point: hn, age: 5 * time.Minute})
	put(t, db, item{title: "Xe đẩy đồ chơi", cat: "baby.toys", price: 500_000, point: hn, status: domain.StatusReserved})
	run := func(q domain.Search) []uuid.UUID {
		t.Helper()
		q.Limit = 20
		hits, err := s.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			out[i] = h.ID
		}
		return out
	}
	boosts := []domain.Boost{
		{Kind: domain.BoostCategory, Code: "baby.toys", Weight: 2},
		{Kind: domain.BoostCategory, Code: "sports.gym", Weight: 1},
	}
	got := run(domain.Search{Sort: domain.SortBlend, Boosts: boosts, ExcludeListings: []uuid.UUID{hidden}})
	// Toys and the rest weigh 2 (slots ¼, ¾), gym 1 (slot ½).
	if want := []uuid.UUID{phoneNew, toyNew, gym, phoneOld, toyOld}; !slices.Equal(got, want) {
		t.Fatalf("blend: %v, want %v", got, want)
	}
	newest := run(domain.Search{Sort: domain.SortNewest})
	if got = run(domain.Search{Sort: domain.SortBlend}); !slices.Equal(got, newest) || len(got) != 6 {
		t.Fatalf("no boosts: %v, newest %v", got, newest)
	}
	// Each branch reads offset+limit listings, so every page of the order
	// is the page of the full sort.
	full := []uuid.UUID{phoneNew, toyNew, gym, phoneOld, toyOld}
	for offset := range full {
		for limit := 1; offset+limit <= len(full); limit++ {
			hits, err := s.Search(ctx, domain.Search{
				Sort: domain.SortBlend, Boosts: boosts, ExcludeListings: []uuid.UUID{hidden}, Offset: offset, Limit: limit,
			})
			if err != nil {
				t.Fatal(err)
			}
			page := make([]uuid.UUID, len(hits))
			for i, h := range hits {
				page[i] = h.ID
			}
			if want := full[offset : offset+limit]; !slices.Equal(page, want) {
				t.Fatalf("offset %d limit %d: %v, want %v", offset, limit, page, want)
			}
		}
	}
	if got = run(domain.Search{Sort: domain.SortBlend, Boosts: boosts, Filters: domain.Filters{CategoryRoot: "phones"}}); !slices.Equal(got, []uuid.UUID{phoneNew, phoneOld}) {
		t.Fatalf("a root filter: %v", got)
	}
	if got = run(domain.Search{Sort: domain.SortBlend, Boosts: boosts, Filters: domain.Filters{CategoryCode: "sports.gym"}}); !slices.Equal(got, []uuid.UUID{gym}) {
		t.Fatalf("a subcategory filter: %v", got)
	}
	if _, err := s.Search(ctx, domain.Search{
		Sort: domain.SortBlend, Limit: 20, Boosts: []domain.Boost{{Kind: domain.BoostFresh, Since: time.Now(), Weight: 1}},
	}); err == nil {
		t.Fatal("a fresh boost was taken")
	}
	if _, err := s.Search(ctx, domain.Search{
		Sort: domain.SortBlend, Limit: 20, Boosts: []domain.Boost{{Kind: domain.BoostCategory, Code: "baby.toys"}},
	}); err == nil {
		t.Fatal("a zero weight was taken")
	}
	if _, err := s.Search(ctx, domain.Search{
		Sort: domain.SortBlend, Limit: 20, Phrases: []domain.Phrase{{Text: "iphone", Weight: 1}},
	}); err == nil {
		t.Fatal("a phrase was taken")
	}
}

// A province keeps the listings of its communes in every kind of search.
func TestSearchProvince(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	hn, hcm := domain.Point{Lat: 21.03, Lng: 105.85}, domain.Point{Lat: 10.97, Lng: 106.66}
	bikeHN := put(t, db, item{title: "Xe đạp Asama", cat: "vehicles.bicycle", price: 1_500_000, point: hn, age: time.Hour})
	phoneHN := put(t, db, item{title: "iPhone 12", cat: "phones.iphone", price: 7_000_000, point: hn, age: 2 * time.Hour})
	bikeHCM := put(t, db, item{title: "Xe đạp Giant", cat: "vehicles.bicycle", price: 2_500_000, point: hcm, commune: "25747"})
	run := func(q domain.Search) []uuid.UUID {
		t.Helper()
		q.Limit = 20
		hits, err := s.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			out[i] = h.ID
		}
		return out
	}
	hanoi := domain.Filters{Province: "01"}
	if got := run(domain.Search{Filters: hanoi, Sort: domain.SortNewest}); !slices.Equal(got, []uuid.UUID{bikeHN, phoneHN}) {
		t.Fatalf("browse: %v", got)
	}
	text := []domain.Phrase{{Text: "xe đạp", Weight: 1}}
	if got := run(domain.Search{Filters: domain.Filters{Province: "79"}, Phrases: text, Sort: domain.SortRelevance}); !slices.Equal(got, []uuid.UUID{bikeHCM}) {
		t.Fatalf("phrases: %v", got)
	}
	if got := run(domain.Search{Filters: domain.Filters{Province: "01", CategoryRoot: "vehicles"}, Phrases: text}); !slices.Equal(got, []uuid.UUID{bikeHN}) {
		t.Fatalf("with a root: %v", got)
	}
	boosts := []domain.Boost{{Kind: domain.BoostCategory, Code: "phones.iphone", Weight: 1}}
	if got := run(domain.Search{Filters: hanoi, Sort: domain.SortBlend, Boosts: boosts}); !slices.Equal(got, []uuid.UUID{bikeHN, phoneHN}) {
		t.Fatalf("blend: %v", got)
	}
	if got := run(domain.Search{Filters: domain.Filters{Province: "31"}, Sort: domain.SortNewest}); len(got) != 0 {
		t.Fatalf("a province with none: %v", got)
	}
	const td = domain.TextDims
	vs := repository.NewVectors(db)
	for _, id := range []uuid.UUID{bikeHN, bikeHCM} {
		if err := vs.PutText(ctx, id, "t", []byte{1}, embedtest.Axis(td, 0)); err != nil {
			t.Fatal(err)
		}
	}
	hybrid := domain.Search{
		Filters: domain.Filters{Province: "79"}, Phrases: text, Vectors: vecs(embedtest.Axis(td, 0), nil),
		Weights: domain.Weights{BM25: 1, Text: 1}, Sort: domain.SortRelevance,
	}
	if got := run(hybrid); !slices.Equal(got, []uuid.UUID{bikeHCM}) {
		t.Fatalf("hybrid: %v", got)
	}
}

// A radius keeps the listings within it, the corners of its box left out,
// whichever sort reads every match.
func TestSearchRadiusLeavesOutTheBoxCorners(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSearches(db)
	origin := domain.Point{Lat: 21.03, Lng: 105.85}
	bike := func(price int64, dLat, dLng float64) uuid.UUID {
		t.Helper()
		return put(t, db, item{title: "Xe đạp", cat: "vehicles.bicycle", price: price, point: domain.Point{Lat: origin.Lat + dLat, Lng: origin.Lng + dLng}})
	}
	near := bike(3_000_000, 0.01, 0) // about 1 km
	mid := bike(1_000_000, 0.045, 0) // about 5 km
	bike(500_000, 0.08, 0.085)       // about 12.5 km, in the 10 km box's corner
	text := []domain.Phrase{{Text: "xe đạp", Weight: 1}}
	for sort, want := range map[domain.SortOrder][]uuid.UUID{
		domain.SortNearest:  {near, mid},
		domain.SortPriceAsc: {mid, near},
	} {
		hits, err := s.Search(ctx, domain.Search{
			Phrases: text, Sort: sort, Limit: 20, Filters: domain.Filters{Origin: &origin, RadiusKm: 10},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := make([]uuid.UUID, len(hits))
		for i, h := range hits {
			got[i] = h.ID
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", sort, got, want)
		}
	}
}

// A search in words leaves out a suspended seller's listings in every
// order, also when the connection reuses a plan made before the suspension.
//
// BR-MOD-02.
func TestSearchWordsLeaveOutSuspendedSellers(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	kept := put(t, db, item{title: "Bàn phím cơ Keychron", cat: "laptop.other", price: 900_000})
	gone := put(t, db, item{title: "Bàn phím cơ Akko", cat: "laptop.other", price: 800_000})
	s := repository.NewSearches(db)
	orders := []domain.SortOrder{domain.SortRelevance, domain.SortNewest, domain.SortPriceAsc, domain.SortPriceDesc, domain.SortNearest}
	check := func(want ...uuid.UUID) {
		t.Helper()
		for _, sort := range orders {
			hits, err := s.Search(ctx, domain.Search{
				Phrases: []domain.Phrase{{Text: "bàn phím", Weight: 1}}, Sort: sort, Limit: 20,
				Filters: domain.Filters{Origin: &domain.Point{}},
			})
			if err != nil {
				t.Fatal(err)
			}
			got := make([]uuid.UUID, 0, len(hits))
			for _, h := range hits {
				got = append(got, h.ID)
			}
			slices.SortFunc(got, uuid.UUID.Compare)
			slices.SortFunc(want, uuid.UUID.Compare)
			if !slices.Equal(got, want) {
				t.Errorf("%s: got %v, want %v", sort, got, want)
			}
		}
	}
	check(kept, gone)
	if _, err := db.Exec(ctx, `UPDATE account.accounts SET status = 'suspended'
WHERE id = (SELECT seller_id FROM catalog.listings WHERE id = $1)`, gone); err != nil {
		t.Fatal(err)
	}
	check(kept)
}

func weights(v domain.Vectors) domain.Weights {
	if v.Text == nil {
		return domain.Weights{}
	}
	return domain.Weights{BM25: 1, Text: 1}
}

// A sort other than relevance orders the listings that match about as well
// as the best one, not every listing with one of the words.
func TestSearchSortsCloseMatches(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewSearches(db)
	hn := domain.Point{Lat: 21.03, Lng: 105.85}
	dear := put(t, db, item{title: "Balo nam vải canvas", cat: "fashion.bags", price: 300_000, point: hn, age: time.Hour})
	cheap := put(t, db, item{title: "Balo nam canvas", cat: "fashion.bags", price: 200_000, point: hn, age: 2 * time.Hour})
	put(t, db, item{title: "Bút dạ quang nam châm", cat: "books.stationery", price: 10_000, point: hn})
	for sort, want := range map[domain.SortOrder][]uuid.UUID{
		domain.SortPriceAsc: {cheap, dear}, domain.SortPriceDesc: {dear, cheap}, domain.SortNewest: {dear, cheap},
	} {
		for name, vec := range map[string]domain.Vectors{"words": {}, "with a vector": {Text: embedtest.Axis(1024, 0), TextVersion: "none"}} {
			hits, err := s.Search(context.Background(), domain.Search{
				Phrases: []domain.Phrase{{Text: "balo nam vai canvas", Weight: 1, Folded: true}}, Sort: sort, Limit: 10,
				Vectors: vec, Weights: weights(vec), Filters: domain.Filters{Origin: &hn, RadiusKm: 5},
			})
			if err != nil {
				t.Fatal(err)
			}
			got := make([]uuid.UUID, len(hits))
			for i, h := range hits {
				got[i] = h.ID
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, %s: %v, want %v", sort, name, got, want)
			}
		}
	}
}
