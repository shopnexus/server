-- ParadeDB warns on every join or aggregate it cannot push down, which is
-- most of the app's queries; those hints only fill the database log.
DO $$
BEGIN
    EXECUTE format('ALTER DATABASE %I SET paradedb.planner_warnings = off', current_database());
END
$$;
