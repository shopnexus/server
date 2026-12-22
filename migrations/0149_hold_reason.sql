-- Why a console member holds a listing, which its seller sees: set with
-- held_at and cleared with it. Holds from before have none.
ALTER TABLE catalog.listings ADD COLUMN held_reason text
CHECK (held_reason IN ('banned', 'fake', 'scam', 'spam', 'other'));
ALTER TABLE catalog.listings ADD COLUMN held_note text;
