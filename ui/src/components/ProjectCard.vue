<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { api } from "@/api";
import { formatDate, formatDuration, getLocale, hasMessageKey, t, tCount } from "@/i18n";
import { messageNotice, renderNotice, type SafeNotice } from "@/i18n/notice";
import { projectStatusBucket, type ProjectStatusBucket } from "@/domain/projects";
import { estimateProjectEta } from "@/domain/projectEta";
import {
  correctionCapabilities,
  hasCorrectionEntry,
} from "@/domain/correction";
import type { Tone } from "@/domain/status";
import type {
  Asset,
  Project,
  ProjectSummary,
  RunStatus,
  WorkflowRun,
} from "@/domain/types";
import { displayLanguageName } from "@/domain/languages";
import { runOptionValueText } from "@/domain/runOptions";
import { projectTypeKeyFromMode } from "@/domain/projects";
import {
  buildProjectCardDownloadItems,
  buildProjectDownloadItems,
  dedupeIdenticalGeneratedAssets,
  FILE_CATEGORY_ICON,
  groupDownloadItemsByCategory,
  type DownloadCategorySection,
  type DownloadGroup,
  type FileCategory,
  type ProjectDownloadItem,
} from "./projectCardFiles";
import ProjectCover from "@/components/ProjectCover.vue";
import YmBadge from "@/components/ui/YmBadge.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmDialog from "@/components/ui/YmDialog.vue";
import YmIcon from "@/components/ui/YmIcon.vue";

const props = withDefaults(
  defineProps<{ project: ProjectSummary; correctionAvailable?: boolean }>(),
  { correctionAvailable: false },
);

const emit = defineEmits<{
  (e: "open"): void;
  (e: "correct"): void;
  (e: "delete"): void;
  (e: "rename"): void;
  (e: "retry"): void;
}>();

const TYPE_ICONS: Record<string, string> = {
  pipeline: "film",
  erase: "eraser",
  separation: "layers",
  extract: "subtitles",
  translate: "globe",
  clone: "mic",
  custom: "link",
  project: "folder",
};

const detail = ref<Project | undefined>();
const nowTick = ref(Date.now());
let tickTimer: number | undefined;

/** 失败/部分成功卡片多一个“重试”，编辑/删除收进“更多”避免底部按钮过挤。 */
const moreOpen = ref(false);
const moreRoot = ref<HTMLElement | null>(null);
const moreLabel = computed(() => `${t("common.edit")} / ${t("common.delete")}`);

const ACTIVE_RUN_STATUSES: RunStatus[] = [
  "QUEUED",
  "RUNNING",
  "PAUSE_REQUESTED",
  "WAITING_REVIEW",
];

function onDocumentClick(event: MouseEvent): void {
  if (!moreOpen.value) return;
  const target = event.target;
  if (moreRoot.value && target instanceof Node && moreRoot.value.contains(target)) return;
  moreOpen.value = false;
}

onMounted(() => {
  tickTimer = window.setInterval(() => {
    nowTick.value = Date.now();
  }, 30000);
  // 捕获阶段监听：卡片底部按钮会 stopPropagation，冒泡监听收不到，菜单无法收起。
  document.addEventListener("click", onDocumentClick, true);
});
onBeforeUnmount(() => {
  if (tickTimer !== undefined) window.clearInterval(tickTimer);
  if (fileNoticeTimer !== undefined) window.clearTimeout(fileNoticeTimer);
  document.removeEventListener("click", onDocumentClick, true);
});

const run = computed(() => latestRun(detail.value));
/** 原文字幕命名需要每个 Run 冻结的提取方式。 */
const extractModeByRunId = computed<Record<string, string>>(() =>
  Object.fromEntries(
    (detail.value?.runs ?? []).map((item) => [item.id, item.params?.extractMode ?? ""]),
  ),
);

/** 摘要缺失最近运行状态时回退到详情里的最新 Run，旧 Core 也能显示右上角状态。 */
const statusValue = computed(() => props.project.latestRunStatus ?? run.value?.status);

/** 项目状态固定四态：待制作 / 制作中 / 已完成 / 制作失败。 */
const STATUS_BUCKET_TONES: Record<ProjectStatusBucket, Tone> = {
  pending: "neutral",
  running: "info",
  completed: "success",
  failed: "error",
};
const statusBucket = computed(() => projectStatusBucket(statusValue.value));
// 项目只有四态；WAITING_REVIEW 归入制作中，并显示 loading，避免“制作中但没进度”的矛盾。
const statusTone = computed(() => STATUS_BUCKET_TONES[statusBucket.value]);
const statusLabel = computed(() => t(`projects.filter.status.${statusBucket.value}`));

/** 最近失败任务的文案；只显示已注册的安全消息键，未知键回退通用失败文案。 */
const failureText = computed(() => {
  const failure = props.project.latestRunFailure;
  if (!failure) return "";
  const key = failure.messageKey ?? "";
  if (key && hasMessageKey(key)) return t(key);
  return t("task.worker_error");
});

/** 失败摘要只在“制作失败/部分成功”时展示；运行/重试中不显示已被替换的旧失败，成功或取消也不翻旧账。 */
const showFailure = computed(() => {
  if (!failureText.value) return false;
  return statusValue.value === "PARTIAL" || statusValue.value === "FAILED";
});

/** 无 Run 且无 modeType 时类型未知：类型位留空，未配置放到右上角状态。 */
const hasKnownType = computed(() => Boolean(primaryRun.value || props.project.modeType));

/** 与网页端一致：封面右下展示源素材视频总时长，摘要缺失/偏大时从详情降级取。 */
const sourceDurationMs = computed(() => {
  const ready = (detail.value?.assets ?? []).filter((asset) => asset.status === "ready");
  const imported = ready.filter((asset) => !asset.runId);
  const pick =
    imported.find((asset) => asset.type === "video") ??
    imported.find((asset) => asset.type === "audio") ??
    imported.find((asset) => asset.type === "audio_track") ??
    ready.find((asset) => asset.type === "video") ??
    ready.find((asset) => asset.type === "audio") ??
    ready.find((asset) => asset.type === "audio_track");
  return pick?.meta?.durationMs ?? 0;
});
const durationMs = computed(
  () => sourceDurationMs.value || props.project.totalDurationMs || 0,
);

/** 全部 Run 的节点并集与语言并集，用于兼容同一项目的多次运行。 */
const allNodeKeys = computed(() => {
  const keys = new Set<string>();
  for (const r of detail.value?.runs ?? []) {
    for (const node of r.nodes) {
      if (node.status !== "skipped") keys.add(node.key);
    }
  }
  return keys;
});
const mergedLanguages = computed(() => {
  const langs: string[] = [];
  for (const r of detail.value?.runs ?? []) {
    for (const code of r.languages) if (!langs.includes(code)) langs.push(code);
  }
  return langs;
});
const hasCap = (key: string) => allNodeKeys.value.has(key);
const capTranslate = computed(() => hasCap("06_translate"));
const capClone = computed(() => hasCap("07_clone"));
const isProducing = computed(
  () => run.value !== undefined && ACTIVE_RUN_STATUSES.includes(run.value.status),
);

