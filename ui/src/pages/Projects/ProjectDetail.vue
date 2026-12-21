<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api, apiMode } from "@/api";
import { formatBytes, formatDate, formatDuration, getLocale, t, tCount } from "@/i18n";
import {
  fallbackErrorNotice,
  messageNotice,
  renderNotice,
  type SafeNotice,
} from "@/i18n/notice";
import {
  projectStatusBucket,
  type ProjectStatusBucket,
} from "@/domain/projects";
import {
  correctionCapabilities,
  hasCorrectionEntry,
} from "@/domain/correction";
import { runnerWaitingMessageKey, type Tone } from "@/domain/status";
import { artifactLanguageName, displayLanguageName } from "@/domain/languages";
import { evaluateAccess } from "@/domain/capabilityAccess";
import type {
  Asset,
  AssetStatus,
  AssetType,
  ExportRecord,
  SubtitleTrack,
  Task,
  WorkflowRun,
} from "@/domain/types";
import {
  artifactDisplayName,
  buildProjectDownloadItems,
  FILE_CATEGORY_ICON,
  FILE_CATEGORY_LABEL_KEY,
  FILE_CATEGORY_ORDER,
  fileCategoryOf,
  fileSafe,
  type FileCategory,
} from "@/components/projectCardFiles";
import PageHeader from "@/components/layout/PageHeader.vue";
import YmBadge from "@/components/ui/YmBadge.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmCard from "@/components/ui/YmCard.vue";
import YmDialog from "@/components/ui/YmDialog.vue";
import YmEmpty from "@/components/ui/YmEmpty.vue";
import YmNotice from "@/components/ui/YmNotice.vue";
import YmIcon from "@/components/ui/YmIcon.vue";
import YmBackButton from "@/components/ui/YmBackButton.vue";
import YmStats, { type StatItem } from "@/components/ui/YmStats.vue";
import { useProjectsStore } from "@/stores/projects";
import { useCapabilitiesStore } from "@/stores/capabilities";
import { useRuntimeStore } from "@/stores/runtime";

const route = useRoute();
const router = useRouter();
const projects = useProjectsStore();
const caps = useCapabilitiesStore();
const runtime = useRuntimeStore();

// 桌面桥存在时“打开项目目录”交给系统文件管理器；浏览器 mock 保留提示。
const desktopApi = typeof window !== "undefined" ? window.yaomu?.api : undefined;

const error = ref<SafeNotice | null>(null);
const notice = ref<SafeNotice | null>(null);
const errorText = computed(() => renderNotice(error.value));
const noticeText = computed(() => renderNotice(notice.value));
let noticeTimer: number | undefined;

const projectId = computed<string>(() => String(route.params.id ?? ""));
const exports = ref<ExportRecord[]>([]);
const project = computed(() =>
  projects.current && projects.current.id === projectId.value ? projects.current : null,
);
const totalDuration = computed<number>(() =>
  (project.value?.assets ?? []).reduce((sum, asset) => sum + (asset.meta?.durationMs ?? 0), 0),
);
const correctionCaps = computed(() =>
  correctionCapabilities(project.value?.runs, project.value?.tracks),
);

/** 详情页只按 updatedAt 取最新 Run，不在前端另建业务状态。 */
const latestRun = computed<WorkflowRun | undefined>(() => {
  const runs = project.value?.runs ?? [];
  if (!runs.length) return undefined;
  return [...runs].sort((a, b) => b.updatedAt.localeCompare(a.updatedAt))[0];
});


const projectTypeKey = computed(() => runTypeKey(latestRun.value));
const projectTypeLabel = computed(() => t(`workbench.type.${projectTypeKey.value}`));

/** 人工校正入口只对已完成（含待审核，显示为已完成）且有对应能力的项目开放。 */
const correctionAvailable = computed(() => {
  const status = latestRun.value?.status;
  return (
    (status === "WAITING_REVIEW" || status === "SUCCEEDED") &&
    hasCorrectionEntry(correctionCaps.value)
  );
});

/** 项目状态固定四态，与卡片一致；Run 细节（节点/审核）仍用运行态标签。 */
const STATUS_BUCKET_TONES: Record<ProjectStatusBucket, Tone> = {
  pending: "neutral",
  running: "info",
  completed: "success",
  failed: "error",
};
const statusBucket = computed(() => projectStatusBucket(latestRun.value?.status));

/**
 * 失败/部分成功/取消 Run 提供「重新创建」；RUNNING 但已有失败任务且无可用
 * 原地修复时也提供，避免陈旧冻结输入把项目永久卡在“制作中”。
 */
const canRecreate = computed(() => {
  const status = latestRun.value?.status;
  if (!status) return false;
  if (["FAILED", "PARTIAL", "CANCELED"].includes(status)) return true;
  return (
    ["RUNNING", "PAUSE_REQUESTED", "PAUSED"].includes(status) &&
    runTasks.value.some((task) => task.status === "FAILED")
  );
});
const recreateRoute = computed(() => TOOL_ROUTES[runTypeKey(latestRun.value)] ?? "/pipeline/new");
function recreate(): void {
  void router.push(recreateRoute.value);
}

/** 运行中的最新 Run 若任务在等执行器或已中断，提供明确原因与可执行动作。 */
const runTasks = ref<Task[]>([]);
const retryBusy = ref("");
const retryError = ref<SafeNotice | null>(null);
const retryErrorText = computed(() => renderNotice(retryError.value));
const runActive = computed(() => {
  const status = latestRun.value?.status;
  return (
    !!status &&
    ["QUEUED", "RUNNING", "PAUSE_REQUESTED", "PAUSED", "WAITING_REVIEW"].includes(status)
  );
});
const waitingTask = computed(() =>
  runTasks.value.find((task) => task.status === "WAITING_RESOURCE"),
);
const retryableTask = computed(() =>
  runTasks.value.find(
    (task) =>
      (task.status === "FAILED" || task.status === "INTERRUPTED" || task.status === "PAUSED") &&
      // action_ids 是 Core 的安全重试提示；clone 时间轴等不可原地重试的失败
      // 不会带 retry_task，避免 UI 诱导用户做注定失败的点击。
      (task.error?.retryable || task.error?.actionIds.includes("retry_task")),
  ),
);

