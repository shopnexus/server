-- migrate: no-transaction
-- Catalog: moves the rows still in the buffer 0154 turned off into the index.
VACUUM catalog.listings;
