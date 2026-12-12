-- Console agents no longer set a turn deadline (2026-12-12); every turn
-- runs up to the server's TurnDeadline.
UPDATE ai_agents SET limits = limits - 'deadline_s';
