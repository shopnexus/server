-- agent_connectors: the org's remote MCP servers, whose tools console agents
-- call as `<source_name> <tool>`. The token is sealed, a short one with no
-- hint; tools and skipped are the server's tools as last listed:
-- [{name, summary, read_only}] and [{name, why}].
CREATE TABLE agent_connectors (
    id             uuid PRIMARY KEY,
    display_name   text NOT NULL CHECK (display_name <> '' AND char_length(display_name) <= 80),
    source_name    text NOT NULL UNIQUE CHECK (source_name ~ '^[a-z][a-z0-9_.-]{0,63}$'),
    url            text NOT NULL CHECK (url ~ '^https://'),
    transport      text NOT NULL CHECK (transport IN ('http', 'sse')),
    token_sealed   bytea,
    token_hint     text NOT NULL,
    header_name    text NOT NULL CHECK (header_name ~ '^[A-Za-z0-9-]*$'),
    tools          jsonb NOT NULL CHECK (jsonb_typeof(tools) = 'array'),
    skipped        jsonb NOT NULL CHECK (jsonb_typeof(skipped) = 'array'),
    tools_off      text[] NOT NULL,
    connect_status text NOT NULL CHECK (connect_status IN ('connected', 'failed')),
    connect_error  text NOT NULL,
    checked_at     timestamptz NOT NULL,
    created_by     uuid NOT NULL REFERENCES console_members (id),
    created_at     timestamptz NOT NULL,
    updated_by     uuid REFERENCES console_members (id),
    updated_at     timestamptz NOT NULL,
    write_id       uuid NOT NULL,
    CHECK (token_sealed IS NOT NULL OR token_hint = ''),
    CHECK ((connect_status = 'failed') = (connect_error <> ''))
);

CREATE INDEX agent_connectors_created_by ON agent_connectors (created_by);
CREATE INDEX agent_connectors_updated_by ON agent_connectors (updated_by);

-- ai_agent_connectors: the connectors a console agent has on.
CREATE TABLE ai_agent_connectors (
    agent_id     uuid NOT NULL REFERENCES ai_agents (id) ON DELETE CASCADE,
    connector_id uuid NOT NULL REFERENCES agent_connectors (id) ON DELETE CASCADE,
    PRIMARY KEY (agent_id, connector_id)
);

CREATE INDEX ai_agent_connectors_connector ON ai_agent_connectors (connector_id);

-- A call of a connector's tool waiting for a member (kind mcp): call_source
-- is the connector's source, kept once it is removed; result_attachments the
-- files the approved call returned, [{name, key, digest}].
ALTER TABLE agent_approvals
ADD COLUMN kind text NOT NULL DEFAULT 'api' CHECK (kind IN ('api', 'mcp')),
ADD COLUMN connector_id uuid REFERENCES agent_connectors (id) ON DELETE SET NULL,
ADD COLUMN call_source text,
ADD COLUMN result_attachments jsonb CHECK (jsonb_typeof(result_attachments) = 'array');

ALTER TABLE agent_approvals
ADD CONSTRAINT agent_approvals_mcp_call CHECK (
    kind <> 'mcp' OR (call_id IS NOT NULL AND call_input IS NOT NULL AND call_source IS NOT NULL)
) NOT VALID;

CREATE INDEX agent_approvals_connector ON agent_approvals (connector_id);

ALTER TABLE console_actions DROP CONSTRAINT console_actions_target_kind_check;
ALTER TABLE console_actions ADD CONSTRAINT console_actions_target_kind_check
CHECK (
    target_kind IN (
        'account', 'member', 'ticket', 'listing', 'ai_provider', 'ai_model', 'ai_agent', 'ai_settings', 'ai_skill',
        'ai_connector', 'dashboard', 'feedback'
    )
);