/** 制作中卡片中央的大致剩余时间；按项目类型、媒体时长、语言数与当前节点进度估算。 */
const eta = computed(() =>
  estimateProjectEta({
    now: nowTick.value,
    run: run.value,
    durationMs: durationMs.value,
    waitingResource: props.project.waitingResource,
  }),
);
const producingText = computed(() => {
  switch (eta.value.kind) {
    case "waiting_review":
      return t("state.waitingReview");
    case "waiting_resource":
      return t("state.waitingResource");
    case "minutes":
      return t("workbench.card.producing", { minutes: eta.value.minutes });
    default:
      return t("workbench.card.soonDone");
  }
});

/** 目标语言 chips：只用 Run 语言/多次 Run 语言并集，不退回项目轨道。 */
const targetLangChips = computed(() => {
  const langs = run.value?.languages.length ? run.value.languages : mergedLanguages.value;
  return langs.map((code) => ({ code, label: displayLanguageName(code, getLocale()) }));
});

/** und/auto 等是“未判定”占位，不是可展示语言；分离、擦除等无语言任务不应出现语言行。 */
const UNKNOWN_LANGUAGE_CODES = new Set(["", "und", "undetermined", "auto", "unknown", "zxx"]);

function meaningfulLanguage(code?: string): string {
  const value = (code ?? "").trim();
  return UNKNOWN_LANGUAGE_CODES.has(value.toLowerCase()) ? "" : value;
}

const sourceLanguageCode = computed(() => {
  const runSource = meaningfulLanguage(primaryRun.value?.sourceLanguage);
  if (runSource) return runSource;
  const tracks = detail.value?.tracks ?? [];
  return meaningfulLanguage(
    tracks.find((track) => track.type === "transcription")?.language ??
      tracks.find((track) => track.type !== "translation")?.language,
  );
});

/**
 * 只展示目标语言，且只展示一次；源语言在提取任务的工具参数里展示。
 * 标签按能力取“配音语言/译制语言/目标语言”，与网页端口径一致。
 */
const targetRowLabelKey = computed(() => {
  const cloneType = primaryTypeKey.value === "clone";
  if (capTranslate.value && (capClone.value || cloneType)) return "workbench.card.langBoth";
  if (capClone.value || cloneType) return "workbench.card.langDub";
  if (capTranslate.value) return "workbench.card.langTranslate";
  return "workbench.card.targets";
});

/** 语言数量行对齐网页端：只在有目标语言的翻译/克隆类卡片出现。 */
const languageCountRow = computed(() => {
  if (!targetLangChips.value.length) return null;
  const roleKey = targetRowLabelKey.value;
  return {
    label: `${t(roleKey)}${t("workbench.card.langCountSuffix")}`,
    value: tCount("workbench.card.langCountShort", targetLangChips.value.length),
  };
});

function paramOf<K extends keyof NonNullable<WorkflowRun["params"]>>(
  key: K,
): NonNullable<WorkflowRun["params"]>[K] | undefined {
  return run.value?.params?.[key];
}

const capErase = computed(
  () => allNodeKeys.value.has("05_erase") || Boolean(run.value?.modeType?.includes("erase")),
);

const detailRows = computed<
  { key: string; labelKey: string; value: string; warning?: boolean }[]
>(() => {
  const rows: {
    key: string;
    labelKey: string;
    value: string;
    warning?: boolean;
  }[] = [];
  const eraseMode = paramOf("eraseMode");
  if (primaryTypeKey.value === "pipeline") {
    rows.push({
      key: "adjust",
      labelKey: "workbench.card.adjustDuration",
      value: runOptionValueText("adjustDuration", paramOf("adjustDuration")),
      warning: false,
    });
    if (capErase.value && eraseMode) {
      rows.push({
        key: "erase",
        labelKey: "workbench.card.eraseMode",
        value: t(
          eraseMode === "dialog_and_art"
            ? "workbench.card.eraseArt"
            : "workbench.card.eraseDialog",
        ),
      });
    }
  } else if (capErase.value && eraseMode) {
    rows.push({
      key: "erase",
      labelKey: "workbench.card.eraseMode",
      value: t(
        eraseMode === "dialog_and_art"
          ? "workbench.card.eraseArt"
          : "workbench.card.eraseDialog",
      ),
    });
  }
  if ((capClone.value || primaryTypeKey.value === "clone") && primaryTypeKey.value !== "pipeline") {
    rows.push({
      key: "timestamp",
      labelKey: "workbench.card.timestampCheck",
      value: runOptionValueText(
        "validateTimestamps",
        paramOf("validateTimestamps") ?? (run.value ? undefined : false),
      ),
    });
    rows.push({
      key: "clone-adjust",
      labelKey: "workbench.card.adjustDuration",
      value: runOptionValueText(
        "adjustDuration",
        paramOf("adjustDuration") ?? (run.value ? undefined : false),
      ),
      warning: false,
    });
  }
  if (primaryTypeKey.value === "extract") {
    const extractMode =
      paramOf("extractMode") ??
      (props.project.modeType?.includes("ocr") ? "ocr" : "asr");
    rows.push({
      key: "extract-mode",
      labelKey: "workbench.card.extractMode",
      value: t(
        extractMode === "ocr"
          ? "workbench.card.extractOcr"
          : extractMode === "asr_ocr"
            ? "workbench.card.extractBoth"
            : "workbench.card.extractAsr",
      ),
    });
    const source = paramOf("asrLanguage") ?? sourceLanguageCode.value;
    if (source) {
      rows.push({
        key: "extract-source",
        labelKey: "workbench.card.asrLanguage",
        value: langName(source),
      });
    }
  }
  return rows;
});

const packedDetails = computed<{
  key: string;
  labelKey: string;
  value: string;
  warning?: boolean;
  full: boolean;
}[]>(() => detailRows.value.map((row) => ({ ...row, full: false })));

/**
 * 删除是否可用：前端不再按 Run 状态一刀切禁用，避免卡住的 RUNNING 项目无法删除。
 * 真正有活动任务时由 Core 的删除事务返回 RESOURCE_BUSY，UI 展示可读错误。
 */
const isDeleteBlocked = computed(() => false);

/** 克隆类不显示重试（对齐文档第六节）。 */
const correctionCaps = computed(() =>
  correctionCapabilities(detail.value?.runs, detail.value?.tracks),
);

/** 人工校正是按项目实际能力开放的编辑入口，不要求固定存在译文轨。 */
const showCorrect = computed(
  () =>
    props.correctionAvailable &&
    (props.project.latestRunStatus === "WAITING_REVIEW" ||
      props.project.latestRunStatus === "SUCCEEDED") &&
    hasCorrectionEntry(correctionCaps.value),
);

