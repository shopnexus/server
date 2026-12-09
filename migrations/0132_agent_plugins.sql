-- agent_plugin_marketplaces: GitHub repos whose .claude-plugin/marketplace.json
-- lists plugins, as read at commit_sha. entries: [{name, description,
-- version, author, category, homepage, source: {repo, path, sha} | null,
-- why, manifest}], why saying what keeps one with no source from install.
CREATE TABLE agent_plugin_marketplaces (
    id           uuid PRIMARY KEY,
    repo         text NOT NULL UNIQUE CHECK (repo ~ '^[a-z0-9_.-]+/[a-z0-9_.-]+$'),
    display_name text NOT NULL,
    description  text NOT NULL,
    commit_sha   text NOT NULL CHECK (commit_sha ~ '^[0-9a-f]{40}$'),
    entries      jsonb NOT NULL CHECK (jsonb_typeof(entries) = 'array'),
    added_by     uuid NOT NULL REFERENCES console_members (id),
    added_at     timestamptz NOT NULL,
    refreshed_by uuid REFERENCES console_members (id),
    refreshed_at timestamptz NOT NULL,
    write_id     uuid NOT NULL
);

CREATE INDEX agent_plugin_marketplaces_added_by ON agent_plugin_marketplaces (added_by);
CREATE INDEX agent_plugin_marketplaces_refreshed_by ON agent_plugin_marketplaces (refreshed_by);

-- agent_plugin_bundles: the plugin bundles in the object store, each at
-- agent/plugins/<hex>.tar.zst. The sweep deletes a bundle no plugin,
-- review or conversation names.
CREATE TABLE agent_plugin_bundles (
    digest     text PRIMARY KEY CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    created_at timestamptz NOT NULL
);

CREATE INDEX agent_plugin_bundles_created ON agent_plugin_bundles (created_at);

-- agent_plugin_reviews: a plugin read for an admin's review, kept until it
-- is installed or discarded; the sweep deletes one a day old. plugin is
-- the plugin as read; plugin_source where it came from.
CREATE TABLE agent_plugin_reviews (
    id             uuid PRIMARY KEY,
    name           text NOT NULL, -- noqa: RF04
    plugin_version text NOT NULL,
    description    text NOT NULL,
    digest         text NOT NULL REFERENCES agent_plugin_bundles (digest),
    size_bytes     bigint NOT NULL,
    file_count     integer NOT NULL,
    plugin         jsonb NOT NULL CHECK (jsonb_typeof(plugin) = 'object'),
    plugin_source  jsonb NOT NULL CHECK (jsonb_typeof(plugin_source) = 'object'),
    created_by     uuid NOT NULL REFERENCES console_members (id),
    created_at     timestamptz NOT NULL
);

CREATE INDEX agent_plugin_reviews_digest ON agent_plugin_reviews (digest);
CREATE INDEX agent_plugin_reviews_created_by ON agent_plugin_reviews (created_by);
CREATE INDEX agent_plugin_reviews_created_at ON agent_plugin_reviews (created_at);

-- agent_plugins: the org's plugins, one per name, each an accepted review.
-- allowed_hosts are reached without asking; setting_values [{key, value}] are the
-- settings that are not secret; context_on the contexts (by from) accepted.
-- catalog_bytes and context_bytes are what it takes of an agent's skill list
-- and of a turn's context.
CREATE TABLE agent_plugins (
    id             uuid PRIMARY KEY,
    name           text NOT NULL UNIQUE -- noqa: RF04
    CHECK (name ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(name) <= 64),
    plugin_version text NOT NULL,
    description    text NOT NULL,
    digest         text NOT NULL REFERENCES agent_plugin_bundles (digest),
    size_bytes     bigint NOT NULL,
    file_count     integer NOT NULL,
    plugin         jsonb NOT NULL CHECK (jsonb_typeof(plugin) = 'object'),
    plugin_source  jsonb NOT NULL CHECK (jsonb_typeof(plugin_source) = 'object'),
    allowed_hosts  text[] NOT NULL,
    setting_values jsonb NOT NULL CHECK (jsonb_typeof(setting_values) = 'array'),
    context_on     text[] NOT NULL,
    catalog_bytes  integer NOT NULL CHECK (catalog_bytes >= 0),
    context_bytes  integer NOT NULL CHECK (context_bytes >= 0),
    installed_by   uuid NOT NULL REFERENCES console_members (id),
    installed_at   timestamptz NOT NULL,
    updated_by     uuid REFERENCES console_members (id),
    updated_at     timestamptz NOT NULL,
    write_id       uuid NOT NULL
);

CREATE INDEX agent_plugins_digest ON agent_plugins (digest);
CREATE INDEX agent_plugins_installed_by ON agent_plugins (installed_by);
CREATE INDEX agent_plugins_updated_by ON agent_plugins (updated_by);

-- agent_plugin_secrets: a plugin's secrets, sealed to the plugin and name;
-- the hint is the last 4 characters of a long one.
CREATE TABLE agent_plugin_secrets (
    plugin_id    uuid NOT NULL REFERENCES agent_plugins (id) ON DELETE CASCADE,
    name         text NOT NULL CHECK (name ~ '^[A-Z][A-Z0-9_]*$' AND length(name) <= 64), -- noqa: RF04
    value_sealed bytea NOT NULL,
    value_hint   text NOT NULL,
    PRIMARY KEY (plugin_id, name)
);

-- ai_agent_plugins: the plugins a console agent has on.
CREATE TABLE ai_agent_plugins (
    agent_id  uuid NOT NULL REFERENCES ai_agents (id) ON DELETE CASCADE,
    plugin_id uuid NOT NULL REFERENCES agent_plugins (id) ON DELETE CASCADE,
    PRIMARY KEY (agent_id, plugin_id)
);

CREATE INDEX ai_agent_plugins_plugin ON ai_agent_plugins (plugin_id);

-- The plugins a conversation's turns on an agent send, fixed with its
-- skills: [{name, digest, skills, context}].
ALTER TABLE agent_conversation_skills
ADD COLUMN plugins jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(plugins) = 'array');

CREATE INDEX agent_conversation_skills_plugins ON agent_conversation_skills USING gin (plugins jsonb_path_ops);

-- A plugin's MCP servers are connectors it owns, gone with it; headers
-- [{name, value}] are its templates, filled from its settings and secrets.
ALTER TABLE agent_connectors
ADD COLUMN plugin_id uuid REFERENCES agent_plugins (id) ON DELETE CASCADE,
ADD COLUMN headers jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(headers) = 'array');

ALTER TABLE agent_connectors
ADD CONSTRAINT agent_connectors_plugin_token CHECK (plugin_id IS NULL OR token_sealed IS NULL) NOT VALID,
ADD CONSTRAINT agent_connectors_headers CHECK (plugin_id IS NOT NULL OR headers = '[]') NOT VALID;

CREATE INDEX agent_connectors_plugin ON agent_connectors (plugin_id);

ALTER TABLE console_actions DROP CONSTRAINT console_actions_target_kind_check;
ALTER TABLE console_actions ADD CONSTRAINT console_actions_target_kind_check
CHECK (
    target_kind IN (
        'account', 'member', 'ticket', 'listing', 'ai_provider', 'ai_model', 'ai_agent', 'ai_settings', 'ai_skill',
        'ai_connector', 'ai_plugin', 'ai_marketplace', 'dashboard', 'feedback'
    )
);
