-- An approved call of a connector's tool claims its approval while it runs
-- outside any transaction: a claimed row is decided only by its claim, or
-- failed once the claim is too old for its answer to come.
ALTER TABLE agent_approvals
ADD COLUMN claimed_by uuid REFERENCES console_members (id),
ADD COLUMN claimed_at timestamptz,
ADD CONSTRAINT agent_approvals_claim CHECK ((claimed_by IS NULL) = (claimed_at IS NULL)),
ADD CONSTRAINT agent_approvals_claim_mcp CHECK (claimed_at IS NULL OR kind = 'mcp');

CREATE INDEX agent_approvals_claimed_by ON agent_approvals (claimed_by);
