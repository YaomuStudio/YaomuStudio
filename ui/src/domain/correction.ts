import type { SubtitleTrack, WorkflowRun } from "./types";

/**
 * 人工校正能力由项目实际跑过的节点与字幕轨决定，而不是固定三页签：
 * - 内容校正：有译文轨，或跑过 04 提取且有源字幕轨（字幕提取工具/擦除工具）。
 * - 字幕样式：跑过 08 混合成片。
 * - 擦除校正：跑过 05 字幕擦除。
 * - 配音抽卡：跑过 07 配音；没有配音的项目不显示抽卡入口。
 *
 * skipped 节点不代表项目具备该能力；多次 Run 取并集，兼容历史项目。
 */
export interface CorrectionCapabilities {
  content: boolean;
  style: boolean;
  erase: boolean;
  gacha: boolean;
}

export function correctionNodeKeys(
  runs: readonly WorkflowRun[] | undefined,
): Set<string> {
  const keys = new Set<string>();
  for (const run of runs ?? []) {
    for (const node of run.nodes) {
      if (node.status !== "skipped") keys.add(node.key);
    }
  }
  return keys;
}

export function correctionCapabilities(
  runs: readonly WorkflowRun[] | undefined,
  tracks: readonly Pick<SubtitleTrack, "type">[] | undefined,
): CorrectionCapabilities {
  const keys = correctionNodeKeys(runs);
  const hasTranslationTrack = tracks?.some((track) => track.type === "translation") ?? false;
  const hasSourceTrack = tracks?.some((track) => track.type === "transcription") ?? false;
  return {
    content:
      hasTranslationTrack ||
      (hasSourceTrack && (keys.has("04_extract") || keys.has("06_translate"))),
    style: keys.has("08_mix"),
    erase: keys.has("05_erase"),
    gacha: keys.has("07_clone"),
  };
}

export function hasCorrectionEntry(capabilities: CorrectionCapabilities): boolean {
  return capabilities.content || capabilities.style || capabilities.erase;
}