/** 历史 asr_ocr 全流程 05 缺 OCR positions：项目重试会重新执行 04 提取恢复。 */
const recoverableErasePositions = computed(
  () =>
    latestRun.value?.params?.extractMode === "asr_ocr" &&
    runTasks.value.some(
      (task) =>
        task.nodeKey === "05_erase" &&
        task.status === "FAILED" &&
        task.error?.messageKey === "task.erase_positions_missing",
    ),
);

/** FAILED/PARTIAL 且有可重试失败任务或可恢复的 05 positions 失败时可原地重开最新 Run。 */
const canRetryRun = computed(() => {
  const status = latestRun.value?.status;
  return (
    (status === "FAILED" || status === "PARTIAL") &&
    (retryableTask.value !== undefined || recoverableErasePositions.value)
  );
});
const latestFailedTask = computed(() => {
  const failed = [...runTasks.value].filter(
    (task) => task.status === "FAILED" && task.error?.messageKey,
  );
  // 08 的 mix_plan_invalid 常是上游媒体/翻译失败的合成占位，摘要优先展示根因。
  const upstream = failed.filter((task) => task.nodeKey !== "08_mix");
  const pool = upstream.length ? upstream : failed;
  return pool.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt))[0];
});
const retryRunBusy = ref(false);

async function loadRunTasks(runId: string | undefined): Promise<void> {
  if (!runId) {
    runTasks.value = [];
    return;
  }
  try {
    const page = await api.listTasks({ runId, limit: 200 });
    if (latestRun.value?.id !== runId) return;
    runTasks.value = page.items;
  } catch {
    // 任务读回失败不改变项目事实；下一次刷新或事件会补上。
  }
}

watch(
  [() => latestRun.value?.id, () => project.value?.updatedAt],
  () => {
    void loadRunTasks(latestRun.value?.id);
  },
  { immediate: true },
);

async function retryTask(task: Task): Promise<void> {
  retryBusy.value = task.id;
  retryError.value = null;
  try {
    await api.retryTask(task.id);
    await loadProject(projectId.value);
    await loadRunTasks(latestRun.value?.id);
  } catch (value) {
    retryError.value = fallbackErrorNotice(value, "projectDetail.loadError");
  } finally {
    retryBusy.value = "";
  }
}

/** 项目级原地重试：FAILED/PARTIAL 重开最新 Run，只重派失败任务。 */
async function retryRun(): Promise<void> {
  if (retryRunBusy.value) return;
  retryRunBusy.value = true;
  retryError.value = null;
  try {
    await api.retryProject(projectId.value);
    await loadProject(projectId.value);
    await loadRunTasks(latestRun.value?.id);
  } catch (value) {
    retryError.value = fallbackErrorNotice(value, "projectDetail.loadError");
  } finally {
    retryRunBusy.value = false;
  }
}

function openModels(): void {
  void router.push("/settings/models");
}
const statusTone = computed(() => STATUS_BUCKET_TONES[statusBucket.value]);
const statusLabel = computed(() => t(`projects.filter.status.${statusBucket.value}`));
const hasKnownType = computed(() => projectTypeKey.value !== "project");

/**
 * 跨 Run 重跑可能生成内容完全相同的非字幕产物（如分离音轨）；按 role/lang/type/sha256
 * 只展示最新一份，避免详情页出现重复的“人声/背景音”历史版本。字幕版本仍全部保留。
 */
const displayAssets = computed<Asset[]>(() => {
  const all = project.value?.assets ?? [];
  const newest = new Map<string, Asset>();
  const dedupeKey = (asset: Asset): string | null => {
    if (!asset.runId || !asset.sha256) return null;
    if (asset.type === "subtitle" || asset.role?.endsWith("_subtitle")) return null;
    return `${asset.role ?? ""}|${asset.language ?? ""}|${asset.type}|${asset.sha256}`;
  };
  for (const asset of all) {
    const key = dedupeKey(asset);
    if (!key) continue;
    const current = newest.get(key);
    if (
      !current ||
      asset.importedAt > current.importedAt ||
      (asset.importedAt === current.importedAt && asset.id > current.id)
    ) {
      newest.set(key, asset);
    }
  }
  return all.filter((asset) => {
    const key = dedupeKey(asset);
    return key === null || newest.get(key)?.id === asset.id;
  });
});

const projectStats = computed<StatItem[]>(() => {
  const current = project.value;
  const items: StatItem[] = [
    { value: displayAssets.value.length, label: t("projectDetail.summary.assets") },
    { value: current?.tracks.length ?? 0, label: t("projectDetail.summary.tracks") },
  ];
  // 无 Run 时不展示恒为 0 的运行统计。
  if (current?.runs.length) {
    items.push({ value: current.runs.length, label: t("projectDetail.summary.runs") });
  }
  items.push({
    value: formatDuration(totalDuration.value),
    label: t("projectDetail.summary.duration"),
    dir: "ltr",
  });
  return items;
});

/** run_id → 04 提取方式；原文字幕展示名与下载名都按来源区分。 */
const extractModeByRunId = computed<Record<string, string>>(() =>
  Object.fromEntries(
    (project.value?.runs ?? []).map((run) => [run.id, run.params?.extractMode ?? ""]),
  ),
);

/** 素材页命名用的任务/句段索引；配音切片能显示“第 N 句”。 */
const projectTasks = ref<Task[]>([]);
const assetTaskMap = computed<Map<string, Task>>(() => {
  const map = new Map<string, Task>();
  for (const task of projectTasks.value) {
    for (const assetId of task.artifactIds) map.set(assetId, task);
  }
  return map;
});
const segmentIndexMap = computed<Map<string, number>>(() => {
  const map = new Map<string, number>();
  for (const track of project.value?.tracks ?? []) {
    for (const revision of track.revisions) {
      revision.segments.forEach((segment, index) => {
        if (!map.has(segment.id)) map.set(segment.id, index + 1);
      });
    }
  }
  return map;
});

async function loadProjectTasks(projectId: string): Promise<void> {
  try {
    const all: Task[] = [];
    let cursor: string | undefined;
    for (let page = 0; page < 5; page += 1) {
      const result = await api.listTasks({ projectId, cursor, limit: 200 });
      all.push(...result.items);
      if (!result.nextCursor) break;
      cursor = result.nextCursor;
    }
    if (project.value?.id === projectId) projectTasks.value = all;
  } catch {
    if (project.value?.id === projectId) projectTasks.value = [];
  }
}

