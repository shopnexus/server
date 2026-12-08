-- agent_conversation_secrets: a secret a member gives a conversation's agent,
-- such as an API key (2026-12-08). The runtime sets it as an environment
-- variable of the turn's sandbox and hides its value from what the model
-- reads; the model and the history see only its name. value is sealed with
-- the server's agent secrets key, bound to the conversation and the name.
-- It lasts as long as the conversation, or until a member removes it.
CREATE TABLE agent_conversation_secrets (
    conversation_id uuid NOT NULL REFERENCES agent_conversations (id) ON DELETE CASCADE,
    name            text NOT NULL CHECK (name ~ '^[A-Z_][A-Z0-9_]*$' AND length(name) <= 64), -- noqa: RF04
    value           bytea NOT NULL, -- noqa: RF04
    created_by      uuid NOT NULL REFERENCES console_members (id),
    created_at      timestamptz NOT NULL,
    PRIMARY KEY (conversation_id, name)
);

CREATE INDEX agent_conversation_secrets_created_by ON agent_conversation_secrets (created_by);
