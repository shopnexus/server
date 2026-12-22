-- The accounts whose suspension is in force now, for other modules: a
-- suspended seller's active listings show as hidden to everyone else.
CREATE VIEW account.suspended_accounts AS SELECT id
FROM account.accounts
WHERE status = 'suspended' AND (suspended_until IS NULL OR suspended_until > now());
