-- Where a chat's bank accounts, phone numbers and suspicious links were
-- seen, so one that a scammer used is known when another account sends it.
-- mark_hash is an HMAC under a key of the server's: the value itself is never kept.
CREATE TABLE trust.scam_marks (
    mark_hash       bytea NOT NULL CHECK (octet_length(mark_hash) = 32),
    account_id      uuid NOT NULL REFERENCES account.accounts (id),
    conversation_id uuid NOT NULL REFERENCES chat.conversations (id),
    kind            text NOT NULL CHECK (kind IN ('bank', 'phone', 'link')),
    seen_at         timestamptz NOT NULL,
    PRIMARY KEY (mark_hash, account_id, conversation_id)
);
CREATE INDEX scam_marks_account ON trust.scam_marks (account_id);
CREATE INDEX scam_marks_conversation ON trust.scam_marks (conversation_id);
-- Saving a mark deletes the ones past retention, oldest first.
CREATE INDEX scam_marks_seen ON trust.scam_marks (seen_at);
