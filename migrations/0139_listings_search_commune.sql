-- Catalog: the index of 0108 with the commune, so a province filter runs
-- inside the BM25 scan as the province's communes, not after it.
DROP INDEX catalog.listings_search;
CREATE INDEX listings_search ON catalog.listings USING paradedb (
    id, title, description, specs_text,
    (title::pdb.unicode_words('alias=title_folded', 'ascii_folding=true')),
    (description::pdb.unicode_words('alias=description_folded', 'ascii_folding=true')),
    (specs_text::pdb.unicode_words('alias=specs_folded', 'ascii_folding=true')),
    (category_code::pdb.literal), (category_root::pdb.literal), price, (condition::pdb.literal),
    allow_offers, (status::pdb.literal), published_at, fresh_at, lat, lng, (commune_code::pdb.literal)
);
