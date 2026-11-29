-- A quick account is a dev stack's one-tap trial account: erased 30 days
-- after sign-up, and refused the operations that cost money.
ALTER TABLE accounts ADD COLUMN quick boolean NOT NULL DEFAULT false;
