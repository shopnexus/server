-- tools_background: the connector's read-only tools whose calls return at
-- once, their results reaching the agent after its answer.
ALTER TABLE agent_connectors
ADD COLUMN tools_background text[] NOT NULL DEFAULT '{}';
