-- One row per running server process, refreshed every 30 s: contracts lists
-- the contract files its binary embeds. A contract waits until no live
-- process lacks it.
CREATE TABLE server_processes (
    id         uuid PRIMARY KEY,
    contracts  int[] NOT NULL,
    started_at timestamptz NOT NULL DEFAULT now(),
    seen_at    timestamptz NOT NULL DEFAULT now()
);
