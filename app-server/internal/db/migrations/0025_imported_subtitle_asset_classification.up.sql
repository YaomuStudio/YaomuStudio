-- 导入 SRT 的语种与原文/译文角色从本版本起在创建字幕轨时直接写回资产
-- （见 service.ImportSubtitleTrack + store.SetAssetClassification）。
-- 迁移阶段不再按导入时间猜测历史资产：同一项目连续导入多个字幕时，
-- 时间窗口无法可靠配对，错误语种比“未分类”更糟。
-- 未分类的历史导入资产保持空语种，素材页继续显示“导入字幕 · 原文件名”。
SELECT 1;
