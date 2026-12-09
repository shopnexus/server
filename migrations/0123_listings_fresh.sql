-- Dành cho bạn's streams, newest first: every listing on sale and one
-- subcategory's. ParadeDB's top-K is slow with the ID as a tie-break.
CREATE INDEX listings_fresh ON listings (status, fresh_at DESC, id DESC);
CREATE INDEX listings_category_fresh ON listings (category_code, status, fresh_at DESC, id DESC);
