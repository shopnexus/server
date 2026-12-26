-- Once no process of the release before runs: search reads queries in the
-- server, so the model's answers, its daily counts and its agent go. The
-- reconciler then deletes the agent's team and key in Bifrost.
-- squawk-ignore ban-drop-table
DROP TABLE discovery.search_understandings;
-- squawk-ignore ban-drop-table
DROP TABLE discovery.search_model_uses;

-- An agent and its latest version name each other, checked at commit.
DELETE FROM agent.ai_agent_callers
WHERE agent_id = '0193e000-0000-7000-8000-00000000a104';
DELETE FROM agent.ai_agent_versions
WHERE agent_id = '0193e000-0000-7000-8000-00000000a104';
DELETE FROM agent.ai_agents
WHERE id = '0193e000-0000-7000-8000-00000000a104';