/** 失败/部分成功仅在有可原地重试的失败任务时显示重试；冻结输入失败走重新创建。 */
const showRetry = computed(
  () =>
    (statusValue.value === "FAILED" || statusValue.value === "PARTIAL") &&
    props.project.latestRunFailure?.retryable !== false,
);
/** 出现重试按钮时把编辑/删除折叠到“更多”，其他状态保持原布局。 */
const collapseActions = computed(() => showRetry.value);
watch(collapseActions, (collapsed) => {
  if (!collapsed) moreOpen.value = false;
});

/** 编号优先用本地项目序号（1、2、3…）；旧 Core 无序号时回退尾 4 位短 ID。 */
const displayId = computed(() => {
  if (props.project.seq) return String(props.project.seq);
  return (
    (props.project.episodeId || props.project.id)
      .replace(/[^a-zA-Z0-9]/g, "")
      .slice(-4)
      .toUpperCase() || "——"
  );
});

function requestDelete(): void {
  if (isDeleteBlocked.value) return;
  emit("delete");
}

function toggleMore(): void {
  moreOpen.value = !moreOpen.value;
}

function renameFromMore(): void {
  moreOpen.value = false;
  emit("rename");
}

function deleteFromMore(): void {
  moreOpen.value = false;
  requestDelete();
}

/**
 * 素材只统计用户导入的源文件，不含 Core 生成的产物。
 * 新 Core 用 Asset.run_id 区分：导入源文件没有 run_id；旧 Core 缺省时退回全部资产。
 */
const sourceAssets = computed(() => {
  const list = (detail.value?.assets ?? []).filter((asset) =>
    ["video", "audio", "audio_track", "subtitle"].includes(asset.type),
  );
  const imported = list.filter((asset) => !asset.runId);
  return imported.length ? imported : list;
});

/** 素材行文案：「N个MP4 / N个WAV / N个SRT」，只含源文件。 */
const materialText = computed(() => {
  const list = sourceAssets.value;
  if (!list.length) return "—";
  const byExt = new Map<string, number>();
  for (const asset of list) {
    const i = asset.name.lastIndexOf(".");
    const ext = i > 0 ? asset.name.slice(i + 1).toUpperCase() : "FILE";
    byExt.set(ext, (byExt.get(ext) ?? 0) + 1);
  }
  return [...byExt.entries()].map(([ext, n]) => `${n}${t("workbench.card.mat.unit")}${ext}`).join(" / ");
});
const mediaId = ref<string | undefined>();
const fileNotice = ref<SafeNotice | null>(null);
const fileNoticeText = computed(() => renderNotice(fileNotice.value));
let fileNoticeTimer: number | undefined;

function showFileNotice(message: SafeNotice): void {
  fileNotice.value = message;
  if (fileNoticeTimer !== undefined) window.clearTimeout(fileNoticeTimer);
  fileNoticeTimer = window.setTimeout(() => {
    fileNotice.value = null;
  }, 4000);
}


async function loadDetail(): Promise<void> {
  try {
    const next = await api.getProject(props.project.id);
    detail.value = next;
    mediaId.value = next.assets.find(
      (asset) => asset.type === "video" && asset.status === "ready",
    )?.id;
  } catch {
    detail.value = undefined;
    mediaId.value = undefined;
  }
}

watch(
  () => [props.project.id, props.project.updatedAt],
  () => {
    void loadDetail();
  },
  { immediate: true },
);

function langName(code: string): string {
  // 跟随界面语言并做别名解析：zh → 简体中文，绝不回退成裸码。
  return displayLanguageName(code, getLocale());
}

function latestRun(project?: Project): WorkflowRun | undefined {
  return project?.runs.slice().sort((a, b) => b.updatedAt.localeCompare(a.updatedAt))[0];
}

function runTypeKey(run?: WorkflowRun): string {
  if (!run) return projectTypeKeyFromMode(props.project.modeType) ?? "project";
  const fromMode = projectTypeKeyFromMode(run.modeType);
  if (fromMode) return fromMode;
  const nodes = new Set(run.nodes.map((node) => node.key));
  if (nodes.has("06_translate") && nodes.has("07_clone") && nodes.has("08_mix")) {
    return "pipeline";
  }
  const types: string[] = [];
  if (nodes.has("03_separate")) types.push("separation");
  if (nodes.has("04_extract")) types.push("extract");
  if (nodes.has("05_erase")) types.push("erase");
  if (nodes.has("06_translate")) types.push("translate");
  if (nodes.has("07_clone")) types.push("clone");
  if (nodes.has("08_mix")) types.push("mix");
  if (types.length === 0) return "project";
  if (types.length > 1) return "custom";
  return types[0] === "mix" ? "custom" : types[0];
}

const primaryRun = computed(() => latestRun(detail.value));
const primaryTypeKey = computed(() => runTypeKey(primaryRun.value));
const primaryTypeLabel = computed(() => t(`workbench.type.${primaryTypeKey.value}`));
const primaryTypeIcon = computed(() => TYPE_ICONS[primaryTypeKey.value] ?? "folder");

function canPreview(asset: Asset): boolean {
  return ["video", "audio", "audio_track", "subtitle", "image"].includes(asset.type);
}

function assetContentUrl(id: string): string {
  return `yaomu-asset://asset/${encodeURIComponent(id)}`;
}

/** 下载菜单与人工校正页共用同一构造，且每组只显示最新版本。 */
const downloadItems = computed(() =>
  buildProjectCardDownloadItems({
    projectName: props.project.name,
    assets: detail.value?.assets ?? [],
    runs: detail.value?.runs ?? [],
    modeType: props.project.modeType,
    extractModeByRunId: extractModeByRunId.value,
  }),
);

const productPreviewOpen = ref(false);
const activeProductId = ref("");
const productText = ref("");
const productError = ref<SafeNotice | null>(null);
const productErrorText = computed(() => renderNotice(productError.value));
/**
 * 预览与下载解耦：下载按能力分组收敛，预览必须覆盖项目里所有已就绪素材。
 * 失败/未完成项目也常只有原片、人声或半成品，不能因为下载门控而失去预览入口。
 */
const previewItems = computed(() => {
  // 相同内容的历史重复产物（如多次 Run 分离出的同一人声）只保留最新一份；字幕版本仍全部保留。
  const assets = dedupeIdenticalGeneratedAssets(detail.value?.assets ?? []);
  return buildProjectDownloadItems({
    projectName: props.project.name,
    assets,
    simpleType: "",
    allowedGroups: ["video", "audio", "subtitle"] as DownloadGroup[],
    extractModeByRunId: extractModeByRunId.value,
  }).filter((item) => item.asset.role !== "dub_audio");
});
const previewTabs = computed(() =>
  previewItems.value.filter((item) => canPreview(item.asset)),
);
/** 预览按五类业务分类组织：一级分类切换 + 当前分类内产物标签，避免十几项平铺。 */
const previewSections = computed(() => groupDownloadItemsByCategory(previewTabs.value));
const activePreviewCategory = ref<FileCategory | "">("");
const activePreviewSection = computed<DownloadCategorySection | undefined>(
  () =>
    previewSections.value.find((section) => section.category === activePreviewCategory.value) ??
    previewSections.value[0],
);
const activePreviewItems = computed(() => activePreviewSection.value?.items ?? []);
const activeProduct = computed(
  () => previewTabs.value.find((item) => item.asset.id === activeProductId.value),
);
const productPreviewTitle = computed(() => {
  const current = activeProduct.value?.asset ?? previewTabs.value[0]?.asset;
  if (current?.type === "audio" || current?.type === "audio_track") {
    return t("workbench.card.previewAudio");
  }
  if (current?.type === "subtitle") return t("workbench.card.previewSubtitle");
  return t("workbench.card.previewVideo");
});

