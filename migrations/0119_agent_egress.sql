-- agent_egress_asks: a host a turn's commands tried to reach that its agent
-- does not list (2026-12-08). The turn's connection waits while a member who
-- may open the conversation allows it, once or for the conversation, or
-- declines it; a turn that ends first leaves it expired. commands are those
-- running when it came, secrets the names of the turn's secrets.
CREATE TABLE agent_egress_asks (
    id              uuid PRIMARY KEY,
    turn_id         uuid NOT NULL REFERENCES agent_turns (id) ON DELETE CASCADE,
    conversation_id uuid NOT NULL REFERENCES agent_conversations (id) ON DELETE CASCADE,
    host            text NOT NULL, -- noqa: RF04
    port            integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    commands        jsonb NOT NULL DEFAULT '[]',
    secrets         text[] NOT NULL DEFAULT '{}',
    status          text NOT NULL DEFAULT 'asked' CHECK (status IN ('asked', 'allowed', 'declined', 'expired')),
    scope           text CHECK (scope IN ('once', 'conversation')),
    reason          text NOT NULL DEFAULT '',
    answered_by     uuid REFERENCES console_members (id),
    created_at      timestamptz NOT NULL,
    answered_at     timestamptz,
    CHECK ((status = 'allowed') = (scope IS NOT NULL))
);

CREATE INDEX agent_egress_asks_turn ON agent_egress_asks (turn_id);
CREATE INDEX agent_egress_asks_conversation ON agent_egress_asks (conversation_id);
CREATE INDEX agent_egress_asks_answered_by ON agent_egress_asks (answered_by);

-- agent_conversation_hosts: a host a member allowed for the rest of a
-- conversation; every later turn reaches it without asking. host is as the
-- runtime takes it: a name, with ":port" for a port other than 443 and 80.
CREATE TABLE agent_conversation_hosts (
    conversation_id uuid NOT NULL REFERENCES agent_conversations (id) ON DELETE CASCADE,
    host            text NOT NULL, -- noqa: RF04
    created_by      uuid NOT NULL REFERENCES console_members (id),
    created_at      timestamptz NOT NULL,
    PRIMARY KEY (conversation_id, host)
);

CREATE INDEX agent_conversation_hosts_created_by ON agent_conversation_hosts (created_by);
