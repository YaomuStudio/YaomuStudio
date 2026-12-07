-- 0017 Agent 回合重跑：保留旧轮次消息用于审计，仅以 superseded_at 标记失效。
ALTER TABLE agent_messages ADD COLUMN superseded_at TEXT;
ALTER TABLE agent_tool_calls ADD COLUMN superseded_at TEXT;

CREATE INDEX idx_agent_messages_active
    ON agent_messages (session_id, created_at, id)
    WHERE superseded_at IS NULL;

CREATE INDEX idx_agent_tool_calls_active
    ON agent_tool_calls (session_id, created_at, id)
    WHERE superseded_at IS NULL;
