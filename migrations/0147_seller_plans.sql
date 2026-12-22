-- Seller plans (UC-LST-05): a seller pays once for a month of Plus or
-- Cửa hàng, renewed by paying again, and spends its boosts on listings.
-- squawk-ignore ban-drop-constraint
ALTER TABLE payment.payments DROP CONSTRAINT payments_product_check;
ALTER TABLE payment.payments ADD CONSTRAINT payments_product_check
CHECK (product IN ('boost', 'plan')) NOT VALID;
-- Small table: one row per purchase.
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE payment.payments VALIDATE CONSTRAINT payments_product_check;

-- One paid month of a plan. Its boosts are spent while it runs.
CREATE TABLE boost.plan_terms (
    id          uuid PRIMARY KEY,
    seller_id   uuid NOT NULL REFERENCES account.accounts (id),
    request_key uuid NOT NULL,
    plan_code   text NOT NULL CHECK (plan_code <> ''),
    run_days    int NOT NULL CHECK (run_days > 0),
    price       bigint NOT NULL CHECK (price > 0),
    boosts      int NOT NULL CHECK (boosts >= 0),
    boosts_used int NOT NULL DEFAULT 0,
    status      text NOT NULL CHECK (status IN ('awaiting_payment', 'active', 'failed', 'expired')),
    payment_id  uuid NOT NULL REFERENCES payment.payments (id),
    created_at  timestamptz NOT NULL,
    starts_at   timestamptz,
    ends_at     timestamptz,
    closed_at   timestamptz,
    write_id    uuid NOT NULL,
    UNIQUE (seller_id, request_key),
    UNIQUE (payment_id),
    CHECK (boosts_used BETWEEN 0 AND boosts),
    CHECK ((status = 'active') = (starts_at IS NOT NULL)),
    CHECK ((starts_at IS NULL) = (ends_at IS NULL))
);
-- One purchase awaiting payment per seller.
CREATE UNIQUE INDEX plan_terms_awaiting ON boost.plan_terms (seller_id) WHERE status = 'awaiting_payment';
CREATE INDEX plan_terms_seller ON boost.plan_terms (seller_id, ends_at);

-- A boost paid with one of a plan's boosts has no payment and costs nothing.
-- The release before writes a payment on every boost.
-- squawk-ignore ban-drop-not-null
ALTER TABLE boost.boosts ALTER COLUMN payment_id DROP NOT NULL;
ALTER TABLE boost.boosts ADD COLUMN plan_term_id uuid;
ALTER TABLE boost.boosts ADD CONSTRAINT boosts_plan_term_fkey
FOREIGN KEY (plan_term_id) REFERENCES boost.plan_terms (id) NOT VALID;
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE boost.boosts VALIDATE CONSTRAINT boosts_plan_term_fkey;
-- squawk-ignore ban-drop-constraint
ALTER TABLE boost.boosts DROP CONSTRAINT boosts_price_check;
ALTER TABLE boost.boosts ADD CONSTRAINT boosts_price_check CHECK (price >= 0) NOT VALID;
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE boost.boosts VALIDATE CONSTRAINT boosts_price_check;
ALTER TABLE boost.boosts ADD CONSTRAINT boosts_paid_once
CHECK ((payment_id IS NULL) <> (plan_term_id IS NULL)) NOT VALID;
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE boost.boosts VALIDATE CONSTRAINT boosts_paid_once;
