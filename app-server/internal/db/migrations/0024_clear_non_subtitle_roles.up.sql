-- 04 OCR/擦除定位产物（srt_positions.json / subtitle_positions.json）曾被误标为
-- source_subtitle/translated_subtitle；它们不是字幕文件，清空角色，改由素材页按文件展示。
UPDATE assets
SET role = ''
WHERE role IN ('source_subtitle', 'translated_subtitle')
  AND type <> 'subtitle';