/** 复用卡片下载的命名/去重逻辑，详情页不另写建议文件名规则。 */
const downloadNames = computed<Map<string, string>>(() => {
  const current = project.value;
  if (!current) return new Map();
  const names = new Map(
    buildProjectDownloadItems({
      projectName: current.name,
      assets: displayAssets.value,
      extractModeByRunId: extractModeByRunId.value,
      assetTaskMap: assetTaskMap.value,
      segmentIndexMap: segmentIndexMap.value,
    }).map((item) => [item.asset.id, item.filename]),
  );
  // 详情页展示全部资产：卡片下载规则未覆盖的 ready 资产也允许另存。
  for (const asset of current.assets) {
    if (asset.status === "ready" && !names.has(asset.id)) names.set(asset.id, asset.name);
  }
  return names;
});

/** 单句配音切片单独收进“配音切片”文件夹，避免详情页素材列表被几十条切片撑乱。 */
const dubSliceAssets = computed(() =>
  displayAssets.value.filter((asset) => asset.role === "dub_audio"),
);
const primaryAssets = computed(() =>
  displayAssets.value.filter((asset) => asset.role !== "dub_audio"),
);
const dubSlicesOpen = ref(false);

interface AssetCategorySection {
  category: FileCategory;
  labelKey: string;
  assets: Asset[];
  sliceCount: number;
}

/** 详情素材按五类业务分区展示；配音切片仍折叠在配音区的文件夹行内。 */
const assetCategorySections = computed<AssetCategorySection[]>(() => {
  const sections: AssetCategorySection[] = FILE_CATEGORY_ORDER.map((category) => ({
    category,
    labelKey: FILE_CATEGORY_LABEL_KEY[category],
    assets: [],
    sliceCount: 0,
  }));
  const byCategory = new Map(sections.map((section) => [section.category, section]));
  for (const asset of primaryAssets.value) {
    byCategory.get(fileCategoryOf(asset))?.assets.push(asset);
  }
  if (dubSliceAssets.value.length) {
    const dubbing = byCategory.get("dubbing");
    if (dubbing) dubbing.sliceCount = dubSliceAssets.value.length;
  }
  return sections.filter((section) => section.assets.length > 0 || section.sliceCount > 0);
});
function assetSectionCount(section: AssetCategorySection): number {
  return section.assets.length + section.sliceCount;
}

/** 素材页展示名与下载命名同一口径；同属性历史产物重复时补序号便于区分。 */
const assetDisplayNames = computed<Map<string, string>>(() => {
  const names = new Map<string, string>();
  const seen = new Map<string, number>();
  for (const asset of displayAssets.value) {
    const label = artifactDisplayName(asset, displayAssets.value, {
      extractModeByRunId: extractModeByRunId.value,
      assetTaskMap: assetTaskMap.value,
      segmentIndexMap: segmentIndexMap.value,
    });
    const key = label.toLowerCase();
    const count = (seen.get(key) ?? 0) + 1;
    seen.set(key, count);
    names.set(asset.id, count > 1 ? `${label} (${count})` : label);
  }
  return names;
});

onMounted(() => {
  void loadProject(projectId.value);
});

watch(projectId, (id) => {
  void loadProject(id);
});

// 宿主重连：只刷新当前项目数据；重命名对话框的本地文本不重挂、不被覆盖。
let refreshedEpoch = runtime.readyEpoch;
watch(
  () => runtime.readyEpoch,
  (epoch) => {
    if (!runtime.gated || !epoch || epoch === refreshedEpoch) return;
    refreshedEpoch = epoch;
    const id = projectId.value;
    if (!id) return;
    error.value = null;
    void projects.open(id).catch((value) => {
      error.value = fallbackErrorNotice(value, "projectDetail.loadError");
    });
  },
);

onBeforeUnmount(() => {
  if (noticeTimer !== undefined) window.clearTimeout(noticeTimer);
});

async function loadProject(id: string, force = false): Promise<void> {
  if (!id) return;
  error.value = null;
  if (!force && projects.current?.id === id) return;
  try {
    await projects.open(id);
    void loadProjectTasks(id);
    await loadExports(id);
  } catch (value) {
    error.value = fallbackErrorNotice(value, "projectDetail.loadError");
  }
}

function goBack(): void {
  void router.push("/projects");
}

function openCorrection(): void {
  void router.push(`/projects/${projectId.value}/correction`);
}

/**
 * 无 Run 项目从详情继续：工具项目回到对应工具页（Run 由工具页创建），
 * 全流程/未知类型才进入流水线向导；准入隐藏时保留项目上下文回到工作台。
 */
const TOOL_ROUTES: Record<string, string> = {
  separation: "/tools/separate",
  erase: "/tools/erase",
  translate: "/tools/translate",
  extract: "/tools/extract",
  custom: "/tools/custom",
};

async function continueProject(): Promise<void> {
  const current = project.value;
  if (!current) return;
  const toolRoute = TOOL_ROUTES[runTypeKey(latestRun.value)];
  if (toolRoute) {
    await router.push(toolRoute);
    return;
  }
  if (caps.slots.length === 0) {
    try {
      await caps.load();
    } catch {
      // 能力目录不可用时保留入口：Core 预检仍是最终权威。
    }
  }
  if (evaluateAccess(caps.slots, "pipeline").level === "hidden") {
    await router.push({ path: "/", query: { project: current.id } });
    return;
  }
  try {
    await projects.open(current.id);
    await router.push(`/projects/${current.id}/pipeline`);
  } catch (value) {
    error.value = fallbackErrorNotice(value, "projectDetail.loadError");
  }
}

function flashNotice(): void {
  if (noticeTimer !== undefined) window.clearTimeout(noticeTimer);
  noticeTimer = window.setTimeout(() => {
    notice.value = null;
  }, 5000);
}

async function loadExports(id: string): Promise<void> {
  try {
    exports.value = await api.listExports(id);
  } catch {
    exports.value = [];
  }
}

function containingDirectory(filePath: string): string {
  const normalized = filePath.replace(/\\/g, "/");
  const slash = normalized.lastIndexOf("/");
  return slash > 0 ? filePath.slice(0, slash) : filePath;
}

/** 只打开用户可见的最近导出目录；无导出时按钮保持禁用。 */
const exportFolder = computed(() => {
  const completed = exports.value
    .filter((record) => record.status === "SUCCEEDED" && record.outputPath)
    .sort((left, right) => right.createdAt.localeCompare(left.createdAt));
  const outputPath = completed[0]?.outputPath;
  return outputPath ? containingDirectory(outputPath) : "";
});

