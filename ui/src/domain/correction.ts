import type { SubtitleTrack, WorkflowRun } from "./types";

/**
 * 人工校正能力由项目实际跑过的节点与字幕轨决定，而不是固定三页签：
 * - 内容校正：有译文轨，或字幕提取工具产出源字幕；擦除工具里的 04 只做
 *   OCR 定位，不代表用户要做字幕内容校正。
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
  // 只有字幕提取工具才把源字幕当成用户要校正的内容；擦除工具的 04 是擦除定位，
  // 不应因此多出“内容校正”页签。
  const hasExtractTool = runs?.some(
    (run) =>
      run.template === "tool_extract" ||
      (run.modeType ?? "").startsWith("subtitle_extract_"),
  ) ?? false;
  return {
    content: hasTranslationTrack || (hasSourceTrack && hasExtractTool),
    style: keys.has("08_mix"),
    erase: keys.has("05_erase"),
    gacha: keys.has("07_clone"),
  };
}

export function hasCorrectionEntry(capabilities: CorrectionCapabilities): boolean {
  return capabilities.content || capabilities.style || capabilities.erase;
}
