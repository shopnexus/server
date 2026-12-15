-- Catalog: a listing's similar listings, most similar first, as its last
-- ranking found them. basis fingerprints what the ranking read of the
-- source; a row whose basis moved or that is older than the TTL is ranked
-- again. The table is unlogged: a crash empties it and views rank again.
CREATE UNLOGGED TABLE catalog.similar_listings (
    listing_id  uuid PRIMARY KEY REFERENCES catalog.listings (id) ON DELETE CASCADE,
    ranked      uuid[] NOT NULL,
    basis       bytea NOT NULL,
    computed_at timestamptz NOT NULL
);

CREATE INDEX similar_listings_computed ON catalog.similar_listings (computed_at);
