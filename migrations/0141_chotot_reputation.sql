-- Chợ Tốt reputation (2026-12-21): the linked profile's rating on Chợ Tốt,
-- read at linking and on each hourly check, shown to buyers as Chợ Tốt's
-- while show_reputation is on. Unlinking deletes the row and with it these.
ALTER TABLE chotot.links
ADD COLUMN show_reputation boolean NOT NULL DEFAULT true,
ADD COLUMN chotot_joined_at timestamptz,
ADD COLUMN rating numeric(2, 1),
ADD COLUMN rating_count integer,
ADD COLUMN sold integer,
ADD COLUMN reputation_at timestamptz;

ALTER TABLE chotot.links
ADD CONSTRAINT links_rating CHECK (rating BETWEEN 0 AND 5) NOT VALID,
ADD CONSTRAINT links_rating_count CHECK (rating_count >= 0) NOT VALID,
ADD CONSTRAINT links_sold CHECK (sold >= 0) NOT VALID,
ADD CONSTRAINT links_reputation_whole CHECK (
    (rating IS null) = (rating_count IS null) AND (rating IS null) = (reputation_at IS null)
) NOT VALID;
