-- 0014 Agent 会话（P2a）：本地会话/消息/工具调用事实。
-- 业务权威仍是 workflow_runs/tasks/review_gates；本表不替代领域状态机。

CREATE TABLE agent_sessions (
    id             TEXT PRIMARY KEY,
    workspace_id   TEXT NOT NULL,
    project_id     TEXT REFERENCES projects (id) ON DELETE SET NULL,
    title          TEXT NOT NULL,
    status         TEXT NOT NULL,
    model_ref      TEXT NOT NULL,
    model_digest   TEXT NOT NULL,
    prompt_version TEXT NOT NULL,
    policy_version TEXT NOT NULL,
    max_steps      INTEGER NOT NULL,
    max_tool_calls INTEGER NOT NULL,
    max_tokens     INTEGER NOT NULL,
    deadline       TEXT NOT NULL,
    plan_version   INTEGER NOT NULL DEFAULT 0,
    auto_approve_reversible INTEGER NOT NULL DEFAULT 0,
    export_output_dir TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL,
    finished_at    TEXT
);

CREATE INDEX idx_agent_sessions_workspace
    ON agent_sessions (workspace_id, updated_at DESC);

CREATE TABLE agent_messages (
    id             TEXT PRIMARY KEY,
    session_id     TEXT NOT NULL REFERENCES agent_sessions (id) ON DELETE CASCADE,
    role           TEXT NOT NULL,
    content        TEXT NOT NULL DEFAULT '',
    tool_calls_json TEXT NOT NULL DEFAULT '[]',
    tool_call_id   TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL
);

CREATE INDEX idx_agent_messages_session
    ON agent_messages (session_id, created_at, id);

CREATE TABLE agent_tool_calls (
    id          TEXT PRIMARY KEY,
    session_id  TEXT NOT NULL REFERENCES agent_sessions (id) ON DELETE CASCADE,
    message_id  TEXT NOT NULL,
    tool_name   TEXT NOT NULL,
    args_hash   TEXT NOT NULL,
    args_json   TEXT NOT NULL DEFAULT '{}',
    status      TEXT NOT NULL,
    confirmation_id TEXT NOT NULL DEFAULT '',
    result_json TEXT NOT NULL DEFAULT '',
    error_code  TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    finished_at TEXT
);

CREATE INDEX idx_agent_tool_calls_session
    ON agent_tool_calls (session_id, created_at, id);

CREATE TABLE agent_confirmations (
    id           TEXT PRIMARY KEY,
    session_id   TEXT NOT NULL REFERENCES agent_sessions (id) ON DELETE CASCADE,
    tool_call_id TEXT NOT NULL,
    tool_name    TEXT NOT NULL,
    args_hash    TEXT NOT NULL,
    risk_tier    TEXT NOT NULL,
    status       TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    decided_at   TEXT,
    decided_by   TEXT,
    expires_at   TEXT
);

CREATE INDEX idx_agent_confirmations_session
    ON agent_confirmations (session_id, created_at, id);

