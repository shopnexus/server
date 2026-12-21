-- Once no process of the release before runs: what its code left that
-- binding offers rule out goes. No moves are written for it.

-- An agreement without an open order negotiates again.
UPDATE deal.deals d
SET status = 'negotiating', agreed_price = NULL, agreed_at = NULL
WHERE
    d.status = 'agreed'
    AND NOT EXISTS (
        SELECT 1 FROM deal.orders AS o
        WHERE o.deal_id = d.id AND o.status IN ('pending', 'shipped')
    );

-- An open price made before 0142 has no expiry timer, and a buyer's offer
-- without an address cannot be accepted: both are dropped.
UPDATE deal.deals
SET
    open_by = NULL, open_amount = NULL, open_at = NULL, open_recipient_name = NULL, open_recipient_phone = NULL,
    open_recipient_street = NULL, open_recipient_commune = NULL, open_recipient_kind = NULL
WHERE
    open_by IS NOT NULL
    AND (
        open_at < (
            SELECT m.applied_at FROM public.schema_migrations AS m
            WHERE m.version = 142
        )
        OR (open_by = 'buyer' AND open_recipient_commune IS NULL)
    );

-- The release before left copies behind where it cleared or replaced the
-- buyer's offer.
UPDATE deal.deals
SET
    open_recipient_name = NULL, open_recipient_phone = NULL, open_recipient_street = NULL,
    open_recipient_commune = NULL, open_recipient_kind = NULL
WHERE open_recipient_commune IS NOT NULL AND open_by IS DISTINCT FROM 'buyer';

-- The copy is whole, and only on a buyer's open price.
ALTER TABLE deal.deals ADD CONSTRAINT deals_open_recipient_check CHECK (
    (open_recipient_commune IS NULL OR open_by = 'buyer')
    AND (open_recipient_name IS NULL) = (open_recipient_commune IS NULL)
    AND (open_recipient_phone IS NULL) = (open_recipient_commune IS NULL)
    AND (open_recipient_street IS NULL) = (open_recipient_commune IS NULL)
    AND (open_recipient_kind IS NULL) = (open_recipient_commune IS NULL)
    AND open_recipient_kind IN ('home', 'work', 'other')
) NOT VALID;
-- One scan of deal.deals, after the cleanup above.
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE deal.deals VALIDATE CONSTRAINT deals_open_recipient_check;
