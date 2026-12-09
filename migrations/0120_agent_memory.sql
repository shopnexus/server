-- agent_memory_notes: what the console agent keeps about a staff member
-- between conversations (2026-12-09). Every console agent with memory on
-- reads the member's kept notes and changes them through den's memory
-- tool. id is the server's, short so the model copies it; a forgotten
-- note keeps its row for an undo until the agent's sweep deletes it.
CREATE TABLE agent_memory_notes (
    member_id  uuid NOT NULL REFERENCES console_members (id) ON DELETE CASCADE,
    id         text NOT NULL CHECK (id ~ '^[A-Za-z0-9_-]{1,16}$'),
    body       text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 200 AND body !~ '[\r\n]'),
    created_at timestamptz NOT NULL,
    deleted_at timestamptz,
    PRIMARY KEY (member_id, id)
);

CREATE INDEX agent_memory_notes_deleted_at ON agent_memory_notes (deleted_at) WHERE deleted_at IS NOT NULL;

-- The Console assistant keeps notes from the start.
UPDATE ai_agents SET runtime = runtime || '{"memory": true}'
WHERE id = '0193e000-0000-7000-8000-00000000a101';