/** 预览默认优先展示最完整的成片视频；没有成片时先看原片视频，再看音频/字幕产物。 */
const PREVIEW_CATEGORY_PRIORITY: readonly FileCategory[] = [
  "final",
  "original",
  "dubbing",
  "subtitle",
  "separation",
];
const PREVIEW_ROLE_PRIORITY: readonly string[] = [
  "final_video",
  "translated_video",
  "clean_video",
  "full_dub_audio",
  "dub_audio",
  "translated_subtitle",
  "source_subtitle",
  "voice",
  "ambience",
  "original",
];
function defaultPreviewItem(): ProjectDownloadItem | undefined {
  const preferredLanguage = run.value?.languages?.[0] ?? "";
  for (const category of PREVIEW_CATEGORY_PRIORITY) {
    const section = previewSections.value.find((item) => item.category === category);
    if (!section) continue;
    if (category === "original") {
      const video = section.items.find((item) => item.asset.type === "video");
      if (video) return video;
    }
    // 成品/配音多语种时优先展示第一个目标语种，而不是按 id 随机落到某个语种。
    if (preferredLanguage && (category === "final" || category === "dubbing")) {
      const byRoleAndLanguage = section.items.find(
        (item) =>
          item.asset.language === preferredLanguage && item.asset.role === PREVIEW_ROLE_PRIORITY[0],
      );
      if (byRoleAndLanguage) return byRoleAndLanguage;
      const byLanguage = section.items.find((item) => item.asset.language === preferredLanguage);
      if (byLanguage) return byLanguage;
    }
    for (const role of PREVIEW_ROLE_PRIORITY) {
      const found = section.items.find((item) => item.asset.role === role);
      if (found) return found;
    }
    return section.items[0];
  }
  return previewTabs.value[0];
}

function openProductPreview(): void {
  const first = defaultPreviewItem();
  if (!first) return;
  productPreviewOpen.value = true;
  activePreviewCategory.value = first.category;
  void selectProduct(first);
}

let productLoadSeq = 0;

function selectPreviewCategory(section: DownloadCategorySection): void {
  activePreviewCategory.value = section.category;
  const current = section.items.find((item) => item.asset.id === activeProductId.value);
  const next = current ?? section.items[0];
  if (next) {
    void selectProduct(next);
    return;
  }
  productLoadSeq += 1;
  activeProductId.value = "";
  productText.value = "";
  productError.value = null;
}

async function selectProduct(item: ProjectDownloadItem): Promise<void> {
  const seq = (productLoadSeq += 1);
  activePreviewCategory.value = item.category;
  activeProductId.value = item.asset.id;
  productText.value = "";
  productError.value = null;
  if (item.asset.type !== "subtitle") return;
  try {
    const response = await fetch(assetContentUrl(item.asset.id));
    if (!response.ok) throw new Error(String(response.status));
    const text = await response.text();
    if (seq !== productLoadSeq || activeProductId.value !== item.asset.id) return;
    productText.value = text;
  } catch {
    if (seq === productLoadSeq && activeProductId.value === item.asset.id) {
      productError.value = messageNotice("workbench.card.previewFailed");
    }
  }
}

function closeProductPreview(): void {
  productLoadSeq += 1;
  productPreviewOpen.value = false;
  activePreviewCategory.value = "";
  activeProductId.value = "";
  productText.value = "";
  productError.value = null;
}

function productPreviewFailed(): void {
  productError.value = messageNotice("workbench.card.previewFailed");
}

const downloadDialogOpen = ref(false);
const sliceDialogOpen = ref(false);
const sliceDownloadItems = computed(() =>
  downloadItems.value.filter((item) => item.asset.role === "dub_audio"),
);
const regularDownloadItems = computed(() =>
  downloadItems.value.filter((item) => item.asset.role !== "dub_audio"),
);
/** 下载弹窗按原片 / 音频分离 / 字幕 / 配音 / 成片五类分区；配音切片文件夹归入配音区。 */
const downloadSections = computed(() =>
  groupDownloadItemsByCategory(
    regularDownloadItems.value,
    sliceDownloadItems.value.length ? ["dubbing"] : [],
  ),
);
function downloadSectionCount(section: DownloadCategorySection): number {
  if (section.category !== "dubbing") return section.items.length;
  return section.items.length + sliceDownloadItems.value.length;
}

function openDownload(): void {
  if (!downloadItems.value.length) return;
  // 只有普通产物且仅一项时直接保存；配音切片统一收进文件夹，不逐条铺开。
  if (!sliceDownloadItems.value.length && regularDownloadItems.value.length === 1) {
    void downloadOne(regularDownloadItems.value[0]);
    return;
  }
  downloadDialogOpen.value = true;
}

function closeDownloadDialog(): void {
  downloadDialogOpen.value = false;
  sliceDialogOpen.value = false;
}

function openSliceDialog(): void {
  downloadDialogOpen.value = false;
  sliceDialogOpen.value = true;
}

async function downloadOne(item: ProjectDownloadItem): Promise<void> {
  downloadDialogOpen.value = false;
  sliceDialogOpen.value = false;
  await downloadAsset(item.asset, item.filename);
}

async function downloadAsset(asset: Asset, filename?: string): Promise<void> {
  fileNotice.value = null;
  const name = filename ?? asset.name;
  try {
    // 复用 api.saveAsset：内部处理桌面桥取消 null 与失败安全错误。
    const saved = await api.saveAsset({ assetId: asset.id, suggestedName: name });
    if (saved) showFileNotice(messageNotice("workbench.card.downloaded", { name }));
  } catch {
    showFileNotice(messageNotice("workbench.card.downloadFailed"));
  }
}
</script>

