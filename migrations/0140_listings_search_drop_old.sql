-- migrate: no-transaction
-- Catalog: the BM25 index without the commune, which 0139 replaced.
DROP INDEX CONCURRENTLY IF EXISTS catalog.listings_search;
