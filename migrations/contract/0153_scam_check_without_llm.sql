-- Once no process of the release before runs: scam checks run in the server,
-- so the model's answers and its agent go. The reconciler then deletes the
-- agent's team and key in Bifrost.
-- squawk-ignore ban-drop-table
DROP TABLE trust.scam_checks;

-- An agent and its latest version name each other, checked at commit.
DELETE FROM agent.ai_agent_callers
WHERE agent_id = '0193e000-0000-7000-8000-00000000a102';
DELETE FROM agent.ai_agent_versions
WHERE agent_id = '0193e000-0000-7000-8000-00000000a102';
DELETE FROM agent.ai_agents
WHERE id = '0193e000-0000-7000-8000-00000000a102';