<template>
  <article class="recent-card">
    <ProjectCover
      :asset-id="mediaId"
      @click="emit('open')"
    >
      <span v-if="hasKnownType" class="recent-card__type">
        <YmIcon :name="primaryTypeIcon" :size="13" />
        {{ primaryTypeLabel }}
      </span>
      <YmBadge class="recent-card__status" solid :tone="statusTone">
        {{ statusLabel }}
      </YmBadge>

      <span
        class="recent-card__pill recent-card__pill--date"
        :title="`${t('workbench.card.updated')} ${formatDate(project.updatedAt)}`"
      >
        <bdi dir="ltr">{{ formatDate(project.createdAt) }}</bdi>
      </span>
      <span v-if="durationMs" class="recent-card__pill recent-card__pill--duration">
        <YmIcon name="play-round" :size="11" />
        <bdi dir="ltr">{{ formatDuration(durationMs) }}</bdi>
      </span>

      <button
        v-if="!isProducing && previewTabs.length"
        type="button"
        class="recent-card__play"
        :aria-label="productPreviewTitle"
        @click.stop="openProductPreview"
      >
        <YmIcon name="play" :size="28" />
      </button>

      <div
        v-if="isProducing"
        class="recent-card__producing"
      >
        <span
          class="recent-card__producing-ring"
          aria-hidden="true"
        ></span>
        <p class="recent-card__producing-text">
          {{ producingText }}
        </p>
      </div>
    </ProjectCover>

    <div class="recent-card__body" @click="emit('open')">
      <div class="recent-card__title-row">
        <span class="recent-card__id-pill" :title="project.episodeId || project.id">
          {{ t("workbench.card.id") }}:{{ displayId }}
        </span>
        <button
          type="button"
          class="recent-card__name"
          :title="project.name"
          @click="emit('open')"
        >{{ project.name }}</button>
      </div>

      <div class="recent-card__info">
        <div class="recent-card__detail recent-card__detail--full">
          <span class="recent-card__detail-label">{{ t("workbench.card.assets") }}：</span>
          <span class="recent-card__detail-value" :title="materialText"><bdi dir="ltr">{{ materialText }}</bdi></span>
        </div>
        <div
          v-if="languageCountRow"
          class="recent-card__detail recent-card__detail--full"
          data-testid="recent-card-lang-count"
        >
          <span class="recent-card__detail-label">{{ languageCountRow.label }}：</span>
          <span class="recent-card__detail-value">{{ languageCountRow.value }}</span>
        </div>
        <div
          v-for="row in packedDetails"
          :key="row.key"
          class="recent-card__detail"
          :class="{ 'recent-card__detail--full': row.full }"
        >
          <span class="recent-card__detail-label">{{ t(row.labelKey) }}：</span>
          <span
            class="recent-card__detail-value"
            :class="{ 'recent-card__detail-value--warning': row.warning }"
            :title="row.value"
          ><bdi>{{ row.value }}</bdi></span>
        </div>
        <div
          v-if="targetLangChips.length"
          class="recent-card__detail recent-card__detail--full recent-card__detail--languages"
        >
          <span class="recent-card__detail-label">{{ t(targetRowLabelKey) }}：</span>
          <span class="recent-card__lang-list">
            <span v-for="lang in targetLangChips" :key="lang.code" class="recent-card__lang-chip">
              {{ lang.label }}
            </span>
          </span>
        </div>
        <p v-if="showFailure" class="recent-card__failure" role="status">
          <YmIcon name="alert" :size="13" />
          <span class="recent-card__failure-text" :title="failureText">{{ failureText }}</span>
        </p>
      </div>

      <p v-if="fileNoticeText" class="file-notice" role="status"><bdi>{{ fileNoticeText }}</bdi></p>
      <div
        class="recent-card__foot"
        :class="{ 'recent-card__foot--split': collapseActions }"
        @click.stop
        @keydown.stop
      >
        <template v-if="collapseActions">
          <div class="recent-card__foot-main">
            <YmButton
              v-if="showRetry"
              size="sm"
              variant="ghost"
              class="recent-card__retry"
              :title="t('common.retry')"
              @click="emit('retry')"
            >
              {{ t("common.retry") }}
            </YmButton>
            <YmButton
              v-if="showCorrect"
              size="sm"
              variant="ghost"
              class="recent-card__enter"
              :title="t('projects.correct')"
              @click="emit('correct')"
            >
              {{ t("projects.correct") }}
            </YmButton>
            <YmButton
              v-if="downloadItems.length"
              size="sm"
              variant="ghost"
              class="recent-card__download"
              :title="t('workbench.card.download')"
              :aria-label="t('workbench.card.download')"
              @click="openDownload"
            >
              {{ t("workbench.card.download") }}
            </YmButton>
          </div>
          <div
            ref="moreRoot"
            class="recent-card__more-wrap"
            @keydown.esc="moreOpen = false"
          >
            <YmButton
              size="sm"
              variant="ghost"
              icon="more"
              class="recent-card__more"
              :title="moreLabel"
              :aria-label="moreLabel"
              aria-haspopup="menu"
              :aria-expanded="moreOpen"
              @click="toggleMore"
            />
            <div v-if="moreOpen" class="recent-card__more-menu" role="menu">
              <button
                type="button"
                role="menuitem"
                class="recent-card__more-item"
                @click="renameFromMore"
              >
                <YmIcon name="edit" :size="14" />
                <span>{{ t("common.edit") }}</span>
              </button>
              <button
                type="button"
                role="menuitem"
                class="recent-card__more-item recent-card__more-item--danger"
                :disabled="isDeleteBlocked"
                @click="deleteFromMore"
              >
                <YmIcon name="trash" :size="14" />
                <span>{{ t("common.delete") }}</span>
              </button>
            </div>
          </div>
        </template>
        <template v-else>
          <YmButton
            v-if="showRetry"
            size="sm"
            variant="ghost"
            class="recent-card__retry"
            :title="t('common.retry')"
            @click="emit('retry')"
          >
            {{ t("common.retry") }}
          </YmButton>
          <YmButton
            v-if="showCorrect"
            size="sm"
            variant="ghost"
            class="recent-card__enter"
            :title="t('projects.correct')"
            @click="emit('correct')"
          >
            {{ t("projects.correct") }}
          </YmButton>
          <YmButton
            v-if="downloadItems.length"
            size="sm"
            variant="ghost"
            class="recent-card__download"
            :title="t('workbench.card.download')"
            :aria-label="t('workbench.card.download')"
            @click="openDownload"
          >
            {{ t("workbench.card.download") }}
          </YmButton>
          <YmButton
            size="sm"
            variant="ghost"
            class="recent-card__rename"
            :title="t('projects.rename.action')"
            @click="emit('rename')"
          >
            {{ t("common.edit") }}
          </YmButton>
          <YmButton
            size="sm"
            variant="ghost"
            class="recent-card__delete"
            :title="t('common.delete')"
            :disabled="isDeleteBlocked"
            @click="requestDelete"
          >
            {{ t("common.delete") }}
          </YmButton>
        </template>
      </div>
    </div>

    <YmDialog
      :model-value="downloadDialogOpen"
      :title="t('workbench.card.downloadTitle')"
      @update:model-value="closeDownloadDialog"
    >
      <div class="download-list">
        <section
          v-for="section in downloadSections"
          :key="section.category"
          class="download-category"
          :data-category="section.category"
          :data-testid="`card-download-category-${section.category}`"
        >
          <h4 class="file-category-heading download-category__head">
            <span class="file-category-heading__icon">
              <YmIcon :name="FILE_CATEGORY_ICON[section.category]" :size="14" />
            </span>
            <span class="file-category-heading__label">{{ t(section.labelKey) }}</span>
            <span class="file-category-heading__count">{{ downloadSectionCount(section) }}</span>
          </h4>
          <div class="download-category__items">
            <button
              v-for="item in section.items"
              :key="item.asset.id"
              type="button"
              class="download-row"
              @click="downloadOne(item)"
            >
              <YmIcon
                :name="item.group === 'video' ? 'film' : item.group === 'audio' ? 'volume' : 'subtitles'"
                :size="16"
              />
              <span class="download-row__main">
                <span class="download-row__label"><bdi dir="auto">{{ item.label }}</bdi></span>
                <span class="download-row__name" :title="item.filename"><bdi dir="auto">{{ item.filename }}</bdi></span>
              </span>
              <span class="download-row__ext mono"><bdi dir="ltr">{{ item.extension }}</bdi></span>
            </button>
            <button
              v-if="section.category === 'dubbing' && sliceDownloadItems.length"
              type="button"
              class="download-row download-row--folder"
              data-testid="card-dub-slice-folder"
              @click="openSliceDialog"
            >
              <YmIcon name="folder" :size="16" />
              <span class="download-row__main">
                <span class="download-row__label">
                  {{ t("workbench.card.dl.dubSliceFolder", { count: sliceDownloadItems.length }) }}
                </span>
              </span>
              <span v-if="sliceDownloadItems[0]" class="download-row__ext mono">
                <bdi dir="ltr">{{ sliceDownloadItems[0].extension }}</bdi>
              </span>
            </button>
          </div>
        </section>
      </div>
      <template #footer="{ close }">
        <YmButton variant="secondary" @click="close">{{ t("common.close") }}</YmButton>
      </template>
    </YmDialog>

    <YmDialog
      :model-value="sliceDialogOpen"
      :title="t('workbench.card.dl.dubSliceFolder', { count: sliceDownloadItems.length })"
      @update:model-value="sliceDialogOpen = $event"
    >
      <div class="download-list">
        <button
          v-for="item in sliceDownloadItems"
          :key="item.asset.id"
          type="button"
          class="download-row"
          :data-testid="`card-download-slice-${item.asset.id}`"
          @click="downloadOne(item)"
        >
          <YmIcon name="volume" :size="16" />
          <span class="download-row__main">
            <span class="download-row__label"><bdi dir="auto">{{ item.label }}</bdi></span>
            <span class="download-row__name" :title="item.filename"><bdi dir="auto">{{ item.filename }}</bdi></span>
          </span>
          <span class="download-row__ext mono"><bdi dir="ltr">{{ item.extension }}</bdi></span>
        </button>
      </div>
      <template #footer="{ close }">
        <YmButton variant="secondary" @click="close">{{ t("common.close") }}</YmButton>
      </template>
    </YmDialog>

    <YmDialog
      size="lg"
      :model-value="productPreviewOpen"
      :title="productPreviewTitle"
      @update:model-value="closeProductPreview"
    >
      <div class="product-preview">
        <div
          v-if="previewSections.length > 1"
          class="file-category-nav"
          role="tablist"
          :aria-label="t('workbench.card.preview')"
        >
          <button
            v-for="section in previewSections"
            :key="section.category"
            type="button"
            role="tab"
            class="file-category-chip"
            :class="{ 'is-active': activePreviewSection?.category === section.category }"
            :aria-selected="activePreviewSection?.category === section.category"
            :data-testid="`product-preview-category-${section.category}`"
            @click="selectPreviewCategory(section)"
          >
            <YmIcon :name="FILE_CATEGORY_ICON[section.category]" :size="14" />
            <span>{{ t(section.labelKey) }}</span>
            <span class="file-category-chip__count">{{ section.items.length }}</span>
          </button>
        </div>
        <div
          v-if="activePreviewItems.length"
          class="product-preview__tabs"
          :class="{ 'has-category-nav': previewSections.length > 1 }"
          role="tablist"
          :aria-label="activePreviewSection ? t(activePreviewSection.labelKey) : undefined"
        >
          <button
            v-for="item in activePreviewItems"
            :key="item.asset.id"
            type="button"
            role="tab"
            class="product-preview__tab"
            :class="{ 'is-active': activeProductId === item.asset.id }"
            :aria-selected="activeProductId === item.asset.id"
            :title="item.filename"
            @click="selectProduct(item)"
          >
            <bdi dir="auto">{{ item.previewLabel }}</bdi>
          </button>
        </div>
        <div v-if="activeProduct" class="asset-preview">
          <video
            v-if="activeProduct.asset.type === 'video'"
            :src="assetContentUrl(activeProduct.asset.id)"
            controls
            autoplay
            @error="productPreviewFailed"
          ></video>
          <audio
            v-else-if="
              activeProduct.asset.type === 'audio' ||
              activeProduct.asset.type === 'audio_track'
            "
            :src="assetContentUrl(activeProduct.asset.id)"
            controls
            autoplay
            @error="productPreviewFailed"
          ></audio>
          <img
            v-else-if="activeProduct.asset.type === 'image'"
            :src="assetContentUrl(activeProduct.asset.id)"
            alt=""
            @error="productPreviewFailed"
          />
          <pre v-else-if="activeProduct.asset.type === 'subtitle'">{{ productText || t("common.loading") }}</pre>
          <p v-if="productErrorText" class="asset-preview__error"><bdi>{{ productErrorText }}</bdi></p>
        </div>
        <p v-else class="file-empty">{{ t("workbench.card.previewEmpty") }}</p>
      </div>
      <template #footer="{ close }">
        <YmButton variant="secondary" @click="close">{{ t("common.close") }}</YmButton>
      </template>
    </YmDialog>

  </article>
