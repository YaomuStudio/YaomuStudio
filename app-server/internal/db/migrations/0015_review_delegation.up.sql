-- 0015 审核委托策略与审计（P3）。
-- 策略由用户创建；Agent 只能按策略调用，不能直接审批。

CREATE TABLE review_delegation_policies (
    id               TEXT PRIMARY KEY,
    workspace_id     TEXT NOT NULL,
    name             TEXT NOT NULL,
    enabled          INTEGER NOT NULL DEFAULT 1,
    gate_types_json  TEXT NOT NULL,
    languages_json   TEXT NOT NULL,
    conditions_json  TEXT NOT NULL,
    max_count        INTEGER NOT NULL,
    used_count       INTEGER NOT NULL DEFAULT 0,
    expires_at       TEXT,
    created_by       TEXT NOT NULL,
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    revoked_at       TEXT
);

CREATE INDEX idx_review_delegation_policies_workspace
    ON review_delegation_policies (workspace_id, created_at DESC);

CREATE TABLE review_delegation_events (
    id         TEXT PRIMARY KEY,
    policy_id  TEXT NOT NULL,
    review_id  TEXT NOT NULL,
    result     TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX idx_review_delegation_events_policy
    ON review_delegation_events (policy_id, created_at DESC);
