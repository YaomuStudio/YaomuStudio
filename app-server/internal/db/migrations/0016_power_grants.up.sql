-- 0016 Power Operator 授权（P4a）。
-- 默认关闭、逐会话授权；Agent 不能创建/修改授权。

CREATE TABLE power_grants (
    id                  TEXT PRIMARY KEY,
    session_id          TEXT NOT NULL REFERENCES agent_sessions (id) ON DELETE CASCADE,
    scope               TEXT NOT NULL,
    fs_roots_json       TEXT NOT NULL,
    shell_allowlist_json TEXT NOT NULL,
    http_domains_json   TEXT NOT NULL,
    ui_actions_json     TEXT NOT NULL,
    runtime_models_json TEXT NOT NULL,
    db_read             INTEGER NOT NULL DEFAULT 0,
    created_at          TEXT NOT NULL,
    expires_at          TEXT,
    revoked_at          TEXT
);

CREATE INDEX idx_power_grants_session
    ON power_grants (session_id, created_at DESC);
