-- 0021 Agent 消息全文检索：trigram 支持中英文子串搜索；外置内容表由触发器同步。
CREATE VIRTUAL TABLE IF NOT EXISTS agent_messages_fts USING fts5(
  content,
  content='agent_messages',
  content_rowid='rowid',
  tokenize='trigram'
);
INSERT INTO agent_messages_fts(agent_messages_fts) VALUES('rebuild');
CREATE TRIGGER IF NOT EXISTS agent_messages_fts_ai AFTER INSERT ON agent_messages BEGIN
  INSERT INTO agent_messages_fts(rowid, content) VALUES (new.rowid, new.content);
END;
CREATE TRIGGER IF NOT EXISTS agent_messages_fts_ad AFTER DELETE ON agent_messages BEGIN
  INSERT INTO agent_messages_fts(agent_messages_fts, rowid, content) VALUES ('delete', old.rowid, old.content);
END;
CREATE TRIGGER IF NOT EXISTS agent_messages_fts_au AFTER UPDATE OF content ON agent_messages BEGIN
  INSERT INTO agent_messages_fts(agent_messages_fts, rowid, content) VALUES ('delete', old.rowid, old.content);
  INSERT INTO agent_messages_fts(rowid, content) VALUES (new.rowid, new.content);
END;
