-- 0018 Agent 计划：保存模型提出的多步骤计划，供 UI 展示与审计。
CREATE TABLE agent_plans (
    id         TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES agent_sessions (id) ON DELETE CASCADE,
    version    INTEGER NOT NULL,
    status     TEXT NOT NULL,
    steps_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL
);

CREATE UNIQUE INDEX idx_agent_plans_session_version
    ON agent_plans (session_id, version);
