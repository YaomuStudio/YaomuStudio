// 项目卡片制作中状态的大致剩余时间估算。
// 估算只用于给用户一个数量级预期，不能替代 Core 的真实状态与进度。
import type { PipelineNodeKey, WorkflowRun } from "./types";

export type ProjectEta =
  | { kind: "waiting_review" }
  | { kind: "waiting_resource" }
  | { kind: "minutes"; minutes: number }
  | { kind: "soon" };

export interface ProjectEtaInput {
  now: number;
  run?: WorkflowRun;
  durationMs: number;
  waitingResource?: boolean;
}

const ACTIVE_NODE_STATUSES = new Set(["running", "waiting_review"]);

function clamp(value: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, value));
}

/** 单节点粗估（分钟）：基于媒体时长、提取方式与目标语言数的经验系数。 */
function nodeMinutes(
  key: PipelineNodeKey,
  durationMinutes: number,
  languages: number,
  run: WorkflowRun,
): number {
  switch (key) {
    case "03_separate":
      return Math.max(1, durationMinutes * 0.4 + 0.5);
    case "04_extract": {
      const mode = run.params?.extractMode ?? "asr";
      const factor = mode === "ocr" ? 0.45 : mode === "asr_ocr" ? 0.65 : 0.35;
      const qualityFactor = mode !== "asr" && run.params?.ocrQuality === "fine" ? 1.2 : 1;
      return Math.max(1, durationMinutes * factor * qualityFactor + 0.5);
    }
    case "05_erase":
      // 实测 1080x1920 竖屏字幕擦除约 15 倍视频时长（如 79s→约20min、200s→约49min）。
      return Math.max(3, durationMinutes * 15 + 1.5);
    case "06_translate":
      return Math.max(1.5, (durationMinutes * 0.15 + 1) * languages);
    case "07_clone":
      return Math.max(3, (durationMinutes * 2 + 2) * languages);
    case "08_mix":
      return Math.max(1, (durationMinutes + 0.5) * languages);
    default:
      return 0;
  }
}

function fallbackNodeKeys(run: WorkflowRun): PipelineNodeKey[] {
  switch (run.template) {
    case "tool_erase":
      return ["05_erase"];
    case "tool_extract":
      return ["04_extract"];
    case "tool_separate":
      return ["03_separate"];
    case "tool_translate":
      return ["06_translate"];
    case "tool_voice_clone":
      return ["07_clone"];
    case "full_pipeline":
      return ["04_extract", "05_erase", "06_translate", "07_clone", "08_mix"];
    default:
      return [];
  }
}

export function roundEtaMinutes(minutes: number): number {
  if (minutes <= 0) return 0;
  if (minutes < 10) return Math.ceil(minutes);
  if (minutes < 60) return Math.max(5, Math.round(minutes / 5) * 5);
  if (minutes < 180) return Math.max(60, Math.round(minutes / 10) * 10);
  return Math.max(180, Math.round(minutes / 15) * 15);
}

export function estimateProjectEta(input: ProjectEtaInput): ProjectEta {
  const { run } = input;
  if (!run) return { kind: "soon" };
  // 等待执行器/资源时无法预估真实排队时间，保留既有“等待资源”状态文案。
  if (input.waitingResource) return { kind: "waiting_resource" };
  if (run.status === "WAITING_REVIEW") return { kind: "waiting_review" };
  if (run.status !== "RUNNING" && run.status !== "PAUSE_REQUESTED" && run.status !== "QUEUED") {
    return { kind: "soon" };
  }

  const durationMinutes = Math.max(0, input.durationMs / 60000);
  const languages = Math.max(1, run.languages.filter(Boolean).length);
  const durationFallback = Math.max(durationMinutes, 0);
  const nodes = run.nodes.length
    ? run.nodes
    : fallbackNodeKeys(run).map((key) => ({
        key,
        status: "pending" as const,
        progress: 0,
      }));

  const weights = nodes.map((node) =>
    node.status === "skipped"
      ? 0
      : nodeMinutes(node.key, durationFallback, languages, run),
  );
  const totalWeight = weights.reduce((sum, value) => sum + value, 0);
  const fallbackTotal = totalWeight > 0 ? totalWeight : 3;

  const started = Date.parse(run.createdAt);
  const elapsedMinutes = Number.isFinite(started)
    ? Math.max(0, (input.now - started) / 60000)
    : 0;

  const activeIndex = nodes.findIndex((node) => ACTIVE_NODE_STATUSES.has(node.status));
  let remaining: number;
  if (activeIndex >= 0) {
    const beforeWeight = weights
      .slice(0, activeIndex)
      .reduce((sum, value) => sum + value, 0);
    const activeWeight = weights[activeIndex] ?? 0;
    const active = nodes[activeIndex];
    const progress = clamp(Number(active.progress) || 0, 0, 100);
    const elapsedOnActive = Math.max(0, elapsedMinutes - beforeWeight);
    const activeRemaining =
      progress > 0
        ? activeWeight * (1 - progress / 100)
        : Math.max(0, activeWeight - elapsedOnActive);
    const downstream = weights
      .slice(activeIndex + 1)
      .filter((_, offset) => {
        const node = nodes[activeIndex + 1 + offset];
        return !["done", "reused", "skipped"].includes(node.status);
      })
      .reduce((sum, value) => sum + value, 0);
    remaining = activeRemaining + downstream;
  } else {
    remaining = Math.max(0, fallbackTotal - elapsedMinutes);
  }

  if (remaining <= 1) return { kind: "soon" };
  return { kind: "minutes", minutes: roundEtaMinutes(remaining) };
}
