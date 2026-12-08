-- agent_workspaces: the saved workspaces of the console agent's
-- conversations (2026-12-08), which the server now keeps instead of the
-- agent runtime. A turn starts from its conversation's newest version and
-- saves as a new one, the private object object_key in the object store,
-- whose URLs the server signs for the runtime. The newest two versions of a
-- conversation are kept. The agent's workspace sweep deletes the object and
-- the row of a version whose conversation is gone (conversation_id NULL) and
-- of every version of a conversation idle for WorkspaceKeptFor.
CREATE TABLE agent_workspaces (
    version         uuid PRIMARY KEY, -- noqa: RF04
    conversation_id uuid REFERENCES agent_conversations (id) ON DELETE SET NULL,
    object_key      text NOT NULL UNIQUE,
    bytes           bigint NOT NULL CHECK (bytes >= 0),
    saved_at        timestamptz NOT NULL
);

CREATE INDEX agent_workspaces_conversation ON agent_workspaces (conversation_id, saved_at DESC);
-- The sweep's: versions no conversation holds.
CREATE INDEX agent_workspaces_loose ON agent_workspaces (saved_at) WHERE conversation_id IS NULL;

-- agent_approvals.call_id and call_input: the tool call a change came from,
-- so its decision reaches the agent as that call's outcome. Rows from before
-- have neither, and their decision names the request instead.
ALTER TABLE agent_approvals ADD COLUMN call_id text, ADD COLUMN call_input jsonb;
