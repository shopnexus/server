-- migrate: no-transaction
-- Every search leaves out the listings of account.suspended_accounts, a
-- handful of accounts it read the whole table to find.
CREATE INDEX CONCURRENTLY IF NOT EXISTS accounts_suspended
ON account.accounts (id, suspended_until) WHERE status = 'suspended';
