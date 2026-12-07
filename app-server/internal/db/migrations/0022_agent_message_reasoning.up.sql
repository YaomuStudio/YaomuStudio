-- 0022 Agent 对话保留模型思考内容（仅本地展示，不进入审计导出）。
ALTER TABLE agent_messages ADD COLUMN reasoning TEXT NOT NULL DEFAULT '';
