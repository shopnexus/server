-- A photo read also holds the seller's words while it runs: the note they
-- typed with the photo, in the column a video's transcript uses.
DO $$
DECLARE c text;
BEGIN
    SELECT conname INTO STRICT c FROM pg_constraint
    WHERE conrelid = 'assist.listing_reads'::regclass AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%transcript IS NULL%';
    EXECUTE format('ALTER TABLE assist.listing_reads DROP CONSTRAINT %I', c);
END $$;

ALTER TABLE assist.listing_reads ADD CONSTRAINT listing_reads_words_check CHECK (
    transcript IS NULL OR (source IN ('video', 'photo') AND status = 'reading')
) NOT VALID;
-- Small table: rows live 24 hours.
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE assist.listing_reads VALIDATE CONSTRAINT listing_reads_words_check;
