-- agent_files: a file a member attaches to a message to a console agent
-- (2026-12-03). The bytes are the private object object_key in the object
-- store. A file is its uploader's until a message names it, which sets
-- conversation_id and sent_at; it then lasts as long as the conversation.
-- The agent's file sweep deletes the object and the row of one whose
-- conversation is gone (conversation_id NULL, sent_at set) and of one no
-- message named within a day. sha256 is the bytes' digest, which the
-- runtime checks when it fetches them; content_type is told from them.
CREATE TABLE agent_files (
    id              uuid PRIMARY KEY,
    member_id       uuid NOT NULL REFERENCES console_members (id),
    conversation_id uuid REFERENCES agent_conversations (id) ON DELETE SET NULL,
    name            text NOT NULL CHECK (name <> ''), -- noqa: RF04
    content_type    text NOT NULL,
    size            bigint NOT NULL CHECK (size > 0),
    sha256          bytea NOT NULL CHECK (length(sha256) = 32),
    object_key      text NOT NULL UNIQUE,
    created_at      timestamptz NOT NULL,
    sent_at         timestamptz,
    CHECK (conversation_id IS NULL OR sent_at IS NOT NULL)
);

CREATE INDEX agent_files_conversation ON agent_files (conversation_id);
-- The sweep's: files no conversation holds.
CREATE INDEX agent_files_loose ON agent_files (created_at) WHERE conversation_id IS NULL;