async function openFolder(): Promise<void> {
  const current = project.value;
  if (!current || !exportFolder.value) return;
  if (!desktopApi) {
    notice.value = messageNotice("projectDetail.folder.mock", { name: current.name });
    flashNotice();
    return;
  }
  error.value = null;
  try {
    await desktopApi.openPath(exportFolder.value);
  } catch {
    error.value = messageNotice("projectDetail.folder.openFailed");
  }
}

function relocateFilters(asset: Asset): { name: string; extensions: string[] }[] {
  switch (asset.type) {
    case "video":
      return [{ name: "video", extensions: ["mp4", "mov", "mkv", "m4v", "webm"] }];
    case "audio":
    case "audio_track":
      return [{ name: "audio", extensions: ["mp3", "wav", "aac", "flac", "m4a", "ogg"] }];
    case "subtitle":
      return [{ name: "subtitle", extensions: ["srt", "ass"] }];
    case "image":
      return [{ name: "image", extensions: ["png", "jpg", "jpeg", "webp"] }];
    default:
      return [];
  }
}

/** 重新选择被移动/删除的源文件；Core 会校验内容摘要，防止误绑定其他文件。 */
async function relocateAsset(asset: Asset): Promise<void> {
  if (!desktopApi) {
    error.value = messageNotice("pipeline.import.relocateDesktopOnly");
    return;
  }
  error.value = null;
  notice.value = null;
  try {
    const paths = await desktopApi.selectFiles({
      title: t("pipeline.import.relocate"),
      filters: relocateFilters(asset),
    });
    if (!paths.length) return;
    await api.relocateAsset(asset.id, paths[0]);
    notice.value = messageNotice("pipeline.import.relocateSuccess");
    flashNotice();
    await loadProject(projectId.value, true);
  } catch (err) {
    error.value = fallbackErrorNotice(err, "pipeline.import.relocateFailed");
  }
}

const PREVIEW_TYPES = new Set<AssetType>(["video", "audio", "audio_track", "subtitle", "image"]);

/** 只有就绪的媒体、字幕后图片可以预览；缺失/损坏素材不提供无效预览。 */
function canPreviewAsset(asset: Asset): boolean {
  return asset.status === "ready" && asset.sizeBytes > 0 && PREVIEW_TYPES.has(asset.type);
}

function assetContentUrl(id: string): string {
  return `yaomu-asset://asset/${encodeURIComponent(id)}`;
}

const previewOpen = ref(false);
const previewAsset = ref<Asset | null>(null);
const previewText = ref("");
const previewError = ref<SafeNotice | null>(null);
const previewErrorText = computed(() => renderNotice(previewError.value));
function previewTitleForAsset(asset: Asset): string {
  if (asset.type === "subtitle") return t("workbench.card.previewSubtitle");
  if (asset.type === "audio" || asset.type === "audio_track") return t("workbench.card.previewAudio");
  if (asset.type === "video") return t("workbench.card.previewVideo");
  return t("workbench.card.preview");
}
const previewTitle = computed(() =>
  previewAsset.value ? previewTitleForAsset(previewAsset.value) : t("workbench.card.preview"),
);

function previewIcon(asset: Asset): string {
  return asset.type === "subtitle" ? "subtitles" : "play";
}

async function openAssetPreview(asset: Asset): Promise<void> {
  if (!canPreviewAsset(asset)) return;
  previewOpen.value = true;
  previewAsset.value = asset;
  previewText.value = "";
  previewError.value = null;
  if (asset.type !== "subtitle") return;
  try {
    const response = await fetch(assetContentUrl(asset.id));
    if (!response.ok) throw new Error(String(response.status));
    const text = await response.text();
    if (previewAsset.value?.id === asset.id) previewText.value = text;
  } catch {
    if (previewAsset.value?.id === asset.id) {
      previewError.value = messageNotice("workbench.card.previewFailed");
    }
  }
}

function closeAssetPreview(): void {
  previewOpen.value = false;
  previewAsset.value = null;
  previewText.value = "";
  previewError.value = null;
}

function previewFailed(): void {
  previewError.value = messageNotice("workbench.card.previewFailed");
}

/** 只有状态就绪、大小有效且命名可用的素材才允许下载。 */
function isDownloadableAsset(asset: Asset): boolean {
  return asset.status === "ready" && asset.sizeBytes > 0 && downloadNames.value.has(asset.id);
}

/** 只有当前 revision 有实际句段的字幕轨才允许下载。 */
function isDownloadableTrack(track: SubtitleTrack): boolean {
  const revision = trackRevision(track);
  return Boolean(revision && revision.segments.length > 0);
}

async function downloadAsset(asset: Asset): Promise<void> {
  const name = downloadNames.value.get(asset.id);
  if (!name) return;
  if (apiMode === "unavailable") {
    notice.value = messageNotice("workbench.card.downloadDesktop");
    flashNotice();
    return;
  }
  error.value = null;
  try {
    // 与项目卡片共用 api.saveAsset：桌面桥取消返回 null，失败走安全提示。
    const saved = await api.saveAsset({ assetId: asset.id, suggestedName: name });
    if (saved) {
      notice.value = messageNotice("workbench.card.downloaded", { name });
      flashNotice();
    }
  } catch {
    notice.value = messageNotice("workbench.card.downloadFailed");
    flashNotice();
  }
}

function trackRevision(track: SubtitleTrack) {
  return track.revisions.find((item) => item.id === track.currentRevisionId) ?? track.revisions.at(-1);
}

function srtTime(ms: number): string {
  const total = Math.max(0, Math.floor(ms));
  const hours = Math.floor(total / 3_600_000);
  const minutes = Math.floor((total % 3_600_000) / 60_000);
  const seconds = Math.floor((total % 60_000) / 1000);
  const millis = total % 1000;
  const pad = (value: number, size = 2) => String(value).padStart(size, "0");
  return `${pad(hours)}:${pad(minutes)}:${pad(seconds)},${pad(millis, 3)}`;
}

