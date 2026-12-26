-- Catalog: new listings go straight into the search index. ParadeDB kept up
-- to 1000 of them in a buffer that every search indexed again: 8 ms at 138
-- rows, 47 ms at 938.
ALTER INDEX catalog.listings_bm25 SET (mutable_segment_rows = 0);
