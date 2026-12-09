-- agent_skill_bundles: the skill bundles in the object store, each at
-- agent/skills/<hex>.tar.zst. The sweep deletes a bundle no skill, upload
-- or conversation names.
CREATE TABLE agent_skill_bundles (
    digest     text PRIMARY KEY CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    created_at timestamptz NOT NULL
);

CREATE INDEX agent_skill_bundles_created ON agent_skill_bundles (created_at);

-- agent_skills: the org's skills, one per name. An admin installs an
-- upload; the docs job writes the docs skill, the system's docs, which
-- has no installer.
CREATE TABLE agent_skills (
    id            uuid PRIMARY KEY,
    name          text NOT NULL UNIQUE -- noqa: RF04
    CHECK (name ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(name) <= 64),
    skill_version text NOT NULL,
    description   text NOT NULL CHECK (description <> ''),
    use_when      text NOT NULL CHECK (use_when <> ''),
    requires      text[] NOT NULL,
    digest        text NOT NULL REFERENCES agent_skill_bundles (digest),
    size_bytes    bigint NOT NULL,
    file_count    integer NOT NULL,
    skill_source  text NOT NULL CHECK (skill_source IN ('upload', 'docs')),
    installed_by  uuid REFERENCES console_members (id),
    installed_at  timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL,
    CHECK ((skill_source = 'upload') = (installed_by IS NOT NULL)),
    CHECK (skill_source <> 'docs' OR name = 'docs')
);

CREATE INDEX agent_skills_digest ON agent_skills (digest);
CREATE INDEX agent_skills_installed_by ON agent_skills (installed_by);

-- agent_skill_uploads: a skill an admin uploaded, kept for review until
-- it is installed or discarded; the sweep deletes one a day old.
CREATE TABLE agent_skill_uploads (
    id            uuid PRIMARY KEY,
    name          text NOT NULL, -- noqa: RF04
    skill_version text NOT NULL,
    description   text NOT NULL,
    use_when      text NOT NULL,
    requires      text[] NOT NULL,
    digest        text NOT NULL REFERENCES agent_skill_bundles (digest),
    size_bytes    bigint NOT NULL,
    skill_md      text NOT NULL,
    files         jsonb NOT NULL,
    uploaded_by   uuid NOT NULL REFERENCES console_members (id),
    uploaded_at   timestamptz NOT NULL
);

CREATE INDEX agent_skill_uploads_digest ON agent_skill_uploads (digest);
CREATE INDEX agent_skill_uploads_uploaded_by ON agent_skill_uploads (uploaded_by);
CREATE INDEX agent_skill_uploads_uploaded_at ON agent_skill_uploads (uploaded_at);

-- ai_agent_skills: the skills a console agent has on.
CREATE TABLE ai_agent_skills (
    agent_id uuid NOT NULL REFERENCES ai_agents (id) ON DELETE CASCADE,
    skill_id uuid NOT NULL REFERENCES agent_skills (id) ON DELETE CASCADE,
    PRIMARY KEY (agent_id, skill_id)
);

CREATE INDEX ai_agent_skills_skill ON ai_agent_skills (skill_id);

-- agent_conversation_skills: the skills a conversation's turns on an agent
-- send, fixed at the agent's first turn there for the prompt cache: a JSON
-- array of {name, digest, when, requires}.
CREATE TABLE agent_conversation_skills (
    conversation_id uuid NOT NULL REFERENCES agent_conversations (id) ON DELETE CASCADE,
    agent_id        uuid NOT NULL REFERENCES ai_agents (id) ON DELETE CASCADE,
    skills          jsonb NOT NULL CHECK (jsonb_typeof(skills) = 'array'),
    PRIMARY KEY (conversation_id, agent_id)
);

CREATE INDEX agent_conversation_skills_agent ON agent_conversation_skills (agent_id);
CREATE INDEX agent_conversation_skills_skills ON agent_conversation_skills USING gin (skills jsonb_path_ops);

ALTER TABLE console_actions DROP CONSTRAINT console_actions_target_kind_check;
ALTER TABLE console_actions ADD CONSTRAINT console_actions_target_kind_check
CHECK (
    target_kind IN (
        'account', 'member', 'ticket', 'listing', 'ai_provider', 'ai_model', 'ai_agent', 'ai_settings', 'ai_skill',
        'dashboard', 'feedback'
    )
);