/** 字幕轨道不在资产列表里；直接按当前 revision 导出 SRT，所有项目类型一致。 */
async function downloadTrack(track: SubtitleTrack): Promise<void> {
  const current = project.value;
  const revision = trackRevision(track);
  if (!current || !revision || revision.segments.length === 0) return;
  const body = revision.segments
    .map((segment, index) => `${index + 1}\n${srtTime(segment.startMs)} --> ${srtTime(segment.endMs)}\n${segment.text}\n`)
    .join("\n");
  const projectName = current.name.replace(
    /\.(mp4|mov|mkv|m4v|webm|wav|mp3|aac|flac|m4a|ogg)$/i,
    "",
  );
  const artifactLang = artifactLanguageName(track.language, getLocale());
  // 原文字幕不带语言；译文字幕带上目标语种（中文/英文…）避免歧义。
  const label =
    track.type === "transcription"
      ? t("workbench.card.dl.originalSub")
      : t("workbench.card.dl.langSubtitle", { language: artifactLang });
  const base = fileSafe(`${projectName}_${label}`);
  const filename = `${base || "subtitles"}.srt`;
  // 客户端必须走系统保存对话框；浏览器预览才回退到浏览器下载。
  if (desktopApi?.saveTextFile) {
    try {
      const saved = await desktopApi.saveTextFile({
        suggestedName: filename,
        text: body,
        filters: [{ name: "SRT", extensions: ["srt"] }],
      });
      if (saved) {
        notice.value = messageNotice("workbench.card.downloaded", { name: filename });
        flashNotice();
      }
    } catch {
      notice.value = messageNotice("workbench.card.downloadFailed");
      flashNotice();
    }
    return;
  }
  const url = URL.createObjectURL(new Blob([body], { type: "application/x-subrip;charset=utf-8" }));
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  URL.revokeObjectURL(url);
  notice.value = messageNotice("workbench.card.downloaded", { name: filename });
  flashNotice();
}

/** 全量 Project 不带 modeType：有 Run 用 Run 的类型，否则只使用已加载的列表摘要。 */
function typeKeyFromMode(modeType?: string): string {
  if (!modeType) return "project";
  if (modeType.startsWith("full_pipeline")) return "pipeline";
  if (modeType === "custom_workflow") return "custom";
  if (modeType.startsWith("audio_separate") && !modeType.includes("_compose")) {
    return "separation";
  }
  if (modeType.startsWith("subtitle_erase_dialog")) {
    return modeType.includes("_compose") ? "custom" : "erase";
  }
  if (modeType.startsWith("subtitle_translate")) {
    return modeType.includes("_compose") ? "custom" : "translate";
  }
  if (modeType.startsWith("high_sentiment_tts_clone") || modeType.startsWith("tts_clone")) {
    return modeType.includes("_compose") ? "custom" : "clone";
  }
  if (modeType.startsWith("subtitle_extract_")) {
    return modeType.includes("_compose") ? "custom" : "extract";
  }
  return "custom";
}

function runTypeKey(run?: WorkflowRun): string {
  const modeType =
    run?.modeType ?? projects.items.find((item) => item.id === projectId.value)?.modeType;
  return typeKeyFromMode(modeType);
}

function langName(code: string): string {
  // 跟随界面语言并解析历史别名：zh / chinese → 简体中文，不回退成裸码。
  return displayLanguageName(code, getLocale());
}

function segmentCount(track: SubtitleTrack): number {
  const revision =
    track.revisions.find((item) => item.id === track.currentRevisionId) ?? track.revisions.at(-1);
  return revision?.segments.length ?? 0;
}

function assetIcon(type: AssetType): string {
  switch (type) {
    case "video":
      return "film";
    case "audio":
    case "audio_track":
      return "volume";
    case "subtitle":
      return "subtitles";
    case "image":
      return "box";
    case "archive":
      return "box";
    default:
      return "box";
  }
}

/** 素材副标题：audio_track 必须按 role 细分，不能把背景音轨显示成“人声音轨”。 */
function assetTypeLabel(asset: Asset): string {
  if (asset.type === "audio_track") {
    switch (asset.role) {
      case "voice":
        return t("projectDetail.assetType.voice_track");
      case "ambience":
        return t("projectDetail.assetType.ambience_track");
      case "dub_audio":
        return t("projectDetail.assetType.dub_audio");
      case "full_dub_audio":
        return t("projectDetail.assetType.full_dub_audio");
      default:
        break;
    }
  }
  return t(`projectDetail.assetType.${asset.type}`);
}

function assetStatusTone(status: AssetStatus): Tone {
  switch (status) {
    case "ready":
      return "success";
    case "importing":
      return "info";
    case "missing":
    case "corrupt":
      return "error";
  }
}

</script>