</template>

<style scoped>
.recent-card {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border-radius: 14px;
  border: 1px solid var(--color-border);
  background: var(--color-surface);
  box-shadow: var(--shadow-sm);
  cursor: pointer;
  transform-origin: center;
  transition:
    transform var(--motion-duration-base) var(--motion-ease-out),
    border-color var(--motion-duration-base) var(--motion-ease-out),
    box-shadow var(--motion-duration-base) var(--motion-ease-out);
}
.recent-card:hover {
  transform: translateY(-1px);
  border-color: var(--color-border-strong);
  box-shadow: var(--shadow-md);
}
.recent-card:active {
  transform: translateY(0) scale(0.995);
}
/* 卡片宿主限制封面高度：ProjectCover 仍按 16:9 取帧并以 cover 裁切，
   这里只压缩卡片内展示高度，避免宽卡把底部操作挤出首屏。 */
.recent-card :deep(.project-cover) {
  height: 160px;
}
.recent-card__type {
  position: absolute;
  top: 10px;
  left: 10px;
  z-index: 5;
  pointer-events: none;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  max-width: calc(100% - 90px);
  padding: 6px 10px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  border-radius: var(--radius-pill);
  background: color-mix(in srgb, var(--color-primary) 82%, transparent);
  color: var(--color-on-primary);
  font-size: 11px;
  font-weight: 500;
  line-height: 1.25;
  backdrop-filter: blur(6px);
}
.recent-card__status {
  position: absolute;
  top: 10px;
  right: 10px;
  /* 制作中遮罩 z-index: 3；状态标签必须始终置顶。 */
  z-index: 6;
}
.recent-card__body {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 8px;
  padding: 14px;
}
.recent-card__details {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px 12px;
  margin: 0;
}
.recent-card__details > div {
  display: flex;
  align-items: baseline;
  gap: 6px;
  min-width: 0;
}
.recent-card__details dt {
  flex: none;
  color: var(--color-text-faint);
  font-size: 10px;
  line-height: 1.3;
  white-space: nowrap;
}
.recent-card__details dd {
  min-width: 0;
  margin: 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  line-height: 1.4;
}
.recent-card__detail-wide {
  grid-column: 1 / -1;
}
.recent-card__foot {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 4px 8px;
  margin-top: auto;
  padding-top: var(--space-2);
  border-top: 1px solid var(--color-border);
  min-width: 0;
}
.recent-card__foot--split {
  justify-content: flex-end;
  flex-wrap: nowrap;
}
.recent-card__foot-main {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 8px;
  min-width: 0;
}
.recent-card__foot :deep(.ym-btn--sm) {
  padding: 0 4px;
}
.recent-card__rename {
  color: var(--color-text-muted);
}
.recent-card__rename:hover:not(:disabled) {
  background: var(--color-surface-2);
  color: var(--color-text);
}
.recent-card__delete {
  color: var(--color-error-strong);
}
.recent-card__delete:hover:not(:disabled) {
  background: var(--color-error-soft);
  color: var(--color-error-strong);
}
.recent-card__more-wrap {
  position: relative;
  display: inline-flex;
}
.recent-card__more {
  width: var(--control-height-sm);
  padding: 0;
}
.recent-card__more-menu {
  position: absolute;
  right: 0;
  bottom: calc(100% + 6px);
  z-index: 30;
  min-width: 132px;
  padding: 4px;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface);
  box-shadow: var(--shadow-popover);
}
.recent-card__more-item {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  width: 100%;
  padding: 7px 10px;
  border-radius: var(--radius-sm);
  color: var(--color-text);
  font-size: var(--font-size-sm);
  text-align: left;
}
.recent-card__more-item:hover:not(:disabled) {
  background: var(--color-surface-2);
}
.recent-card__more-item--danger {
  color: var(--color-error-strong);
}
.recent-card__more-item--danger:hover:not(:disabled) {
  background: var(--color-error-soft);
}
.recent-card__more-item:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.recent-card__enter {
  color: var(--color-primary-ink);
}
.recent-card__enter:hover:not(:disabled) {
  background: var(--color-primary-soft);
  color: var(--color-primary-ink);
}
.download-list {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  max-height: 58vh;
  padding-inline-end: 2px;
  overflow-y: auto;
}
.download-category {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.download-category__head {
  padding: 0 2px var(--space-1);
}
.download-category__items {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.download-row {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  padding: 9px 10px;
  border-radius: var(--radius-md);
  text-align: start;
}
.download-row:hover {
  background: var(--color-surface-2);
}
.download-row--folder {
  background: var(--color-surface-2);
}
.download-row--folder .download-row__label {
  font-weight: 600;
}
.download-row__main {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
}
.download-row__label {
  min-width: 0;
  color: var(--color-text);
  font-size: var(--font-size-sm);
  /* 长无空格文件名（导入原名）在名称列内换行，不能横向盖住扩展名列。 */
  overflow-wrap: anywhere;
  word-break: break-word;
}
.download-row__name {
  overflow: hidden;
  color: var(--color-text-faint);
  font-size: 10px;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.download-row__ext {
  flex: none;
  color: var(--color-text-faint);
  font-size: 10px;
}
.file-empty {
  margin: 0;
  color: var(--color-text-faint);
  font-size: var(--font-size-sm);
}
.file-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
  max-height: 52vh;
  margin: 0;
  padding: 0;
  overflow-y: auto;
  list-style: none;
}
.file-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 0;
  border-bottom: 1px solid var(--color-border);
}
.file-row:last-child {
  border-bottom: none;
}
.file-row__icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  flex: none;
  border-radius: 8px;
  background: var(--color-primary-soft);
  color: var(--color-primary);
}
.file-row__main {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.file-row__name {
  color: var(--color-text);
  font-size: var(--font-size-sm);
  font-weight: 500;
}
.file-row__meta {
  color: var(--color-text-faint);
  font-size: 10px;
}
.file-row__actions {
  display: flex;
  flex: none;
  align-items: center;
  gap: 2px;
}
.file-notice {
  margin: var(--space-2) 0 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
}
.recent-card__failure {
  display: flex;
  align-items: flex-start;
  gap: var(--space-1);
  margin: var(--space-2) 0 0;
  color: var(--color-error-strong);
  font-size: var(--font-size-xs);
  line-height: 1.4;
}
.product-preview {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
.product-preview__tabs {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
}
.product-preview__tabs.has-category-nav {
  padding-top: var(--space-2);
  border-top: 1px solid var(--color-border);
}
.product-preview__tab {
  padding: 4px 10px;
  border-radius: var(--radius-pill);
  background: var(--color-surface-2);
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
}
.product-preview__tab:hover {
  color: var(--color-primary);
}
.product-preview__tab.is-active {
  background: var(--color-primary-soft);
  color: var(--color-primary);
}
.asset-preview {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}
.asset-preview video {
  width: 100%;
  aspect-ratio: 16 / 9;
  border-radius: var(--radius-md);
  background: var(--color-media);
}
.asset-preview audio {
  width: 100%;
}
.asset-preview img {
  width: 100%;
  border-radius: var(--radius-md);
}
.asset-preview pre {
  max-height: 52vh;
  margin: 0;
  overflow: auto;
  padding: var(--space-3);
  border-radius: var(--radius-md);
  background: var(--color-surface-2);
  color: var(--color-text);
  font-size: var(--font-size-xs);
  line-height: 1.55;
  white-space: pre-wrap;
  word-break: break-word;
}
.asset-preview__error {
  margin: 0;
  color: var(--color-error-strong);
  font-size: var(--font-size-sm);
}
.recent-card__pill {
  position: absolute;
  bottom: 8px;
  z-index: 5;
  pointer-events: none;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  gap: 4px;
  border-radius: var(--radius-pill);
  background: rgba(0, 0, 0, 0.35);
  color: var(--color-on-primary);
  font-size: var(--font-size-xs);
  line-height: 1.5;
  backdrop-filter: blur(4px);
}
.recent-card__pill--date {
  left: 8px;
}
.recent-card__pill--duration {
  right: 8px;
}
.recent-card__play {
  position: absolute;
  top: 50%;
  left: 50%;
  z-index: 4;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 58px;
  height: 58px;
  padding: 0 0 0 3px;
  border: 1px solid rgba(255, 255, 255, 0.34);
  border-radius: 50%;
  background: rgba(12, 16, 24, 0.48);
  color: rgba(255, 255, 255, 0.96);
  box-shadow:
    0 10px 24px rgba(0, 0, 0, 0.26),
    inset 0 1px 0 rgba(255, 255, 255, 0.22);
  backdrop-filter: blur(10px) saturate(1.15);
  opacity: 1;
  cursor: pointer;
  transform: translate(-50%, -50%) scale(1);
  transition:
    transform var(--motion-duration-base) var(--motion-ease-out),
    background var(--motion-duration-base) var(--motion-ease-out),
    border-color var(--motion-duration-base) var(--motion-ease-out),
    box-shadow var(--motion-duration-base) var(--motion-ease-out);
}
.recent-card__play :deep(svg) {
  filter: drop-shadow(0 2px 4px rgba(0, 0, 0, 0.28));
}
.recent-card__play:hover {
  border-color: rgba(255, 255, 255, 0.55);
  background: rgba(12, 16, 24, 0.64);
  box-shadow:
    0 12px 28px rgba(0, 0, 0, 0.32),
    inset 0 1px 0 rgba(255, 255, 255, 0.28);
  transform: translate(-50%, -50%) scale(1.06);
}
.recent-card__play:focus-visible {
  outline: none;
  box-shadow: var(--focus-ring);
}
.recent-card__producing {
  position: absolute;
  inset: 0;
  z-index: 3;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  background: linear-gradient(
    160deg,
    rgba(0, 22, 56, 0.55) 0%,
    rgba(0, 30, 80, 0.65) 50%,
    rgba(0, 18, 50, 0.75) 100%
  );
  backdrop-filter: blur(2px);
}
.recent-card__producing::before {
  content: "";
  position: absolute;
  inset: -20%;
  background: radial-gradient(
    circle at 50% 45%,
    color-mix(in srgb, var(--color-primary) 45%, transparent) 0%,
    transparent 62%
  );
  opacity: 0.35;
  pointer-events: none;
  z-index: -1;
  animation: card-ambient var(--motion-duration-ambient) var(--motion-ease-out) infinite;
}
.recent-card__producing-ring {
  position: relative;
  width: 44px;
  height: 44px;
  border-radius: 50%;
  border: 3px solid rgba(255, 255, 255, 0.25);
  border-top-color: #fff;
  animation: card-spin var(--motion-duration-spin) linear infinite;
}
@keyframes card-spin {
  to {
    transform: rotate(360deg);
  }
}
@keyframes card-ambient {
  0%,
  100% {
    opacity: 0.25;
  }
  50% {
    opacity: 0.65;
  }
}
@media (prefers-reduced-motion: reduce) {
  .recent-card__producing::before {
    animation: none;
    opacity: 0.45;
  }
}
.recent-card__producing-text {
  max-width: 100%;
  padding: 0 12px;
  color: #fff;
  font-size: var(--font-size-xs);
  font-weight: 500;
  line-height: 1.45;
  text-align: center;
}
.recent-card__title-row {
  display: flex;
  /* ID 胶囊对齐标题第一行，而不是在两行标题中垂直居中。 */
  align-items: flex-start;
  gap: var(--space-2);
  min-width: 0;
}
.recent-card__id-pill {
  flex: none;
  margin-top: 1px;
  padding: 1px 6px;
  border: 1px solid var(--color-border-strong);
  border-radius: var(--radius-sm);
  background: var(--color-surface-2);
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  line-height: 1.5;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.recent-card__name {
  display: -webkit-box;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  flex: 1;
  min-width: 0;
  overflow: hidden;
  padding: 0;
  border: none;
  background: transparent;
  font-size: var(--font-size-md);
  font-weight: 600;
  color: var(--color-text);
  line-height: 1.4;
  text-align: start;
  /* 名称含长无空格词时在卡片列内换行，不能被标题行撑出横向溢出。 */
  overflow-wrap: anywhere;
  word-break: break-word;
}
.recent-card__name:hover {
  color: var(--color-primary);
}
.recent-card__body {
  cursor: pointer;
}
.recent-card__detail--id {
  flex-basis: 100%;
}
.recent-card__detail--id .recent-card__detail-label,
.recent-card__detail--id .recent-card__detail-value {
  font-size: 10px;
}
.recent-card__info {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 16px;
}
.recent-card__detail {
  display: inline-flex;
  align-items: baseline;
  flex: 0 0 auto;
  gap: 2px;
  min-width: 0;
  max-width: 100%;
  white-space: nowrap;
}
.recent-card__detail--full {
  flex-basis: 100%;
}
.recent-card__detail-label {
  flex: 0 1 auto;
  min-width: 0;
  overflow: hidden;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
  line-height: 1.55;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.recent-card__detail-value {
  min-width: 0;
  overflow: hidden;
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  line-height: 1.55;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.recent-card__detail-value--warning {
  color: var(--color-warning-strong);
}
.recent-card__detail--languages {
  align-items: center;
  white-space: normal;
}
.recent-card__lang-list {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 6px;
}
.recent-card__lang-chip {
  display: inline-flex;
  align-items: center;
  min-height: 20px;
  max-width: 100%;
  padding: 0 6px;
  border: 1px solid color-mix(in srgb, var(--color-primary) 20%, transparent);
  border-radius: var(--radius-sm);
  background: color-mix(in srgb, var(--color-primary) 6%, var(--color-surface));
  color: var(--color-primary-ink);
  font-size: var(--font-size-xs);
  font-weight: 500;
  line-height: 18px;
  white-space: nowrap;
}
.dl-menu {
  position: relative;
}
.dl-menu__trigger {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 8px;
  border: none;
  border-radius: var(--radius-md);
  background: transparent;
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
  transition: color var(--motion-duration-snap) var(--motion-ease-out), background var(--motion-duration-snap) var(--motion-ease-out);
}
.dl-menu__trigger:hover:not(:disabled) {
  background: var(--color-surface-2);
  color: var(--color-text);
}
.dl-menu__trigger:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.dl-menu__panel {
  position: absolute;
  bottom: calc(100% + 6px);
  right: 0;
  z-index: 40;
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 180px;
  max-height: 280px;
  overflow-y: auto;
  padding: var(--space-2);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-lg);
  background: var(--color-surface);
  box-shadow: var(--shadow-lg);
}
.dl-menu--download .dl-menu__panel {
  right: auto;
  left: 0;
  width: 200px;
}
.dl-menu__item {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 7px 10px;
  border-radius: var(--radius-md);
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
  text-align: start;
}
.dl-menu__item:hover {
  background: var(--color-surface-2);
  color: var(--color-text);
}
.dl-menu__item--all {
  margin-bottom: 2px;
  border-bottom: 1px solid var(--color-border);
  border-radius: var(--radius-md) var(--radius-md) 0 0;
  color: var(--color-primary);
  font-weight: 500;
}
.dl-menu__ext {
  margin-inline-start: auto;
  color: var(--color-text-faint);
  font-size: 10px;
}
.dl-menu__item--danger {
  color: var(--color-error-strong);
}
.dl-menu__item--danger:hover {
  background: var(--color-error-soft);
  color: var(--color-error-strong);
}
.dl-menu__item:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.dl-menu__item:disabled:hover {
  background: transparent;
  color: var(--color-error-strong);
}
.dl-menu__empty {
  margin: 0;
  padding: var(--space-2);
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
}
</style>
