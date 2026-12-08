-- ai_agents.runtime: how a console agent's turns run in the agent runtime
-- beyond its limits (2026-12-08): the model's reasoning effort and
-- temperature, whether it may start subagents, and whether it may reach the
-- internet, with the hosts it reaches without asking. An app agent's is
-- empty.
ALTER TABLE ai_agents ADD COLUMN runtime jsonb NOT NULL DEFAULT '{}';
