-- 0019 Agent 会话上下文引用：项目/任务/字幕/资产。
ALTER TABLE agent_sessions ADD COLUMN context_json TEXT NOT NULL DEFAULT '[]';