<template>
  <div class="page">
    <YmNotice v-if="noticeText" tone="success"><bdi>{{ noticeText }}</bdi></YmNotice>
    <YmNotice v-if="errorText && project" tone="error"><bdi>{{ errorText }}</bdi></YmNotice>

    <!-- 加载态保持基线可返回：项目数据到达前没有共享页头承载返回按钮。 -->
    <div v-if="!project && projects.loading" class="loading-back">
      <YmBackButton
        :label="t('projectDetail.back')"
        :text="t('projectDetail.back')"
        @click="goBack"
      />
    </div>

    <template v-if="project">
      <PageHeader
        :title="project.name"
        icon="folder"
      >
        <template #description>
          <bdi>{{ t("projectDetail.created", { date: formatDate(project.createdAt) }) }}</bdi> ·
          <bdi>{{ t("projectDetail.updated", { date: formatDate(project.updatedAt) }) }}</bdi>
        </template>
        <template #meta>
          <YmBadge v-if="hasKnownType" tone="info">{{ projectTypeLabel }}</YmBadge>
          <YmBadge solid :tone="statusTone">{{ statusLabel }}</YmBadge>
        </template>
        <template #leading>
          <YmBackButton
            :label="t('projectDetail.back')"
            :text="t('projectDetail.back')"
            @click="goBack"
          />
        </template>
        <template #actions>
          <YmButton
            v-if="canRetryRun"
            icon="refresh"
            data-testid="project-detail-retry"
            :loading="retryRunBusy"
            :disabled="retryRunBusy"
            @click="retryRun"
          >
            {{ t("common.retry") }}
          </YmButton>
          <YmButton
            v-if="canRecreate"
            icon="refresh"
            data-testid="project-detail-recreate"
            @click="recreate"
          >
            {{ t("projectDetail.recreate") }}
          </YmButton>
          <YmButton
            v-if="correctionAvailable"
            icon="subtitles"
            data-testid="project-detail-correction"
            @click="openCorrection"
          >
            {{ t("projects.correct") }}
          </YmButton>
          <YmButton
            icon="folder-open"
            :disabled="!exportFolder"
            :title="exportFolder ? t('pipeline.export.openFolder') : t('pipeline.export.openFolderPending')"
            @click="openFolder"
          >
            {{ t("pipeline.export.openFolder") }}
          </YmButton>
        </template>
      </PageHeader>

      <YmStats variant="card" :items="projectStats" />

      <YmNotice
        v-if="runActive && waitingTask"
        tone="warning"
        :title="t('state.waitingResource')"
      >
        {{ t(runnerWaitingMessageKey(waitingTask?.error?.messageKey)) }}
        <template #actions>
          <YmButton size="sm" variant="secondary" icon="gear" @click="openModels">
            {{ t("access.viewModels") }}
          </YmButton>
        </template>
      </YmNotice>

      <YmNotice
        v-else-if="runActive && retryableTask"
        tone="error"
        :title="t('state.failed')"
      >
        <p v-if="retryableTask.error" class="muted">
          {{ t(retryableTask.error.messageKey) }}
        </p>
        <p v-if="retryErrorText" role="alert"><bdi>{{ retryErrorText }}</bdi></p>
        <template #actions>
          <YmButton
            size="sm"
            variant="primary"
            icon="refresh"
            :loading="retryBusy === retryableTask.id"
            :disabled="retryBusy === retryableTask.id"
            @click="retryTask(retryableTask)"
          >
            {{ t("common.retry") }}
          </YmButton>
        </template>
      </YmNotice>

      <YmNotice
        v-else-if="statusBucket === 'failed' && latestFailedTask"
        tone="error"
        :title="t('state.failed')"
      >
        <p v-if="latestFailedTask.error" class="muted">
          {{ t(latestFailedTask.error.messageKey) }}
        </p>
        <p v-if="retryErrorText" role="alert"><bdi>{{ retryErrorText }}</bdi></p>
        <template #actions>
          <YmButton
            v-if="canRetryRun"
            size="sm"
            variant="primary"
            icon="refresh"
            :loading="retryRunBusy"
            :disabled="retryRunBusy"
            @click="retryRun"
          >
            {{ t("common.retry") }}
          </YmButton>
        </template>
      </YmNotice>

      <YmNotice v-else-if="retryErrorText" tone="error" :title="t('state.failed')">
        <p role="alert"><bdi>{{ retryErrorText }}</bdi></p>
      </YmNotice>


      <YmCard v-if="!latestRun" data-testid="project-detail-not-started">
        <div class="project-not-started">
          <h2>{{ t("projectDetail.notStartedTitle") }}</h2>
          <p>{{ t("projectDetail.notStartedDesc") }}</p>
          <!-- 项目作用域流水线入口；不引入 autostart。 -->
          <YmButton
            variant="primary"
            icon="plus"
            data-testid="project-detail-create-task"
            @click="continueProject"
          >
            {{ t("projectDetail.createTask") }}
          </YmButton>
        </div>
      </YmCard>

      <YmCard>
        <template #header>
          <div class="card-head">
            <h2 class="card-title">{{ t("projectDetail.assets.title") }}</h2>
            <span class="muted">
              <bdi>{{ tCount("projectDetail.assets.count", displayAssets.length) }}</bdi>
            </span>
          </div>
        </template>
        <YmEmpty
          v-if="!displayAssets.length"
          icon="film"
          :title="t('projectDetail.assets.empty')"
        />
        <ul v-else class="row-list asset-list">
          <template
            v-for="section in assetCategorySections"
            :key="section.category"
          >
            <li
              class="asset-group-row"
              :data-category="section.category"
              :data-testid="`project-detail-category-${section.category}`"
            >
              <h3 class="file-category-heading">
                <span class="file-category-heading__icon">
                  <YmIcon :name="FILE_CATEGORY_ICON[section.category]" :size="14" />
                </span>
                <span class="file-category-heading__label">{{ t(section.labelKey) }}</span>
                <span class="file-category-heading__count">{{ assetSectionCount(section) }}</span>
              </h3>
            </li>
            <li v-for="asset in section.assets" :key="asset.id" class="asset-row">
              <span class="row-icon"><YmIcon :name="assetIcon(asset.type)" :size="18" /></span>
              <div class="asset-row__main">
                <button
                  v-if="canPreviewAsset(asset)"
                  type="button"
                  class="asset-row__name asset-row__name--action truncate"
                  :title="`${t('workbench.card.preview')} · ${asset.name}`"
                  @click="openAssetPreview(asset)"
                >
                  <bdi dir="auto">{{ assetDisplayNames.get(asset.id) ?? asset.name }}</bdi>
                </button>
                <span v-else class="asset-row__name truncate" :title="asset.name">
                  <bdi dir="auto">{{ assetDisplayNames.get(asset.id) ?? asset.name }}</bdi>
                </span>
                <span class="muted">{{ assetTypeLabel(asset) }}</span>
                <span v-if="asset.status === 'missing' && runActive" class="asset-row__hint">
                  {{ t("projectDetail.assetStatus.relocateAfterRun") }}
                </span>
                <span v-else-if="asset.status === 'corrupt'" class="asset-row__hint">
                  {{ t("projectDetail.assetStatus.reimportCorrupt") }}
                </span>
              </div>
              <span class="asset-row__status">
                <YmBadge :tone="assetStatusTone(asset.status)">
                  {{ t(`projectDetail.assetStatus.${asset.status}`) }}
                </YmBadge>
              </span>
              <span class="asset-row__meta mono">
                <bdi dir="ltr">{{ asset.meta ? formatDuration(asset.meta.durationMs) : "—" }}</bdi>
              </span>
              <span class="asset-row__meta mono"><bdi dir="ltr">{{ formatBytes(asset.sizeBytes) }}</bdi></span>
              <div class="asset-row__actions">
                <YmButton
                  v-if="asset.status === 'missing' && !runActive"
                  size="sm"
                  variant="ghost"
                  icon="folder-open"
                  :title="t('pipeline.import.relocateHint')"
                  :data-testid="`project-detail-relocate-${asset.id}`"
                  @click="relocateAsset(asset)"
                >
                  {{ t("pipeline.import.relocate") }}
                </YmButton>
                <YmButton
                  v-if="canPreviewAsset(asset)"
                  size="sm"
                  variant="ghost"
                  :icon="previewIcon(asset)"
                  :title="previewTitleForAsset(asset)"
                  :data-testid="`project-detail-preview-${asset.id}`"
                  @click="openAssetPreview(asset)"
                >
                  {{ t("workbench.card.preview") }}
                </YmButton>
                <YmButton
                  v-if="isDownloadableAsset(asset)"
                  size="sm"
                  variant="ghost"
                  icon="download"
                  :data-testid="`project-detail-download-${asset.id}`"
                  @click="downloadAsset(asset)"
                >
                  {{ t("workbench.card.download") }}
                </YmButton>
              </div>
            </li>
            <li
              v-if="section.category === 'dubbing' && section.sliceCount"
              class="asset-row asset-row--folder"
            >
              <span class="row-icon"><YmIcon name="folder" :size="18" /></span>
              <div class="asset-row__main">
                <button
                  type="button"
                  class="asset-row__name asset-row__name--action truncate"
                  @click="dubSlicesOpen = true"
                >
                  <bdi>{{ t("workbench.card.dl.dubSliceFolder", { count: dubSliceAssets.length }) }}</bdi>
                </button>
                <span class="muted">
                  <bdi>{{ tCount("projectDetail.assets.count", dubSliceAssets.length) }}</bdi>
                </span>
              </div>
              <span class="asset-row__status"></span>
              <span class="asset-row__meta mono"></span>
              <span class="asset-row__meta mono"></span>
              <div class="asset-row__actions">
                <YmButton
                  size="sm"
                  variant="ghost"
                  icon="folder-open"
                  @click="dubSlicesOpen = true"
                >
                  {{ t("common.seeDetails") }}
                </YmButton>
              </div>
            </li>
          </template>
        </ul>
      </YmCard>

      <YmCard>
        <template #header>
          <div class="card-head">
            <h2 class="card-title">{{ t("projectDetail.tracks.title") }}</h2>
            <span class="muted">{{ project.tracks.length }}</span>
          </div>
        </template>
        <YmEmpty
          v-if="!project.tracks.length"
          icon="subtitles"
          :title="t('projectDetail.tracks.empty')"
        />
        <ul v-else class="row-list">
          <li v-for="track in project.tracks" :key="track.id" class="track-row">
            <span class="row-icon"><YmIcon name="subtitles" :size="18" /></span>
            <div class="track-row__main">
              <span class="track-row__name">{{ langName(track.language) }}</span>
              <span class="muted">{{ t(`projectDetail.trackType.${track.type}`) }}</span>
            </div>
            <span class="muted">
              <bdi>{{ tCount("projectDetail.tracks.segments", segmentCount(track)) }}</bdi>
            </span>
            <YmBadge tone="neutral">
              <bdi>{{ tCount("projectDetail.tracks.revisions", track.revisions.length) }}</bdi>
            </YmBadge>
            <YmButton
              v-if="isDownloadableTrack(track)"
              size="sm"
              variant="ghost"
              icon="download"
              :data-testid="`project-detail-download-track-${track.id}`"
              @click="downloadTrack(track)"
            >
              {{ t("workbench.card.download") }}
            </YmButton>
          </li>
        </ul>
      </YmCard>

      <YmDialog
        size="lg"
        :model-value="previewOpen"
        :title="previewTitle"
        @update:model-value="closeAssetPreview"
      >
        <div v-if="previewAsset" class="asset-preview">
          <div class="asset-preview__caption">
            <span class="asset-preview__category">
              <YmIcon :name="FILE_CATEGORY_ICON[fileCategoryOf(previewAsset)]" :size="13" />
              <span>{{ t(FILE_CATEGORY_LABEL_KEY[fileCategoryOf(previewAsset)]) }}</span>
            </span>
            <span class="asset-preview__title" dir="auto">
              {{ assetDisplayNames.get(previewAsset.id) ?? previewAsset.name }}
            </span>
          </div>
          <video
            v-if="previewAsset.type === 'video'"
            :src="assetContentUrl(previewAsset.id)"
            controls
            autoplay
            @error="previewFailed"
          ></video>
          <audio
            v-else-if="previewAsset.type === 'audio' || previewAsset.type === 'audio_track'"
            :src="assetContentUrl(previewAsset.id)"
            controls
            autoplay
            @error="previewFailed"
          ></audio>
          <img
            v-else-if="previewAsset.type === 'image'"
            :src="assetContentUrl(previewAsset.id)"
            alt=""
            @error="previewFailed"
          />
          <pre v-else-if="previewAsset.type === 'subtitle'">{{ previewText || t("common.loading") }}</pre>
          <p v-if="previewErrorText" class="asset-preview__error"><bdi>{{ previewErrorText }}</bdi></p>
        </div>
        <template #footer="{ close }">
          <YmButton variant="secondary" @click="close">{{ t("common.close") }}</YmButton>
        </template>
      </YmDialog>

      <YmDialog
        size="lg"
        :model-value="dubSlicesOpen"
        :title="t('workbench.card.dl.dubSliceFolder', { count: dubSliceAssets.length })"
        @update:model-value="dubSlicesOpen = $event"
      >
        <ul class="row-list asset-list dub-slice-list">
          <li v-for="asset in dubSliceAssets" :key="asset.id" class="asset-row">
            <span class="row-icon"><YmIcon :name="assetIcon(asset.type)" :size="18" /></span>
            <div class="asset-row__main">
              <button
                v-if="canPreviewAsset(asset)"
                type="button"
                class="asset-row__name asset-row__name--action truncate"
                :title="`${t('workbench.card.preview')} · ${asset.name}`"
                @click="openAssetPreview(asset)"
              >
                <bdi dir="auto">{{ assetDisplayNames.get(asset.id) ?? asset.name }}</bdi>
              </button>
              <span v-else class="asset-row__name truncate" :title="asset.name">
                <bdi dir="auto">{{ assetDisplayNames.get(asset.id) ?? asset.name }}</bdi>
              </span>
              <span class="muted">{{ assetTypeLabel(asset) }}</span>
            </div>
            <span class="asset-row__status">
              <YmBadge :tone="assetStatusTone(asset.status)">
                {{ t(`projectDetail.assetStatus.${asset.status}`) }}
              </YmBadge>
            </span>
            <span class="asset-row__meta mono">
              <bdi dir="ltr">{{ asset.meta ? formatDuration(asset.meta.durationMs) : "—" }}</bdi>
            </span>
            <span class="asset-row__meta mono"><bdi dir="ltr">{{ formatBytes(asset.sizeBytes) }}</bdi></span>
            <div class="asset-row__actions">
              <YmButton
                v-if="canPreviewAsset(asset)"
                size="sm"
                variant="ghost"
                :icon="previewIcon(asset)"
                :title="previewTitleForAsset(asset)"
                :data-testid="`project-detail-preview-${asset.id}`"
                @click="openAssetPreview(asset)"
              >
                {{ t("workbench.card.preview") }}
              </YmButton>
              <YmButton
                v-if="isDownloadableAsset(asset)"
                size="sm"
                variant="ghost"
                icon="download"
                :data-testid="`project-detail-download-${asset.id}`"
                @click="downloadAsset(asset)"
              >
                {{ t("workbench.card.download") }}
              </YmButton>
            </div>
          </li>
        </ul>
        <template #footer="{ close }">
          <YmButton variant="secondary" @click="close">{{ t("common.close") }}</YmButton>
        </template>
      </YmDialog>

    </template>

    <div v-else-if="projects.loading" class="loading">{{ t("projectDetail.loading") }}</div>

    <YmEmpty
      v-else
      fill
      icon="folder"
      :title="errorText ? t('projectDetail.loadError') : t('projectDetail.notFound')"
      :description="errorText || t('projectDetail.notFoundDesc')"
    >
      <template #action>
        <YmButton @click="goBack">{{ t("projectDetail.back") }}</YmButton>
      </template>
    </YmEmpty>
  </div>
