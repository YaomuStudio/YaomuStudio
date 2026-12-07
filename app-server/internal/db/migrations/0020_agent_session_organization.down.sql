DROP INDEX IF EXISTS idx_agent_sessions_archived;
DROP INDEX IF EXISTS idx_agent_sessions_pinned;
ALTER TABLE agent_sessions DROP COLUMN read_at;
ALTER TABLE agent_sessions DROP COLUMN archived_at;
ALTER TABLE agent_sessions DROP COLUMN pinned_at;
