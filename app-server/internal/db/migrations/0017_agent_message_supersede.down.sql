DROP INDEX IF EXISTS idx_agent_tool_calls_active;
DROP INDEX IF EXISTS idx_agent_messages_active;
ALTER TABLE agent_tool_calls DROP COLUMN superseded_at;
ALTER TABLE agent_messages DROP COLUMN superseded_at;