</template>

<style scoped>
.page {
  display: flex;
  flex-direction: column;
  gap: 20px;
  max-width: 1240px;
  min-height: 100%;
  margin: 0 auto;
  padding: 24px var(--page-gutter) var(--page-bottom);
}
.loading-back {
  align-self: flex-start;
}
.project-not-started {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-2);
}
.project-not-started h2 {
  margin: 0;
  font-size: var(--font-size-lg);
}
.project-not-started p {
  margin: 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
}
.card-title {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-size: var(--font-size-md);
  font-weight: 600;
}
.card-title::before {
  content: "";
  width: 4px;
  height: 14px;
  flex: none;
  border-radius: var(--radius-pill);
  background: var(--gradient-primary);
}
.muted {
  color: var(--color-text-faint);
  font-size: var(--font-size-sm);
}
.row-list {
  display: flex;
  flex-direction: column;
  margin: 0;
  padding: 0;
  list-style: none;
}
.asset-row,
.track-row,
.task-row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-2) 0;
  border-bottom: 1px solid var(--color-border);
}
/* 素材列表用父级网格 + 子网格：状态、时长、大小、操作列跨行严格对齐。 */
.asset-list {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) max-content 72px 80px max-content;
  column-gap: var(--space-3);
}
.asset-row {
  display: grid;
  grid-column: 1 / -1;
  grid-template-columns: subgrid;
}
.asset-group-row {
  grid-column: 1 / -1;
  padding: var(--space-3) 0 var(--space-1);
  list-style: none;
}
.asset-group-row:first-child {
  padding-top: 0;
}
.asset-group-row:not(:first-child) {
  margin-top: var(--space-1);
  border-top: 1px solid var(--color-border);
}
.asset-row--folder {
  background: var(--color-surface-2);
  border-radius: var(--radius-md);
  padding-inline: var(--space-2);
}
.asset-row--folder .asset-row__name {
  font-weight: 600;
}
.dub-slice-list {
  max-height: 60vh;
  overflow-y: auto;
}
.asset-row__status {
  justify-self: start;
}
.asset-row:last-child,
.track-row:last-child,
.task-row:last-child {
  border-bottom: none;
}
.row-icon {
  display: inline-flex;
  flex: none;
  color: var(--color-text-muted);
}
.asset-row__main,
.track-row__main,
.task-row__main {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.asset-row__name,
.track-row__name,
.task-row__name {
  font-weight: 500;
}
.asset-row__name--action {
  display: inline-block;
  max-width: 100%;
  padding: 0;
  border: 0;
  background: transparent;
  color: inherit;
  font: inherit;
  text-align: start;
  cursor: pointer;
}
.asset-row__name--action:hover {
  color: var(--color-primary);
  text-decoration: underline;
}
.asset-preview {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: min(640px, 80vw);
}
.asset-preview__caption {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}
.asset-preview__category {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: var(--radius-pill);
  background: var(--color-primary-soft);
  color: var(--color-primary-ink);
  font-size: var(--font-size-xs);
  font-weight: 600;
}
.asset-preview__title {
  min-width: 0;
  color: var(--color-text);
  font-size: var(--font-size-sm);
  font-weight: 500;
  overflow-wrap: anywhere;
}
.asset-preview video,
.asset-preview img {
  display: block;
  width: 100%;
  max-height: 60vh;
  border-radius: var(--radius-md);
  background: var(--color-bg-sunken);
}
.asset-preview audio {
  width: 100%;
}
.asset-preview pre {
  max-height: 55vh;
  margin: 0;
  overflow: auto;
  white-space: pre-wrap;
  font-family: var(--font-mono);
  font-size: var(--font-size-sm);
}
.asset-preview__error {
  margin: 0;
  color: var(--color-error-strong);
}
.asset-row__hint {
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.asset-row__meta {
  flex: none;
  min-width: 64px;
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
  text-align: end;
}
.asset-list .asset-row__meta {
  min-width: 0;
  justify-self: end;
  white-space: nowrap;
}
.asset-row__actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--space-2);
  white-space: nowrap;
}
.task-row__bar {
  flex: 0 1 120px;
}
.loading {
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.notice {
  padding: var(--space-2) var(--space-3);
  border-radius: var(--radius-md);
  background: var(--color-surface-2);
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.notice--error {
  background: var(--color-error-soft);
  color: var(--color-error-strong);
}
.rename-error {
  margin-top: var(--space-2);
  color: var(--color-error-strong);
  font-size: var(--font-size-sm);
}
@media (max-width: 640px) {
  .asset-list {
    display: flex;
    flex-direction: column;
  }
  .asset-row,
  .track-row,
  .task-row {
    flex-wrap: wrap;
  }
  .asset-row {
    display: flex;
  }
  .asset-row__main,
  .track-row__main,
  .task-row__main {
    flex-basis: calc(100% - 48px);
  }
  .asset-row__meta {
    min-width: 0;
    text-align: start;
  }
  .asset-row__actions {
    margin-left: auto;
  }
}
</style>
