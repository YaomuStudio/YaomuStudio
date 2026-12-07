-- 0020 Agent 会话组织：置顶、归档、已读位置。
ALTER TABLE agent_sessions ADD COLUMN pinned_at TEXT;
ALTER TABLE agent_sessions ADD COLUMN archived_at TEXT;
ALTER TABLE agent_sessions ADD COLUMN read_at TEXT;
CREATE INDEX IF NOT EXISTS idx_agent_sessions_pinned ON agent_sessions(workspace_id, pinned_at DESC);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_archived ON agent_sessions(workspace_id, archived_at);
