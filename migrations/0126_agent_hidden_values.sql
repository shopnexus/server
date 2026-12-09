-- agent_hidden_values: a customer's personal value the guard hid from a
-- conversation's agent (2026-12-09), such as a phone number. The agent
-- reads its name, PHONE_1, and a member who may open the conversation may
-- reveal it. digest, a keyed hash of the value, finds it when it shows
-- again, so it keeps its name; value is sealed as a secret's is. The sweep
-- erases both once the value is unseen for 90 days, keeping the row so no
-- other value takes its name.
CREATE TABLE agent_hidden_values (
    conversation_id uuid NOT NULL REFERENCES agent_conversations (id) ON DELETE CASCADE,
    name            text NOT NULL -- noqa: RF04
    CHECK (name ~ '^(PHONE|EMAIL|BANK_ACCOUNT|ID_CARD|ADDRESS)_[1-9][0-9]{0,8}$'),
    kind            text NOT NULL CHECK (kind IN ('phone', 'email', 'bank_account', 'id_card', 'address')),
    digest          bytea,
    value           bytea, -- noqa: RF04
    created_at      timestamptz NOT NULL,
    seen_at         timestamptz NOT NULL,
    PRIMARY KEY (conversation_id, name),
    CHECK ((digest IS NULL) = (value IS NULL))
);

-- digest first, so an erased account's values are found in every
-- conversation.
CREATE UNIQUE INDEX agent_hidden_values_digest ON agent_hidden_values (digest, conversation_id);
CREATE INDEX agent_hidden_values_created ON agent_hidden_values (created_at);
CREATE INDEX agent_hidden_values_seen ON agent_hidden_values (seen_at) WHERE value IS NOT NULL;

-- agent_guardrails is one row: what the guard does to what the console
-- agent reads. No row is the defaults: personal data hidden.
CREATE TABLE agent_guardrails (
    singleton          boolean PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    hide_personal_data boolean NOT NULL,
    updated_by         uuid NOT NULL REFERENCES console_members (id),
    updated_at         timestamptz NOT NULL
);

CREATE INDEX agent_guardrails_updated_by ON agent_guardrails (updated_by);

-- A member revealing a hidden value is a read of personal data, of the
-- conversation's subject, or of the conversation when it has none.
ALTER TABLE console_agent_reads DROP CONSTRAINT console_agent_reads_subject_kind_check;
ALTER TABLE console_agent_reads ADD CONSTRAINT console_agent_reads_subject_kind_check
CHECK (subject_kind IN ('ticket', 'account', 'report_case', 'conversation'));
