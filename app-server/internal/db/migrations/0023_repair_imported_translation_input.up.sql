-- 2026-12-08 一次性修复：导入译稿在修复前没有写入 input_revision_id。
-- 旧版导入路径只创建 translation revision，未记录源 transcription revision，
-- 导致人工校正误报“无法确认现有译文基于哪一版原文”。
--
-- 仅处理“项目内只有一条 transcription 轨”的导入译稿：把译文 input 指向该轨
-- 最早的源 revision（导入时的原文），并把被 04 OCR 追加后移走的 current
-- 指针恢复到该源 revision。已有 input 的 revision（例如 06 生成/人工保存）
-- 不修改；多源轨项目保持未知，不能猜测。

-- 1) 回填 translation revision 的 input_revision_id。
UPDATE subtitle_revisions AS tr
SET input_revision_id = (
    SELECT sr.id
    FROM subtitle_revisions sr
    JOIN subtitle_tracks st ON st.id = sr.track_id
    WHERE st.project_id = (
        SELECT t.project_id FROM subtitle_tracks t WHERE t.id = tr.track_id
    )
      AND st.type = 'transcription'
    ORDER BY sr.created_at, sr.id
    LIMIT 1
)
WHERE tr.input_revision_id IS NULL
  AND EXISTS (
      SELECT 1 FROM subtitle_tracks t
      WHERE t.id = tr.track_id AND t.type = 'translation'
  )
  AND (
      SELECT COUNT(*) FROM subtitle_tracks st
      WHERE st.project_id = (
          SELECT t.project_id FROM subtitle_tracks t WHERE t.id = tr.track_id
      )
        AND st.type = 'transcription'
  ) = 1;

-- 2) 把 OCR 追加后移走的 transcription current 指针恢复到导入源 revision。
UPDATE subtitle_tracks AS st
SET current_revision_id = (
    SELECT sr.id
    FROM subtitle_revisions sr
    WHERE sr.track_id = st.id
    ORDER BY sr.created_at, sr.id
    LIMIT 1
)
WHERE st.type = 'transcription'
  AND st.current_revision_id IS NOT NULL
  AND st.current_revision_id <> (
      SELECT sr.id FROM subtitle_revisions sr
      WHERE sr.track_id = st.id
      ORDER BY sr.created_at, sr.id
      LIMIT 1
  )
  AND EXISTS (
      SELECT 1 FROM subtitle_revisions cur
      WHERE cur.id = st.current_revision_id
        AND cur.author_type = 'system'
        AND cur.parent_revision_id IS NOT NULL
  )
  AND EXISTS (
      SELECT 1
      FROM subtitle_revisions tr
      JOIN subtitle_tracks tt ON tt.id = tr.track_id
      WHERE tt.project_id = st.project_id
        AND tt.type = 'translation'
        AND tr.input_revision_id = (
            SELECT sr.id FROM subtitle_revisions sr
            WHERE sr.track_id = st.id
            ORDER BY sr.created_at, sr.id
            LIMIT 1
        )
  );
