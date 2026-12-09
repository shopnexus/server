-- A file the console agent sends to the member (2026-12-09): a row of
-- agent_files whose turn_id and call_id name the turn and the call of
-- `files send` that sent it; a member's attachment has neither. It is the
-- conversation's from the start, and goes with it as an attachment does.
ALTER TABLE agent_files
ADD COLUMN turn_id uuid REFERENCES agent_turns (id) ON DELETE SET NULL,
ADD COLUMN call_id text;

ALTER TABLE agent_files
ADD CONSTRAINT agent_files_call_sent CHECK (call_id IS NULL OR sent_at IS NOT NULL) NOT VALID;

-- A call sends its file once; also the index of turn_id's key.
CREATE UNIQUE INDEX agent_files_call ON agent_files (turn_id, call_id);
