-- Binding offers: a buyer's offer carries a copy of one of the buyer's
-- addresses, and the seller's accept opens the order to it. The copy is
-- kept only while the offer is open. An open price expires with a system
-- move, offer_expired. The release before still saves deals without the
-- copy's columns, so their check waits for the contract.
ALTER TABLE deal.deals
ADD COLUMN open_recipient_name text,
ADD COLUMN open_recipient_phone text,
ADD COLUMN open_recipient_street text,
ADD COLUMN open_recipient_commune text,
ADD COLUMN open_recipient_kind text;

-- The kinds widen, so the release before still writes only kinds it knows.
-- squawk-ignore ban-drop-constraint
ALTER TABLE deal.moves DROP CONSTRAINT deal_moves_kind_check;
ALTER TABLE deal.moves ADD CONSTRAINT deal_moves_kind_check CHECK (kind IN (
    'offer', 'counter', 'accept', 'decline', 'withdraw', 'cancel', 'price_changed', 'offers_closed',
    'listing_closed', 'offer_expired', 'cod_requested', 'shipped', 'shipment_updated', 'completed', 'failed',
    'order_cancelled'
)) NOT VALID;
