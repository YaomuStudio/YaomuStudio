<script setup lang="ts">
// 人工校正 · 阶段二：三栏工作台（舞台 + 内容/样式/擦除面板）。
//
// 数据与写操作全部沿用现有 Core 契约：GET /projects/{id}、PUT /subtitle-tracks/{id}/revisions、
// /reviews、/reviews/{id}/approve、/segments/{id}/candidates 与 selection。
// 保存仍是唯一显式入口（顶栏 Save / Ctrl+S），成功后权威重读；不做自动保存或离开 flush。
// 擦除块随 revision 保存；提交时由 Core 创建本地 05 任务，完成后重读项目并展示最新纯净视频。
// 交付审核始终人工放行。
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from "vue";
import { onBeforeRouteLeave, useRoute, useRouter } from "vue-router";
import { getLocale, t, formatDuration, formatTimestamp } from "@/i18n";
import { messageNotice, errorNotice, renderNotice, type SafeNotice } from "@/i18n/notice";
import { api, apiMode, ApiError } from "@/api";
import {
  buildProjectCardDownloadItems,
  FILE_CATEGORY_ICON,
  groupDownloadItemsByCategory,
  type DownloadCategorySection,
  type ProjectDownloadItem,
} from "@/components/projectCardFiles";
import type {
  Asset,
  AssetRole,
  AudioCandidate,
  EraseBlock,
  EraseBlockRunState,
  Project,
  ReviewGate,
  Segment,
  SubtitleRevision,
  SubtitleStyle,
  SubtitleTrack,
  WorkflowRun,
} from "@/domain/types";
import { displayLanguageName } from "@/domain/languages";
import { correctionCapabilities } from "@/domain/correction";
import type { EditorRow, SegmentActionState } from "@/pages/Pipeline/types";
import { translationReviewView } from "@/pages/Pipeline/reviewBinding";
import type { PlayerSource } from "@/components/media/types";
import ErasePanel from "./ErasePanel.vue";
import McsExportPanel from "./McsExportPanel.vue";
import McsStage from "./McsStage.vue";
import RemixDialog from "./RemixDialog.vue";
import ShortcutHelp from "./ShortcutHelp.vue";
import StylePanel from "./StylePanel.vue";
import SubtitlePanel from "./SubtitlePanel.vue";
import YmBackButton from "@/components/ui/YmBackButton.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmDialog from "@/components/ui/YmDialog.vue";
import YmEmpty from "@/components/ui/YmEmpty.vue";
import YmIcon from "@/components/ui/YmIcon.vue";
import YmIconButton from "@/components/ui/YmIconButton.vue";
import YmNotice from "@/components/ui/YmNotice.vue";
import YmSpinner from "@/components/ui/YmSpinner.vue";
import { useRuntimeStore } from "@/stores/runtime";
import { createReadVersion } from "@/composables/readGeneration";

const route = useRoute();
const router = useRouter();
const runtime = useRuntimeStore();
/** 项目读取代次/序号：旧 generation 或更早请求的晚回包不得 hydrate 当前草稿。 */
const projectReads = createReadVersion();

type McsTab = "subtitle" | "style" | "erase";

/** 可用页签 roving focus：方向键/Home/End 在当前可用页签间移动焦点，Tab 只停当前页签。 */
function onTabKeydown(event: KeyboardEvent): void {
  if (!["ArrowRight", "ArrowLeft", "Home", "End"].includes(event.key)) return;
  const tabs = availableTabs.value;
  if (tabs.length === 0) return;
  event.preventDefault();
  const current = tabs.indexOf(activeTab.value);
  const next =
    event.key === "Home"
      ? 0
      : event.key === "End"
        ? tabs.length - 1
        : event.key === "ArrowRight"
          ? (current + 1) % tabs.length
          : (current - 1 + tabs.length) % tabs.length;
  const target = tabs[next];
  activeTab.value = target;
  void nextTick(() => document.getElementById(`mcs-tab-${target}`)?.focus());
}

const project = ref<Project | null>(null);
/** 项目列表摘要中的本地序号；用于顶栏显示与项目卡一致的 ID:121。 */
const projectSeq = ref<number | undefined>();
const loading = ref(true);
const loadError = ref<SafeNotice | null>(null);
const notice = ref<SafeNotice | null>(null);
const loadErrorText = computed(() => renderNotice(loadError.value));
const noticeText = computed(() => renderNotice(notice.value));
/** 保存成功只更新标题下的保存时间；其余操作反馈/错误仍按统一提示展示。 */
const noticeVisibleText = computed(() =>
  notice.value?.key === "mcs.saved" ? "" : noticeText.value,
);
const noticeTone = computed<"info" | "warning" | "error">(() => {
  if (notice.value?.error) return "error";
  if (saveState.value === "conflict") return "warning";
  return "info";
});
const activeTab = ref<McsTab>("subtitle");
const selectedLanguage = ref("");
const selectedSegmentId = ref<string | null>(null);
/** 行内候选展开的句段（同一时刻只展开一行）；不保留独立候选 tab。 */
const expandedSegmentId = ref<string | null>(null);
/** 本次单句重抽的参考句（同语种译文句；空=当前句）与数量。 */
const candidateReferenceId = ref("");
const candidateCount = ref(1);
const MAX_DRAW_COUNT = 8;
const shortcutsOpen = ref(false);
const saving = ref(false);
/** 自动保存/显式保存共用的最终状态；错误状态优先于 dirty 展示。 */
const saveState = ref<"idle" | "conflict" | "error" | "refresh-pending">("idle");
const lastSavedAt = ref("");
const AUTOSAVE_DELAY_MS = 1500;
let saveTimer: ReturnType<typeof setTimeout> | undefined;
let currentSave: Promise<PersistOutcome | null> | null = null;
/** 宿主重连时存在草稿/保存：保留文本与基准版本，只提示，不自动提交。 */
const recoveryNotice = ref(false);
/** 显式保存 PUT 成功但刷新未应用：提示需重新读取，不自动重放 PUT。 */
const saveRefreshPending = ref(false);
/** 离开守卫：有未保存修改或保存在飞时先确认，不静默丢稿。 */
const leaveDialogOpen = ref(false);
const leaveTarget = ref<string | null>(null);
const leaveError = ref<string | null>(null);
let allowLeave = false;

/** revision 级样式表单；进入页面即填入当前 effective style，用户修改后随保存提交。 */
const styleForm = ref<SubtitleStyle>({});
// 初始表单与基线相同，避免首帧被误判为“未保存样式”而阻断首次 load。
const styleBaseline = ref(JSON.stringify(styleForm.value));
/** 擦除块；随 revision 保存，框选/缩放/起止帧编辑都在本地草稿中完成。 */
const eraseBlocks = ref<EraseBlock[]>([]);
const selectedEraseBlockId = ref<string | null>(null);
/** 点击“新增擦除区域”后进入待框选态：只有拖拽才创建选框，再次点击/Esc/切换页签取消。 */
const eraseDrawingArmed = ref(false);
/** 源视频帧率：优先从 04 的 positions 产物读取，读不到时按 30fps 显示。 */
const projectFps = ref(30);
const eraseBusy = ref(false);
/** 轮询代次：取消或离开页面后让旧轮询主动退出，不把任务误判为失败。 */
let erasePollGeneration = 0;
let activeEraseTaskIds: string[] = [];
let eraseCancelRequested = false;
/** 每个选框的本地运行态：提交/重跑后更新，不写入 revision 契约。 */
const eraseBlockRunState = ref<Record<string, EraseBlockRunState>>({});
const eraseBlockBusy = ref<Record<string, boolean>>({});
const ERASE_STATE_STORAGE_PREFIX = "yaomu.mcs.eraseState.";
function eraseStateStorageKey(): string {
  return `${ERASE_STATE_STORAGE_PREFIX}${projectId.value}:${editRevision.value?.id ?? ""}`;
}
/** 选框运行态只在前端保存；刷新后恢复“已擦除/失败”，避免成功后又显示未擦除。 */
function readStoredEraseStates(): Record<string, EraseBlockRunState> {
  try {
    const raw = sessionStorage.getItem(eraseStateStorageKey());
    if (!raw) return {};
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    const result: Record<string, EraseBlockRunState> = {};
    for (const [id, value] of Object.entries(parsed)) {
      // running 不能跨页面恢复（轮询已停止），回到未擦除让用户重新确认。
      if (value === "done" || value === "failed" || value === "idle") result[id] = value;
    }
    return result;
  } catch {
    return {};
  }
}
function persistEraseRunStates(): void {
  try {
    if (!projectId.value || !editRevision.value?.id) return;
    sessionStorage.setItem(eraseStateStorageKey(), JSON.stringify(eraseBlockRunState.value));
  } catch {
    // sessionStorage 不可用不影响擦除执行。
  }
}
const eraseStatus = ref<SafeNotice | null>(null);
const eraseError = ref<SafeNotice | null>(null);
const eraseStatusText = computed(() => renderNotice(eraseStatus.value));
const eraseErrorText = computed(() => renderNotice(eraseError.value));

// ---- 撤销/重做：本地编辑快照，只覆盖 UI 草稿与样式表单，不伪装 Core 状态 ----
const undoStack = ref<string[]>([]);
const redoStack = ref<string[]>([]);
const undoPending = ref<string | null>(null);
let undoTimer: ReturnType<typeof setTimeout> | undefined;
let hydrating = false;
let applyingSnapshot = false;

const remixOpen = ref(false);
const remixBusy = ref(false);
const remixDone = ref(false);
/** 打开 Remix 时快照变更量：一键流程会先保存，不能让摘要随 dirty 归零。 */
const remixChangedSegments = ref(0);
const remixStyleChanged = ref(false);
const remixStatus = ref<SafeNotice | null>(null);
const remixError = ref<SafeNotice | null>(null);
const remixStatusText = computed(() => renderNotice(remixStatus.value));
const remixErrorText = computed(() => renderNotice(remixError.value));
let remixTimer: ReturnType<typeof setTimeout> | undefined;
/** 轮询代次：切换语种/关闭对话框/卸载后旧回包不得写回。 */
let remixSeq = 0;

/** 导出面板：交付审核只读投影与默认输出目录都由面板消费；不提供本机确认。 */
const exportOpen = ref(false);
const reviews = ref<ReviewGate[]>([]);
const reviewsLoading = ref(false);
const reviewReadFailed = ref(false);
/** 审核读取代次：切换语种/重新打开时丢弃旧回包。 */
let reviewsSeq = 0;

const translationSegments = ref<Segment[]>([]);
const baseline = ref<Record<string, string>>({});
/** 源轨编辑副本；与译文轨各自维护 baseline，按轨独立保存。 */
const sourceSegments = ref<Segment[]>([]);
const sourceBaseline = ref<Record<string, string>>({});
const drafts = reactive<Record<string, { start: string; end: string }>>({});
let localSegmentSeq = 0;
// loading 由最近一次前台读取拥有；generation/代次只决定是否应用数据，不决定谁结束 loading。
let loadSeq = 0;
let loadingOwner = 0;

const candidatesBySegment = ref<Record<string, AudioCandidate[]>>({});
const selectedCandidates = ref<Record<string, string>>({});
const candidateLoading = ref(false);
const candidateError = ref<SafeNotice | null>(null);
const candidateErrorText = computed(() => renderNotice(candidateError.value));

const desktopApi = typeof window !== "undefined" ? window.yaomu?.api : undefined;
const playbackSupported = typeof desktopApi?.assetUrl === "function";

const playback = reactive({
  key: "",
  assetId: "",
  kind: "video" as "audio" | "video",
  startMs: undefined as number | undefined,
  endMs: undefined as number | undefined,
  playing: false,
});

/** 舞台模式：源素材 / 成品（final/translated/clean 中优先级最高的 ready 资产）。 */
const stageMode = ref<"source" | "final">("source");
const stageCurrentMs = ref(0);
const totalFrames = computed(() =>
  Math.max(0, Math.ceil((mediaDurationMs.value / 1000) * projectFps.value)),
);
const currentFrame = computed(() =>
  Math.min(totalFrames.value, Math.max(0, Math.round((stageCurrentMs.value / 1000) * projectFps.value))),
);

function seekStageMs(ms: number): void {
  const total = Math.max(0, mediaDurationMs.value);
  const clamped = Math.min(total, Math.max(0, Math.round(ms)));
  stageCurrentMs.value = clamped;
  playback.key = `stage:${stageMode.value}`;
  playback.assetId = stageMode.value === "source" ? sourceAssetId.value : finalAssetId.value;
  playback.kind = assetKind(playback.assetId);
  playback.startMs = clamped;
  playback.endMs = undefined;
  playback.playing = false;
}

function seekStageFrame(frame: number): void {
  const fps = projectFps.value > 0 ? projectFps.value : 30;
  const total = Math.max(0, Math.ceil((mediaDurationMs.value / 1000) * fps));
  const clamped = Math.min(total, Math.max(0, Math.round(frame)));
  const ms = (clamped / fps) * 1000;
  stageCurrentMs.value = ms;
  // 同一播放器源上更新 startMs 即触发 AssetPlayer 定位，不启动播放。
  playback.key = `stage:${stageMode.value}`;
  playback.assetId = stageMode.value === "source" ? sourceAssetId.value : finalAssetId.value;
  playback.kind = assetKind(playback.assetId);
  playback.startMs = ms;
  playback.endMs = undefined;
  playback.playing = false;
}

const playerSource = computed<PlayerSource | null>(() => {
  if (!playback.assetId || !playbackSupported) return null;
  const src = desktopApi.assetUrl(playback.assetId);
  if (!src) return null;
  return {
    key: playback.key,
    src,
    kind: playback.kind,
    startMs: playback.startMs,
    endMs: playback.endMs,
  };
});

const playingSegmentId = computed(() =>
  playback.playing && playback.key.startsWith("segment:")
    ? playback.key.slice("segment:".length)
    : "",
);
const playingCandidateId = computed(() =>
  playback.playing && playback.key.startsWith("candidate:")
    ? playback.key.slice("candidate:".length)
    : "",
);

const projectId = computed(() => String(route.params.id ?? ""));
type CorrectionOrigin = "workbench" | "projects" | "detail";
/** 从卡片进入时回到卡片所在页；从项目详情/旧链接进入时回到项目详情。 */
const correctionOrigin = computed<CorrectionOrigin>(() => {
  const from = typeof route.query.from === "string" ? route.query.from : "";
  if (from === "workbench") return "workbench";
  if (from === "projects") return "projects";
  return "detail";
});
const backTarget = computed(() => {
  if (correctionOrigin.value === "workbench") return "/";
  if (correctionOrigin.value === "projects") return "/projects";
  return `/projects/${projectId.value}`;
});
const backLabel = computed(() =>
  correctionOrigin.value === "detail" ? t("mcs.back") : t("common.back"),
);
function goBack(): void {
  void router.push(backTarget.value);
}
const projectDisplayId = computed(() => {
  if (projectSeq.value) return String(projectSeq.value);
  return (
    (project.value?.episodeId || project.value?.id || "")
      .replace(/[^a-zA-Z0-9]/g, "")
      .slice(-4)
      .toUpperCase() || "——"
  );
});

const translationTracks = computed<SubtitleTrack[]>(() =>
  (project.value?.tracks ?? []).filter((track) => track.type === "translation"),
);
const translationTrack = computed<SubtitleTrack | undefined>(() =>
  translationTracks.value.find((track) => track.language === selectedLanguage.value) ??
  translationTracks.value.at(-1),
);
const translationRevision = computed<SubtitleRevision | undefined>(() => {
  const track = translationTrack.value;
  if (!track) return undefined;
  return track.revisions.find((item) => item.id === track.currentRevisionId) ?? track.revisions.at(-1);
});

const TERMINAL_RUN_STATUS = new Set<WorkflowRun["status"]>([
  "SUCCEEDED",
  "PARTIAL",
  "FAILED",
  "CANCELED",
]);

/** 当前语种的 Runs，按创建时间升序；样式/派发只消费这里的快照。 */
const runsForLanguage = computed<WorkflowRun[]>(() => {
  const language = selectedLanguage.value;
  if (!language) return [];
  return (project.value?.runs ?? [])
    .filter((run) => run.languages.includes(language))
    .sort((a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt));
});

/** 当前语种最近一个 Run（含终态）；用于终态提示和样式回退。 */
const latestRunForLanguage = computed<WorkflowRun | undefined>(() =>
  runsForLanguage.value.at(-1),
);

/** 可重新合成的活动 Run；终态/暂停在开始前给出可读提示。 */
const runForLanguage = computed<WorkflowRun | undefined>(() =>
  runsForLanguage.value.filter((run) => !TERMINAL_RUN_STATUS.has(run.status)).at(-1),
);

const remixDisabledReason = computed(() => {
  if (!translationTrack.value) return t("mcs.remix.needTrack");
  if (!runForLanguage.value) {
    return latestRunForLanguage.value ? t("mcs.remix.terminal") : t("mcs.remix.needRun");
  }
  return "";
});

/**
 * 字幕样式默认值：与 Core/08 未显式配置时的基线保持同一量级。
 * 样式面板进入页面即填满，用户不需要先勾选“自定义”才能看到/调整。
 */
const DEFAULT_SUBTITLE_STYLE: SubtitleStyle = {
  x: 0.5,
  y: 0.85,
  font: "Arial",
  fontSize: 48,
  lineSpacing: 0.2,
  bold: false,
  align: "center",
  outline: { color: "#000000", width: 2 },
  shadow: { color: "#000000", blur: 0, x: 0, y: 0 },
  background: "",
};

/** revision → RunConfig → 默认值逐层回退；与 Core effectiveStyle 同口径并补全可编辑基线。 */
const effectiveStyle = computed<SubtitleStyle>(() => {
  const revisionStyle = editRevision.value?.style;
  const run = runForLanguage.value ?? latestRunForLanguage.value;
  return {
    ...DEFAULT_SUBTITLE_STYLE,
    ...(run?.params?.subtitleStyle ?? {}),
    ...(revisionStyle ?? {}),
  };
});

const sourceLanguage = computed(() => project.value?.runs.at(-1)?.sourceLanguage ?? "");
const sourceTrack = computed<SubtitleTrack | undefined>(() => {
  const tracks = project.value?.tracks ?? [];
  return (
    tracks.find(
      (track) => track.type === "transcription" && track.language === sourceLanguage.value,
    ) ?? tracks.find((track) => track.type === "transcription")
  );
});
/** 项目实际包含的节点（跨 Run 取并集）；skipped 节点不算包含该能力。 */
const correctionCaps = computed(() =>
  correctionCapabilities(project.value?.runs, project.value?.tracks),
);
/** 内容校正优先编辑译文；只有字幕提取/擦除项目时退回编辑源字幕。 */
const contentMode = computed<"translation" | "source" | null>(() => {
  if (translationTracks.value.length > 0) return "translation";
  if (sourceTrack.value) return "source";
  return null;
});
const sourceOnly = computed(() => contentMode.value === "source");
const hasClone = computed(() => correctionCaps.value.gacha);
const showSubtitleTab = computed(
  () => correctionCaps.value.content && contentMode.value !== null,
);
const showStyleTab = computed(() => correctionCaps.value.style);
const showEraseTab = computed(() => correctionCaps.value.erase);
const availableTabs = computed<McsTab[]>(() => [
  ...(showSubtitleTab.value ? (["subtitle"] as const) : []),
  ...(showStyleTab.value ? (["style"] as const) : []),
  ...(showEraseTab.value ? (["erase"] as const) : []),
]);
watch(
  availableTabs,
  (tabs) => {
    if (tabs.length > 0 && !tabs.includes(activeTab.value)) activeTab.value = tabs[0];
  },
  { immediate: true },
);

const sourceRevision = computed<SubtitleRevision | undefined>(() => {
  const track = sourceTrack.value;
  if (!track) return undefined;
  return track.revisions.find((item) => item.id === track.currentRevisionId) ?? track.revisions.at(-1);
});
/** 当前编辑 revision：译文模式是译文轨，源字幕模式退回源轨。 */
const editRevision = computed<SubtitleRevision | undefined>(
  () => translationRevision.value ?? (sourceOnly.value ? sourceRevision.value : undefined),
);
/** 擦除任务与保存使用同一条可编辑轨：译文模式用译文轨，擦除/提取模式用源轨。 */
const editTrack = computed(
  () => translationTrack.value ?? (sourceOnly.value ? sourceTrack.value : undefined),
);

function assetKind(assetId: string): "audio" | "video" {
  const asset = project.value?.assets.find((item) => item.id === assetId);
  return asset?.type === "video" ? "video" : "audio";
}

const sourceAssetId = computed(() => {
  const assets = project.value?.assets ?? [];
  const originalVideo = assets.find(
    (asset) => asset.type === "video" && asset.status === "ready" && asset.role === "original",
  );
  if (originalVideo) return originalVideo.id;
  const video = assets.find((asset) => asset.type === "video" && asset.status === "ready");
  if (video) return video.id;
  const audio = assets.find((asset) => asset.type === "audio" && asset.status === "ready");
  return audio?.id ?? "";
});

/**
 * 右侧页签决定左侧第二个预览位读取什么：
 * - 内容校正：译文/配音视频（translated_video，缺省回退 final_video）
 * - 字幕样式：成片视频（final_video，缺省回退 translated_video）
 * - 擦除校正：纯净视频（clean_video）
 * 同一角色有多个语种时优先当前编辑语种，再回退无语言标记的通用产物。
 */
const PREVIEW_ROLES: Record<McsTab, readonly AssetRole[]> = {
  // 译文视频 = 纯净版画面 + 实时叠加译文字幕，避免在已烧录字幕的视频上重复叠字。
  subtitle: ["clean_video", "translated_video", "final_video"],
  style: ["clean_video", "final_video", "translated_video"],
  erase: ["clean_video"],
};
const finalAsset = computed<Asset | undefined>(() => {
  const assets = (project.value?.assets ?? []).filter((asset) => asset.status === "ready");
  for (const role of PREVIEW_ROLES[activeTab.value]) {
    // 同一角色可能有历史产物和刚提交的二次擦除产物，默认预览最新一份。
    const list = assets
      .filter((asset) => asset.role === role)
      .sort((a, b) => Date.parse(b.importedAt) - Date.parse(a.importedAt));
    const found =
      list.find((asset) => asset.language === selectedLanguage.value) ??
      list.find((asset) => !asset.language) ??
      list[0];
    if (found) return found;
  }
  return undefined;
});
const finalAssetId = computed(() => finalAsset.value?.id ?? "");
const extractModeByRunId = computed<Record<string, string>>(() =>
  Object.fromEntries(
    (project.value?.runs ?? []).map((run) => [run.id, run.params?.extractMode ?? ""]),
  ),
);
/** 与项目卡片同源：同一构造保证条目数量一致，且每组只保留最新版本。 */
const downloadItems = computed(() =>
  buildProjectCardDownloadItems({
    projectName: project.value?.name ?? "",
    assets: project.value?.assets ?? [],
    runs: project.value?.runs ?? [],
    modeType: project.value?.runs.at(-1)?.modeType,
    extractModeByRunId: extractModeByRunId.value,
  }),
);
const downloadMenuOpen = ref(false);
const downloadMenuRoot = ref<HTMLElement | null>(null);
const sliceDialogOpen = ref(false);
/** 配音切片统一收进一个下载文件夹，避免下拉菜单被几十条切片撑乱。 */
const sliceDownloadItems = computed(() =>
  downloadItems.value.filter((item) => item.asset.role === "dub_audio"),
);
const regularDownloadItems = computed(() =>
  downloadItems.value.filter((item) => item.asset.role !== "dub_audio"),
);
/** 顶栏下载菜单与项目卡片同口径：按五类分区，逐句配音切片仍折叠为配音区文件夹。 */
const regularDownloadSections = computed(() =>
  groupDownloadItemsByCategory(
    regularDownloadItems.value,
    sliceDownloadItems.value.length ? ["dubbing"] : [],
  ),
);
function downloadSectionCount(section: DownloadCategorySection): number {
  if (section.category !== "dubbing") return section.items.length;
  return section.items.length + sliceDownloadItems.value.length;
}

function toggleDownloadMenu(): void {
  downloadMenuOpen.value = !downloadMenuOpen.value;
}

function openSliceDialog(): void {
  downloadMenuOpen.value = false;
  sliceDialogOpen.value = true;
}

function closeDownloadMenu(event: MouseEvent): void {
  if (downloadMenuRoot.value && !downloadMenuRoot.value.contains(event.target as Node)) {
    downloadMenuOpen.value = false;
  }
}

async function downloadProjectItem(item: ProjectDownloadItem): Promise<void> {
  downloadMenuOpen.value = false;
  sliceDialogOpen.value = false;
  if (apiMode === "unavailable") {
    notice.value = messageNotice("workbench.card.downloadDesktop");
    return;
  }
  try {
    const saved = await api.saveAsset({
      assetId: item.asset.id,
      suggestedName: item.filename,
    });
    if (saved) {
      notice.value = messageNotice("workbench.card.downloaded", { name: item.filename });
    }
  } catch {
    notice.value = messageNotice("workbench.card.downloadFailed");
  }
}
/** 只有纯净版画面才叠加实时译文字幕；已烧录成片/译文视频不重复叠字。 */
const stageSubtitleOverlay = computed(() => finalAsset.value?.role === "clean_video");

const mediaKind = computed<"audio" | "video">(() => assetKind(sourceAssetId.value));

const mediaDurationMs = computed(() => {
  const asset = project.value?.assets.find((item) => item.id === sourceAssetId.value);
  if (asset?.meta?.durationMs) return asset.meta.durationMs;
  return Math.max(0, ...translationSegments.value.map((segment) => segment.endMs));
});
const durationLabel = computed(() => formatDuration(mediaDurationMs.value));

const stageFinalLabel = computed(() => {
  switch (activeTab.value) {
    case "subtitle":
      return t("mcs.stage.translated");
    case "style":
      // 样式页预览的是成片效果：纯净版画面 + 实时字幕样式。
      return t("mcs.stage.final");
    case "erase":
      return t("mcs.stage.clean");
    default:
      return t("mcs.stage.final");
  }
});
const stageEmptyDescription = computed(() =>
  playbackSupported ? t("mcs.noMedia") : t("mcs.stage.previewDesktop"),
);
const stageFinalUnavailable = computed(() => t("mcs.stage.finalUnavailable"));

const languageOptions = computed(() =>
  translationTracks.value.map((track) => ({
    value: track.language,
    label: displayLanguageName(track.language, getLocale()),
  })),
);
const languageLabel = computed(() => {
  if (translationTrack.value) {
    return displayLanguageName(translationTrack.value.language, getLocale());
  }
  if (sourceOnly.value && sourceTrackLanguage.value) {
    return displayLanguageName(sourceTrackLanguage.value, getLocale());
  }
  return selectedLanguage.value;
});
/** 源字幕模式展示源语言；优先源轨自身语言，回退 Run 源语言。 */
const sourceTrackLanguage = computed(
  () => sourceTrack.value?.language ?? sourceLanguage.value,
);

/** 译文句段按 lineage 配对原文；缺失时按相同起止、最大重叠回退。 */
const editorRows = computed<EditorRow[]>(() => {
  // 源字幕模式没有译文轨：主编辑列就是源句本身，面板只渲染一列。
  if (sourceOnly.value) {
    return translationSegments.value.map((segment) => ({
      translation: segment,
      original: segment,
    }));
  }
  const originals = sourceSegments.value;
  const byId = new Map(originals.map((segment) => [segment.id, segment]));
  return translationSegments.value.map((translation) => {
    let original: Segment | undefined;
    for (const id of translation.lineage ?? []) {
      const found = byId.get(id);
      if (found) {
        original = found;
        break;
      }
    }
    if (!original) {
      original = originals.find(
        (item) => item.startMs === translation.startMs && item.endMs === translation.endMs,
      );
    }
    if (!original) {
      let bestOverlap = 0;
      for (const item of originals) {
        const overlap =
          Math.min(item.endMs, translation.endMs) - Math.max(item.startMs, translation.startMs);
        if (overlap > bestOverlap) {
          bestOverlap = overlap;
          original = item;
        }
      }
    }
    // 一句译文覆盖多句原文时（合并句/历史数据），原文列按重叠顺序拼接展示；
    // 这种展示行不直接编辑，避免把合并文本写回单句来源。
    const overlapping = originals
      .filter((item) => item.startMs < translation.endMs && item.endMs > translation.startMs)
      .sort((a, b) => a.startMs - b.startMs || a.endMs - b.endMs);
    if (overlapping.length > 1) {
      return {
        translation,
        original: {
          ...overlapping[0],
          text: overlapping.map((item) => item.text).join(" "),
        },
        originalMerged: true,
      };
    }
    return { translation, original };
  });
});

// ---- 校验与编辑 ----
function segmentKey(segment: Segment): string {
  return `${segment.startMs}:${segment.endMs}:${segment.text}`;
}

function parseTimestamp(input: string): number | null {
  const value = input.trim();
  if (value === "") return null;
  if (/^\d+(\.\d+)?$/.test(value)) return Math.round(Number(value) * 1000);
  const match = value.match(/^(?:(\d{1,2}):)?(\d{1,3}):(\d{1,2})(?:[.,](\d{1,3}))?$/);
  if (!match) return null;
  const hours = match[1] ? Number(match[1]) : 0;
  const minutes = Number(match[2]);
  const seconds = Number(match[3]);
  if (seconds > 59) return null;
  if (match[1] && minutes > 59) return null;
  const fraction = (match[4] ?? "").padEnd(3, "0").slice(0, 3);
  return (hours * 3600 + minutes * 60 + seconds) * 1000 + Number(fraction || "0");
}

const rowErrors = computed<Record<string, string[]>>(() => {
  const result: Record<string, string[]> = {};
  const duration = mediaDurationMs.value;
  translationSegments.value.forEach((segment, index) => {
    const draft = drafts[segment.id];
    const messages: string[] = [];
    if (draft) {
      if (parseTimestamp(draft.start) === null) messages.push(t("pipeline.editor.invalidTime"));
      if (parseTimestamp(draft.end) === null) messages.push(t("pipeline.editor.invalidTime"));
    }
    if (segment.startMs < 0) messages.push(t("pipeline.editor.negative"));
    if (segment.endMs <= segment.startMs) messages.push(t("pipeline.editor.invalidRange"));
    if (duration > 0 && segment.endMs > duration) {
      messages.push(t("pipeline.editor.outOfBounds", { duration: formatTimestamp(duration) }));
    }
    const previous = translationSegments.value[index - 1];
    if (previous && previous.endMs > segment.startMs) {
      messages.push(t("pipeline.editor.overlapPrev"));
    }
    const next = translationSegments.value[index + 1];
    if (next && segment.endMs > next.startMs) {
      messages.push(t("pipeline.editor.overlapNext"));
    }
    if (messages.length > 0) result[segment.id] = [...new Set(messages)];
  });
  return result;
});
const hasErrors = computed(() => Object.keys(rowErrors.value).length > 0);
const segmentsDirty = computed(() =>
  translationSegments.value.some(
    (segment) => baseline.value[segment.id] !== segmentKey(segment),
  ),
);
const sourceDirty = computed(() =>
  sourceSegments.value.some(
    (segment) => sourceBaseline.value[segment.id] !== segmentKey(segment),
  ),
);
/** 表单始终展示当前 effective style；只有用户实际改动后才产生 styleDirty。 */
const styleKey = computed(() => JSON.stringify(styleForm.value));
const styleDirty = computed(() => styleKey.value !== styleBaseline.value);
function eraseBlockKey(blocks: EraseBlock[]): string {
  return JSON.stringify(
    blocks.map((block) => [
      block.id ?? "",
      block.segmentId ?? "",
      block.startMs,
      block.endMs,
      block.bbox,
      block.source ?? "clean",
    ]),
  );
}
const eraseDirty = computed(
  () =>
    eraseBlockKey(eraseBlocks.value) !==
    eraseBlockKey(editRevision.value?.eraseBlocks ?? []),
);
const dirty = computed(
  () => segmentsDirty.value || styleDirty.value || sourceDirty.value || eraseDirty.value,
);
/** 译文 revision 记录的源 revision 与当前源轨不一致：可能仍基于旧原文。 */
const sourceStale = computed(() => {
  if (!translationTrack.value) return false;
  const currentSourceId = sourceRevision.value?.id ?? "";
  const inputRevisionId = translationRevision.value?.inputRevisionId ?? "";
  return Boolean(currentSourceId && inputRevisionId && inputRevisionId !== currentSourceId);
});
/** 旧 revision 没有 input_revision_id：无法确认，不宣称最新。 */
const sourceUnknown = computed(() => {
  if (!translationTrack.value) return false;
  const currentSourceId = sourceRevision.value?.id ?? "";
  return Boolean(currentSourceId && !translationRevision.value?.inputRevisionId);
});
const changedSegmentCount = computed(
  () =>
    translationSegments.value.filter(
      (segment) =>
        baseline.value[segment.id] === undefined ||
        baseline.value[segment.id] !== segmentKey(segment),
    ).length,
);
type SaveStatus = "saving" | "conflict" | "error" | "refresh-pending" | "dirty" | "saved";
const saveStatus = computed<SaveStatus>(() => {
  if (saving.value) return "saving";
  if (saveState.value === "conflict") return "conflict";
  if (saveState.value === "error") return "error";
  if (saveState.value === "refresh-pending") return "refresh-pending";
  if (dirty.value) return "dirty";
  return "saved";
});
const saveStatusText = computed(() => {
  switch (saveStatus.value) {
    case "saving":
      return t("mcs.save.saving");
    case "conflict":
      return t("mcs.save.conflict");
    case "error":
      return t("mcs.save.failed");
    case "refresh-pending":
      return t("mcs.save.refreshRequired");
    case "dirty":
      return t("mcs.save.dirty");
    default:
      return lastSavedAt.value
        ? t("mcs.save.savedAt", { time: lastSavedAt.value })
        : t("mcs.save.saved");
  }
});
/** 顶栏保存按钮与 Ctrl/Cmd+S 共用的可保存条件（同一保存入口）。 */
const canSave = computed(
  () =>
    Boolean(translationTrack.value || sourceOnly.value) &&
    dirty.value &&
    !saving.value &&
    !hasErrors.value &&
    saveState.value !== "refresh-pending",
);
/** 重新合成弹窗确认键的可用性；非法草稿由 startRemix 显示可读原因。 */
const remixDialogEnabled = computed(
  () => Boolean(translationTrack.value) && Boolean(runForLanguage.value),
);

function segmentWindow(segment: Segment): { startMs: number; endMs: number } {
  const draft = drafts[segment.id];
  const start = draft ? parseTimestamp(draft.start) : null;
  const end = draft ? parseTimestamp(draft.end) : null;
  return { startMs: start ?? segment.startMs, endMs: end ?? segment.endMs };
}

function isPersistedSegment(segment: Segment): boolean {
  return baseline.value[segment.id] !== undefined;
}
function lineageSources(segment: Segment): string[] {
  if (isPersistedSegment(segment)) return [segment.id];
  return segment.lineage ?? [];
}
function sourceLineageSources(segment: Segment): string[] {
  if (sourceBaseline.value[segment.id] !== undefined) return [segment.id];
  return segment.lineage ?? [];
}
function uniqueIds(ids: string[]): string[] {
  const seen = new Set<string>();
  return ids.filter((id) => {
    if (!id || seen.has(id)) return false;
    seen.add(id);
    return true;
  });
}
function nextLocalSegmentId(): string {
  localSegmentSeq += 1;
  return `new-${localSegmentSeq}`;
}
function digestText(text: string, revision: number): string {
  let hash = 5381;
  for (let i = 0; i < text.length; i += 1) {
    hash = ((hash << 5) + hash + text.charCodeAt(i)) >>> 0;
  }
  return `ui-${revision}-${hash.toString(16)}`;
}
function setDraftFor(segment: Segment): void {
  drafts[segment.id] = {
    start: formatTimestamp(segment.startMs),
    end: formatTimestamp(segment.endMs),
  };
}
function removeEditorRow(id: string): void {
  delete drafts[id];
  delete baseline.value[id];
}

const segmentActions = computed<Record<string, SegmentActionState>>(() => {
  const hasTrack = contentMode.value !== null;
  const result: Record<string, SegmentActionState> = {};
  translationSegments.value.forEach((segment, index) => {
    const next = translationSegments.value[index + 1];
    const errors = rowErrors.value[segment.id]?.length ?? 0;
    let mergeDisabledReason: string | undefined;
    if (!hasTrack) mergeDisabledReason = t("pipeline.editor.actionNoTrack");
    else if (!next) mergeDisabledReason = t("pipeline.editor.mergeLastRow");
    else if (errors > 0 || (rowErrors.value[next.id]?.length ?? 0) > 0) {
      mergeDisabledReason = t("pipeline.editor.mergeInvalidDraft");
    }
    let splitDisabledReason: string | undefined;
    if (!hasTrack) splitDisabledReason = t("pipeline.editor.actionNoTrack");
    else if (errors > 0) splitDisabledReason = t("pipeline.editor.splitInvalidDraft");
    else {
      const { startMs, endMs } = segmentWindow(segment);
      if (endMs - startMs < 2) splitDisabledReason = t("pipeline.editor.splitTooShort");
    }
    result[segment.id] = { mergeDisabledReason, splitDisabledReason };
  });
  return result;
});

function onSegmentText(id: string, value: string): void {
  const segment = translationSegments.value.find((item) => item.id === id);
  if (segment) segment.text = value;
}
function onSourceText(id: string, value: string): void {
  const segment = sourceSegments.value.find((item) => item.id === id);
  if (segment) segment.text = value;
}
function onSegmentTime(id: string, field: "start" | "end", value: string): void {
  const segment = translationSegments.value.find((item) => item.id === id);
  const draft = drafts[id];
  if (!segment || !draft) return;
  const sourceId = editorRows.value.find((row) => row.translation.id === id)?.original?.id;
  const source = sourceId
    ? sourceSegments.value.find((item) => item.id === sourceId)
    : undefined;
  draft[field] = value;
  const parsed = parseTimestamp(value);
  if (parsed === null) return;
  if (field === "start") {
    segment.startMs = parsed;
    if (source) source.startMs = parsed;
  } else {
    segment.endMs = parsed;
    if (source) source.endMs = parsed;
  }
}

function onMergeSegment(id: string): void {
  if (!contentMode.value) return;
  const index = translationSegments.value.findIndex((segment) => segment.id === id);
  const current = translationSegments.value[index];
  const next = translationSegments.value[index + 1];
  if (!current || !next) return;
  if (
    (rowErrors.value[current.id]?.length ?? 0) > 0 ||
    (rowErrors.value[next.id]?.length ?? 0) > 0
  ) {
    return;
  }
  const { startMs } = segmentWindow(current);
  const { endMs } = segmentWindow(next);
  // 合并译文时同步合并对应的原文句，保证原文/译文两列都反映合并结果。
  const rows = editorRows.value;
  const currentOriginal = rows.find((row) => row.translation.id === current.id)?.original;
  const nextOriginal = rows.find((row) => row.translation.id === next.id)?.original;
  if (
    translationTrack.value &&
    currentOriginal &&
    nextOriginal &&
    currentOriginal.id !== nextOriginal.id
  ) {
    const currentSourceIndex = sourceSegments.value.findIndex(
      (segment) => segment.id === currentOriginal.id,
    );
    const nextSourceIndex = sourceSegments.value.findIndex(
      (segment) => segment.id === nextOriginal.id,
    );
    if (currentSourceIndex >= 0 && nextSourceIndex >= 0) {
      const sourceText = [currentOriginal.text.trim(), nextOriginal.text.trim()]
        .filter(Boolean)
        .join(" ");
      const mergedSource: Segment = {
        id: nextLocalSegmentId(),
        startMs: currentOriginal.startMs,
        endMs: nextOriginal.endMs,
        text: sourceText,
        speaker: currentOriginal.speaker || nextOriginal.speaker || undefined,
        contentRevision: 1,
        contentDigest: digestText(sourceText, 1),
        lineage: uniqueIds([
          ...sourceLineageSources(currentOriginal),
          ...sourceLineageSources(nextOriginal),
        ]),
      };
      const removeIndexes = [currentSourceIndex, nextSourceIndex].sort((a, b) => b - a);
      for (const sourceIndex of removeIndexes) sourceSegments.value.splice(sourceIndex, 1);
      sourceSegments.value.splice(Math.min(currentSourceIndex, nextSourceIndex), 0, mergedSource);
    }
  }
  const text = [current.text.trim(), next.text.trim()].filter(Boolean).join(" ");
  const merged: Segment = {
    id: nextLocalSegmentId(),
    startMs,
    endMs,
    text,
    speaker: current.speaker || next.speaker || undefined,
    contentRevision: 1,
    contentDigest: digestText(text, 1),
    lineage: uniqueIds([...lineageSources(current), ...lineageSources(next)]),
  };
  removeEditorRow(current.id);
  removeEditorRow(next.id);
  translationSegments.value.splice(index, 2, merged);
  setDraftFor(merged);
  selectedSegmentId.value = merged.id;
  expandedSegmentId.value = null;
}

function nearestWhitespace(text: string, target: number): number | null {
  if (text.length === 0) return null;
  const clamped = Math.min(Math.max(target, 0), text.length);
  for (let offset = 0; offset <= text.length; offset += 1) {
    const after = clamped + offset;
    if (after < text.length && /\s/.test(text[after])) return after;
    const before = clamped - offset;
    if (before >= 0 && before < text.length && /\s/.test(text[before])) return before;
  }
  return null;
}

function splitTextByRatio(text: string, ratio: number): [string, string] {
  const target = Math.round(text.length * ratio);
  const splitAt = nearestWhitespace(text, target) ?? target;
  return [text.slice(0, splitAt).trim(), text.slice(splitAt).trim()];
}

function onSplitSegment(id: string): void {
  if (!contentMode.value) return;
  const index = translationSegments.value.findIndex((segment) => segment.id === id);
  const segment = translationSegments.value[index];
  if (!segment) return;
  if ((rowErrors.value[segment.id]?.length ?? 0) > 0) return;
  const { startMs, endMs } = segmentWindow(segment);
  if (endMs - startMs < 2) return;
  const mid = startMs + Math.floor((endMs - startMs) / 2);
  const ratio = (mid - startMs) / (endMs - startMs);
  const [leftText, rightText] = splitTextByRatio(segment.text, ratio);

  // 拆分译文时同步拆分对应的原文句，否则左侧原文列会一直停留在拆分前的整句。
  // 若当前行是多句原文合并展示（originalMerged），说明译文覆盖了多句原文，
  // 此时不强行拆单句原文，避免把合并展示误写成一句来源。
  const row = editorRows.value.find((item) => item.translation.id === id);
  const original = row && !row.originalMerged ? row.original : undefined;
  if (translationTrack.value && original && !original.text.includes("\n")) {
    const sourceIndex = sourceSegments.value.findIndex((item) => item.id === original.id);
    const sourceMid = Math.min(
      Math.max(mid, original.startMs + 1),
      original.endMs - 1,
    );
    if (
      sourceIndex >= 0 &&
      sourceMid > original.startMs &&
      sourceMid < original.endMs
    ) {
      const sourceRatio = (sourceMid - original.startMs) / (original.endMs - original.startMs);
      const [leftSourceText, rightSourceText] = splitTextByRatio(original.text, sourceRatio);
      if (leftSourceText && rightSourceText) {
        const sourceLineage = uniqueIds(sourceLineageSources(original));
        const leftSource: Segment = {
          id: nextLocalSegmentId(),
          startMs: original.startMs,
          endMs: sourceMid,
          text: leftSourceText,
          speaker: original.speaker,
          contentRevision: 1,
          contentDigest: digestText(leftSourceText, 1),
          lineage: sourceLineage,
        };
        const rightSource: Segment = {
          id: nextLocalSegmentId(),
          startMs: sourceMid,
          endMs: original.endMs,
          text: rightSourceText,
          speaker: original.speaker,
          contentRevision: 1,
          contentDigest: digestText(rightSourceText, 1),
          lineage: sourceLineage,
        };
        sourceSegments.value.splice(sourceIndex, 1, leftSource, rightSource);
        delete sourceBaseline.value[original.id];
      }
    }
  }

  const lineage = uniqueIds(lineageSources(segment));
  const left: Segment = {
    id: nextLocalSegmentId(),
    startMs,
    endMs: mid,
    text: leftText,
    speaker: segment.speaker,
    contentRevision: 1,
    contentDigest: digestText(leftText, 1),
    lineage,
  };
  const right: Segment = {
    id: nextLocalSegmentId(),
    startMs: mid,
    endMs,
    text: rightText,
    speaker: segment.speaker,
    contentRevision: 1,
    contentDigest: digestText(rightText, 1),
    lineage,
  };
  removeEditorRow(segment.id);
  translationSegments.value.splice(index, 1, left, right);
  setDraftFor(left);
  setDraftFor(right);
  selectedSegmentId.value = left.id;
  expandedSegmentId.value = null;
}

// ---- 撤销/重做快照 ----
const editorSignature = computed(() =>
  JSON.stringify({
    segments: translationSegments.value.map((segment) => ({
      id: segment.id,
      startMs: segment.startMs,
      endMs: segment.endMs,
      text: segment.text,
      speaker: segment.speaker ?? "",
      contentRevision: segment.contentRevision,
      contentDigest: segment.contentDigest,
      lineage: segment.lineage ?? [],
    })),
    source: sourceSegments.value.map((segment) => ({
      id: segment.id,
      startMs: segment.startMs,
      endMs: segment.endMs,
      text: segment.text,
      speaker: segment.speaker ?? "",
      contentRevision: segment.contentRevision,
      contentDigest: segment.contentDigest,
      lineage: segment.lineage ?? [],
    })),
    drafts: { ...drafts },
    style: styleForm.value,
    erase: eraseBlocks.value,
  }),
);
const canUndo = computed(() => undoPending.value !== null || undoStack.value.length > 0);
const canRedo = computed(() => redoStack.value.length > 0);

function commitPendingUndo(): void {
  if (undoTimer !== undefined) {
    clearTimeout(undoTimer);
    undoTimer = undefined;
  }
  if (undoPending.value === null) return;
  undoStack.value = [...undoStack.value, undoPending.value].slice(-50);
  redoStack.value = [];
  undoPending.value = null;
}

function clearSaveTimer(): void {
  if (saveTimer !== undefined) {
    clearTimeout(saveTimer);
    saveTimer = undefined;
  }
}

/** 输入/样式变化后的 1.5s 防抖；非法草稿和冲突态不自动提交。 */
function scheduleSave(): void {
  clearSaveTimer();
  if (
    hydrating ||
    loading.value ||
    saving.value ||
    !dirty.value ||
    hasErrors.value ||
    saveState.value === "conflict" ||
    saveState.value === "refresh-pending"
  ) {
    return;
  }
  saveTimer = setTimeout(() => {
    saveTimer = undefined;
    void saveNow("auto");
  }, AUTOSAVE_DELAY_MS);
}

watch(hasErrors, (errors) => {
  if (!errors) scheduleSave();
});

watch(
  editorSignature,
  (value, previous) => {
    if (hydrating || previous === undefined || value === previous) return;
    if (!applyingSnapshot) {
      // 连续输入/拖动合并为一个撤销步：保留这段连续修改开始前的状态。
      if (undoPending.value === null) undoPending.value = previous;
      if (undoTimer !== undefined) clearTimeout(undoTimer);
      undoTimer = setTimeout(() => {
        undoTimer = undefined;
        commitPendingUndo();
      }, 600);
    }
    // 自动保存覆盖普通编辑与撤销/重做；hydrate 期间不触发。
    scheduleSave();
  },
  { flush: "sync" },
);

function applyEditorSnapshot(raw: string): void {
  applyingSnapshot = true;
  try {
    const data = JSON.parse(raw) as {
      segments?: Segment[];
      source?: Segment[];
      drafts?: Record<string, { start: string; end: string }>;
      style?: SubtitleStyle;
      erase?: EraseBlock[];
    };
    if (data.segments) {
      translationSegments.value = data.segments.map((segment) => ({
        ...segment,
        lineage: segment.lineage ? [...segment.lineage] : undefined,
      }));
    }
    if (data.source) {
      sourceSegments.value = data.source.map((segment) => ({
        ...segment,
        lineage: segment.lineage ? [...segment.lineage] : undefined,
      }));
    }
    for (const key of Object.keys(drafts)) delete drafts[key];
    for (const [key, value] of Object.entries(data.drafts ?? {})) {
      drafts[key] = { ...value };
    }
    styleForm.value = { ...(data.style ?? {}) };
    eraseBlocks.value = (data.erase ?? []).map((block) => ({
      ...block,
      bbox: [...block.bbox] as [number, number, number, number],
    }));
    if (
      !selectedSegmentId.value ||
      !translationSegments.value.some((segment) => segment.id === selectedSegmentId.value)
    ) {
      selectedSegmentId.value = translationSegments.value[0]?.id ?? null;
    }
    if (
      expandedSegmentId.value &&
      !translationSegments.value.some((segment) => segment.id === expandedSegmentId.value)
    ) {
      expandedSegmentId.value = null;
    }
  } catch {
    // 快照损坏时保持当前状态。
  } finally {
    applyingSnapshot = false;
  }
}

function undo(): void {
  commitPendingUndo();
  const previous = undoStack.value.at(-1);
  if (previous === undefined) return;
  undoStack.value = undoStack.value.slice(0, -1);
  redoStack.value = [...redoStack.value, editorSignature.value].slice(-50);
  applyEditorSnapshot(previous);
}

function redo(): void {
  commitPendingUndo();
  const next = redoStack.value.at(-1);
  if (next === undefined) return;
  redoStack.value = redoStack.value.slice(0, -1);
  undoStack.value = [...undoStack.value, editorSignature.value].slice(-50);
  applyEditorSnapshot(next);
}

function hydrateEditor(): void {
  hydrating = true;
  try {
    const revision = editRevision.value;
    translationSegments.value = revision ? revision.segments.map((segment) => ({ ...segment })) : [];
    for (const key of Object.keys(drafts)) delete drafts[key];
    const nextBaseline: Record<string, string> = {};
    for (const segment of translationSegments.value) {
      setDraftFor(segment);
      nextBaseline[segment.id] = segmentKey(segment);
    }
    baseline.value = nextBaseline;
    const source = sourceRevision.value;
    sourceSegments.value = source ? source.segments.map((segment) => ({ ...segment })) : [];
    const nextSourceBaseline: Record<string, string> = {};
    for (const segment of sourceSegments.value) {
      nextSourceBaseline[segment.id] = segmentKey(segment);
    }
    sourceBaseline.value = nextSourceBaseline;
    styleForm.value = { ...effectiveStyle.value, ...(revision?.style ?? {}) };
    styleBaseline.value = JSON.stringify(styleForm.value);
    eraseBlocks.value = (revision?.eraseBlocks ?? []).map((block) => ({
      ...block,
      bbox: [...block.bbox] as [number, number, number, number],
    }));
    const kept = new Set(eraseBlocks.value.map((block) => block.id).filter(Boolean));
    eraseBlockRunState.value = Object.fromEntries(
      Object.entries({ ...readStoredEraseStates(), ...eraseBlockRunState.value }).filter(
        ([id, state]) => kept.has(id) && state !== "running",
      ),
    );
    eraseBlockBusy.value = Object.fromEntries(
      Object.entries(eraseBlockBusy.value).filter(([id]) => kept.has(id)),
    );
    if (
      !selectedSegmentId.value ||
      !translationSegments.value.some((segment) => segment.id === selectedSegmentId.value)
    ) {
      selectedSegmentId.value = translationSegments.value[0]?.id ?? null;
    }
    expandedSegmentId.value = null;
    candidatesBySegment.value = {};
    selectedCandidates.value = {};
    candidateError.value = null;
    // 保存/自动刷新后保留仍在的选框选择，避免缩放后突然失去手柄。
    if (
      selectedEraseBlockId.value &&
      !eraseBlocks.value.some((block) => block.id === selectedEraseBlockId.value)
    ) {
      selectedEraseBlockId.value = null;
    }
  } finally {
    hydrating = false;
    undoPending.value = null;
    undoStack.value = [];
    redoStack.value = [];
    if (undoTimer !== undefined) {
      clearTimeout(undoTimer);
      undoTimer = undefined;
    }
  }
}

/** 从 04 positions 产物读取 fps；失败时保持 30fps 兜底。 */
async function loadProjectFps(): Promise<void> {
  const requestedId = projectId.value;
  const assets = project.value?.assets ?? [];
  const candidates = [
    ...assets.filter((asset) => asset.status === "ready" && asset.name === "subtitle_positions.json"),
    ...assets.filter((asset) => asset.status === "ready" && asset.name === "srt_positions.json"),
  ];
  for (const asset of candidates) {
    try {
      const response = await fetch(`yaomu-asset://asset/${encodeURIComponent(asset.id)}`);
      if (!response.ok || projectId.value !== requestedId) continue;
      const data: unknown = await response.json();
      if (Array.isArray(data)) {
        const first = data.find(
          (item): item is { start_frame?: number; start_ms?: number } =>
            typeof item === "object" && item !== null,
        );
        if (
          first &&
          Number.isFinite(first.start_frame) &&
          Number.isFinite(first.start_ms) &&
          Number(first.start_ms) > 0
        ) {
          const fps = Number(first.start_frame) / (Number(first.start_ms) / 1000);
          if (fps > 1 && fps < 240) projectFps.value = fps;
          return;
        }
      } else if (typeof data === "object" && data !== null) {
        const fps = Number((data as { fps?: unknown }).fps);
        if (Number.isFinite(fps) && fps > 1 && fps < 240) {
          projectFps.value = fps;
          return;
        }
      }
    } catch {
      // 自定义协议在测试夹具/无桥环境不可用时保持兜底帧率。
    }
  }
}

/** 完整 Project 响应不含列表序号，补读一次摘要；失败时回退短 ID。 */
async function loadProjectSeq(): Promise<void> {
  try {
    const summaries = await api.listProjects();
    projectSeq.value = summaries.find((item) => item.id === projectId.value)?.seq;
  } catch {
    projectSeq.value = undefined;
  }
}

type LoadOutcome = "applied" | "stale" | "failed";

async function load(
  options: { force?: boolean; background?: boolean } = {},
): Promise<LoadOutcome> {
  const force = options.force === true;
  const background = options.background === true;
  const requestSeq = (loadSeq += 1);
  const ownsLoading = !background;
  const requestedId = projectId.value;
  // 自动恢复启动前：已有草稿/保存在飞时不发起读取，保留本地文本与基准 revision。
  if (!force && (saving.value || dirty.value || hasErrors.value)) {
    recoveryNotice.value = true;
    return "stale";
  }
  const token = projectReads.begin();
  if (ownsLoading) {
    loadingOwner = requestSeq;
    loading.value = true;
    loadError.value = null;
  }
  try {
    const next = await api.getProject(requestedId);
    // 旧 generation / 更早请求晚回：不写回项目、草稿或错误状态。
    if (!projectReads.current(token) || projectId.value !== requestedId) {
      if (!force) recoveryNotice.value = true;
      return "stale";
    }
    // 读取期间用户开始编辑或保存：自动恢复不得覆盖草稿；显式 save 后的强制刷新除外。
    if (!force && (saving.value || dirty.value || hasErrors.value)) {
      recoveryNotice.value = true;
      return "stale";
    }
    project.value = next;
    loadError.value = null;
    const translations = next.tracks.filter((track) => track.type === "translation");
    const caps = correctionCapabilities(next.runs, next.tracks);
    const hasSourceTrack = next.tracks.some((track) => track.type === "transcription");
    // 没有译文轨时，只要项目有源字幕/样式/擦除能力仍可进入对应页签；
    // 真正没有任何可校正内容时才按“无译文轨”拒绝。
    if (!translations.length && !hasSourceTrack && !caps.style && !caps.erase) {
      loadError.value = messageNotice("mcs.noTranslation");
      return "failed";
    }
    const queryLang = typeof route.query.lang === "string" ? route.query.lang : "";
    // 保存/轮询后的重载保留用户当前语种；仅首次进入按 query → 最后一轨回退。
    const preferred = selectedLanguage.value || queryLang;
    selectedLanguage.value =
      translations.find((track) => track.language === preferred)?.language ??
      translations.find((track) => track.language === queryLang)?.language ??
      translations.at(-1)?.language ??
      "";
    hydrateEditor();
    void loadProjectFps();
    // 自动保存/刷新是同一项目同一资产的重读：保留当前播放位置与播放态，避免画面跳回开头。
    resetStagePlayback({ preserve: true });
    recoveryNotice.value = false;
    saveRefreshPending.value = false;
    saveState.value = "idle";
    return "applied";
  } catch (err) {
    if (!projectReads.current(token) || projectId.value !== requestedId) {
      if (!force) recoveryNotice.value = true;
      return "stale";
    }
    // 后台恢复失败保留当前页面与草稿；只有前台初次加载/重试显示错误态。
    if (!background) loadError.value = errorNotice(err);
    return "failed";
  } finally {
    // 本请求拥有 loading 才结束；后发前台请求会接管，旧回包不提前清除。
    if (ownsLoading && loadingOwner === requestSeq) loading.value = false;
  }
}

/** 断开 Vue 响应式代理后再提交；Electron IPC 的结构化克隆不接收 Proxy。 */
function plainStyle(style: SubtitleStyle): SubtitleStyle {
  return {
    ...style,
    outline: style.outline ? { ...style.outline } : undefined,
    shadow: style.shadow ? { ...style.shadow } : undefined,
  };
}

function plainEraseBlockList(blocks: EraseBlock[]): EraseBlock[] {
  return blocks.map((block) => ({
    ...block,
    bbox: [...block.bbox] as [number, number, number, number],
  }));
}

/**
 * 整轨保存时，Core 只接受引用“本次提交里带稳定 ID 的句段”的擦除块。
 * 拆分/合并会删除旧句段 ID 或产生新句段（保存时 ID 为空），因此这些块的
 * segment_id 必须清空；擦除几何本来由 start/end + bbox 决定，不依赖句段关联。
 */
function eraseBlocksForSave(
  blocks: EraseBlock[],
  segments: Segment[],
  baselineMap: Record<string, string>,
): EraseBlock[] {
  const stableIds = new Set(
    segments.filter((segment) => baselineMap[segment.id] !== undefined).map((segment) => segment.id),
  );
  return plainEraseBlockList(blocks).map((block) => {
    if (!block.segmentId || stableIds.has(block.segmentId)) return block;
    return { ...block, segmentId: undefined };
  });
}

/** 按轨构造保存输入；新段规则与现有整轨保存一致。 */
function buildTrackSegments(segments: Segment[], baselineMap: Record<string, string>) {
  return segments.map((segment) => {
    const isNew = baselineMap[segment.id] === undefined;
    const changed = isNew || baselineMap[segment.id] !== segmentKey(segment);
    const contentRevision = isNew
      ? 1
      : changed
        ? segment.contentRevision + 1
        : segment.contentRevision;
    return {
      ...segment,
      id: isNew ? "" : segment.id,
      contentRevision,
      contentDigest: changed ? digestText(segment.text, contentRevision) : segment.contentDigest,
    };
  });
}

interface PersistOutcome {
  saved: SubtitleRevision;
  /** PUT 成功后权威重读是否已应用；false 时不得基于旧草稿继续放行审核。 */
  applied: boolean;
}

/**
 * 逐轨保存：原文轨先、译文轨后，各自使用自己的 base revision。
 * 一轨失败即停止；已成功轨更新基线，失败轨保留草稿，不伪造跨轨原子成功。
 */
async function persistCorrections(
  options: { notify?: boolean } = {},
): Promise<PersistOutcome | null> {
  const track = translationTrack.value;
  const source = sourceTrack.value;
  if ((!track && !sourceOnly.value) || saving.value || hasErrors.value) return null;
  const sourceNeedsSave = !sourceOnly.value && sourceDirty.value && Boolean(source);
  const primaryNeedsSave = segmentsDirty.value || styleDirty.value || eraseDirty.value;
  if (!sourceNeedsSave && !primaryNeedsSave) return null;
  saving.value = true;
  notice.value = null;
  let savedTranslation: SubtitleRevision | undefined;
  let savedPrimary: SubtitleRevision | undefined;
  try {
    if (sourceNeedsSave && source) {
      const sourceRev = sourceRevision.value;
      const savedSource = await api.saveSubtitle({
        trackId: source.id,
        baseRevisionId: sourceRev?.id ?? source.currentRevisionId,
        segments: buildTrackSegments(sourceSegments.value, sourceBaseline.value),
        // 源轨不可编辑样式/擦除；原样回传当前 revision，避免保存时丢占位块。
        style: sourceRev?.style ? plainStyle(sourceRev.style) : undefined,
        eraseBlocks: eraseBlocksForSave(
          sourceRev?.eraseBlocks ?? [],
          sourceSegments.value,
          sourceBaseline.value,
        ),
      });
      sourceSegments.value = savedSource.segments.map((segment) => ({ ...segment }));
      sourceBaseline.value = Object.fromEntries(
        savedSource.segments.map((segment) => [segment.id, segmentKey(segment)]),
      );
    }
    if (primaryNeedsSave) {
      if (track) {
        const revision = translationRevision.value;
        savedTranslation = await api.saveSubtitle({
          trackId: track.id,
          baseRevisionId: revision?.id ?? track.currentRevisionId,
          segments: buildTrackSegments(translationSegments.value, baseline.value),
          // 整轨替换：样式有改动时提交表单；否则回传当前 revision 的样式，
          // 避免只改文本时丢掉已有自定义样式。无 revision 样式时继续省略，
          // 保持“回退运行样式”的契约语义。擦除块始终回传已读块。
          style: styleDirty.value
            ? plainStyle(styleForm.value)
            : revision?.style
              ? plainStyle(revision.style)
              : undefined,
          eraseBlocks: eraseBlocksForSave(
            eraseBlocks.value,
            translationSegments.value,
            baseline.value,
          ),
        });
      } else if (source) {
        // 源字幕/擦除工具没有译文轨：主编辑区直接保存到源轨。
        const sourceRev = sourceRevision.value;
        savedPrimary = await api.saveSubtitle({
          trackId: source.id,
          baseRevisionId: sourceRev?.id ?? source.currentRevisionId,
          segments: buildTrackSegments(translationSegments.value, baseline.value),
          style: sourceRev?.style ? plainStyle(sourceRev.style) : undefined,
          eraseBlocks: eraseBlocksForSave(
            eraseBlocks.value,
            translationSegments.value,
            baseline.value,
          ),
        });
      }
    }
    // 全部成功后才做权威重读；force 只绕过 dirty 检查，不绕过代次校验。
    const outcome = await load({ force: true });
    if (outcome === "applied") {
      saveRefreshPending.value = false;
      recoveryNotice.value = false;
      saveState.value = "idle";
      // 保存成功只用标题下的“已保存 HH:mm”，不占用全局提示区。
      notice.value = null;
    } else {
      // PUT 已成功但快照未应用：保留草稿与旧基准，明确提示需重新读取，不自动重放 PUT。
      saveRefreshPending.value = true;
      saveState.value = "refresh-pending";
    }
    const savedRevision = translationRevision.value ?? savedTranslation ?? savedPrimary;
    if (!savedRevision) return null;
    return { saved: savedRevision, applied: outcome === "applied" };
  } catch (err) {
    saveState.value =
      err instanceof ApiError && err.code === "REVISION_CONFLICT" ? "conflict" : "error";
    notice.value = errorNotice(err, "mcs.saveFailed");
    return null;
  } finally {
    saving.value = false;
  }
}

function formatClock(date: Date): string {
  return date.toLocaleTimeString(getLocale(), { hour: "2-digit", minute: "2-digit" });
}

/**
 * 唯一保存入口：自动保存、显式 Save/Ctrl+S、离开守卫共用。
 * 自动保存/离开保存不弹成功提示；显式保存保留现有提示。
 */
async function saveNow(
  reason: "auto" | "manual" | "leave" = "manual",
): Promise<PersistOutcome | null> {
  clearSaveTimer();
  if (hydrating) return null;
  if (saving.value) {
    const pending = currentSave;
    if (pending) await pending;
    if (reason !== "leave" && dirty.value && !hasErrors.value) scheduleSave();
    return null;
  }
  if (
    !dirty.value ||
    hasErrors.value ||
    (!translationTrack.value && !sourceOnly.value) ||
    saveState.value === "refresh-pending"
  ) {
    return null;
  }
  const task = persistCorrections({ notify: reason === "manual" });
  currentSave = task;
  try {
    const outcome = await task;
    if (outcome?.applied) {
      saveState.value = "idle";
      lastSavedAt.value = formatClock(new Date());
    }
    return outcome;
  } finally {
    currentSave = null;
    if (dirty.value && !hasErrors.value) scheduleSave();
  }
}

async function saveCorrections(): Promise<void> {
  await saveNow("manual");
}

// ---- 离开守卫：先尝试保存；失败/冲突才确认，不静默丢稿 ----

onBeforeRouteLeave(async (to) => {
  if (allowLeave) return true;
  if (!dirty.value && !saving.value) return true;
  leaveTarget.value = to.fullPath;
  leaveError.value = null;
  const outcome = await saveNow("leave");
  const saved =
    outcome?.applied === true ||
    (!dirty.value && !saving.value && saveState.value === "idle");
  if (saved) {
    leaveTarget.value = null;
    leaveError.value = null;
    return true;
  }
  leaveDialogOpen.value = true;
  return false;
});

function onLeaveDialogVisibility(open: boolean): void {
  if (open) {
    leaveDialogOpen.value = true;
    return;
  }
  cancelLeave();
}

function cancelLeave(): void {
  leaveDialogOpen.value = false;
  leaveTarget.value = null;
  leaveError.value = null;
}

function proceedLeave(): void {
  const target = leaveTarget.value;
  allowLeave = true;
  leaveDialogOpen.value = false;
  leaveError.value = null;
  leaveTarget.value = null;
  if (!target) {
    allowLeave = false;
    return;
  }
  // 导航被取消/重复时恢复守卫，下一次离开仍会提示。
  void router.push(target).finally(() => {
    allowLeave = false;
  });
}

function discardAndLeave(): void {
  if (saving.value) return;
  proceedLeave();
}

async function saveAndLeave(): Promise<void> {
  if (!canSave.value) return;
  leaveError.value = null;
  const outcome = await saveNow("manual");
  if (!outcome) {
    if (saveState.value === "refresh-pending") {
      leaveDialogOpen.value = false;
      leaveTarget.value = null;
      return;
    }
    leaveError.value = noticeText.value || t("mcs.saveFailed");
    return;
  }
  if (!outcome.applied) {
    // PUT 已成功但权威重读未应用：留在本页并按现有提示重新读取，不带着旧视图离开。
    leaveDialogOpen.value = false;
    leaveTarget.value = null;
    return;
  }
  proceedLeave();
}

/** 窗口关闭/刷新由浏览器原生确认；页面内路由由 onBeforeRouteLeave 接管。 */
function onBeforeUnload(event: BeforeUnloadEvent): void {
  if (!dirty.value && !saving.value) return;
  event.preventDefault();
  event.returnValue = "";
}

// ---- 舞台播放（单一 playback 状态；源/成品资产均由 assetUrl 生成） ----
function setStageMode(mode: "source" | "final"): void {
  if (mode === "final" && !finalAssetId.value) return;
  stageMode.value = mode;
  stageCurrentMs.value = 0;
  const assetId = mode === "source" ? sourceAssetId.value : finalAssetId.value;
  if (!assetId) {
    playback.key = "";
    playback.assetId = "";
    playback.playing = false;
    playback.startMs = undefined;
    playback.endMs = undefined;
    return;
  }
  playback.key = `stage:${mode}`;
  playback.assetId = assetId;
  playback.kind = assetKind(assetId);
  playback.startMs = undefined;
  playback.endMs = undefined;
  playback.playing = false;
}

/**
 * 权威读取后把舞台指回可用资产；成品不存在时回退源素材。
 * preserve=true 时，若模式与资产未变化则保留当前时间、播放态与定位，仅同步资产类型。
 */
function resetStagePlayback(options: { preserve?: boolean } = {}): void {
  if (stageMode.value === "final" && !finalAssetId.value) stageMode.value = "source";
  const mode = stageMode.value;
  const assetId = mode === "source" ? sourceAssetId.value : finalAssetId.value;
  if (
    options.preserve &&
    assetId &&
    playback.assetId === assetId &&
    playback.key === `stage:${mode}`
  ) {
    const total = Math.max(0, mediaDurationMs.value);
    stageCurrentMs.value = Math.min(total, Math.max(0, stageCurrentMs.value));
    playback.kind = assetKind(assetId);
    return;
  }
  setStageMode(mode);
}

const stageSubtitleText = computed(
  () =>
    translationSegments.value.find(
      (segment) =>
        stageCurrentMs.value >= segment.startMs && stageCurrentMs.value <= segment.endMs,
    )?.text ?? "",
);
/** 译文预览样式：仅用于纯净版画面叠加，不写回 revision。 */
const stageSubtitleStyle = computed<Record<string, string>>(() => {
  const style = styleForm.value;
  const result: Record<string, string> = {};
  if (style.font && style.font.trim()) result.fontFamily = style.font.trim();
  if (style.align) result.textAlign = style.align;
  if (style.bold) result.fontWeight = "700";
  // 字号保留契约语义：0~1 相对短边，>1 为 1080p 基准像素；由舞台按实际画面换算。
  if (style.fontSize !== undefined && style.fontSize > 0) {
    result.fontSize = String(style.fontSize);
  }
  if (style.lineSpacing !== undefined) {
    result.lineHeight =
      style.lineSpacing >= 1 ? `${style.lineSpacing}px` : String(1 + style.lineSpacing);
  }
  if (style.background) result.background = style.background;

  // 描边/阴影：[0,1) 相对字号（em），≥1 为 1080p 基准像素。
  const cssLength = (value: number): string => (value < 1 ? `${value}em` : `${value}px`);
  if (style.outline?.color) {
    const width = style.outline.width ?? 2;
    result.textShadow = width > 0 ? `0 0 ${cssLength(width)} ${style.outline.color}` : "none";
  } else if (style.shadow?.color) {
    const x = style.shadow.x ?? 0;
    const y = style.shadow.y ?? 1;
    const blur = style.shadow.blur ?? 2;
    result.textShadow = `${cssLength(x)} ${cssLength(y)} ${cssLength(blur)} ${style.shadow.color}`;
  }
  if (style.y !== undefined) {
    // y 与 Core 同口径：0-1 相对、≥1 为 1080p 基准像素。
    const fraction = style.y > 1 ? style.y / 1080 : style.y;
    result.bottom = `${Math.max(2, Math.min(92, (1 - fraction) * 100))}%`;
  }
  // x 与 Core 同口径：0-1 相对画面宽，≥1 为 1920 基准像素；水平和垂直都用百分比
  // 定位，才能跟随画面实际比例缩放。默认 0.5 保持居中。
  const xValue = style.x ?? 0.5;
  const xPercent = Math.max(2, Math.min(98, xValue > 1 ? (xValue / 1920) * 100 : xValue * 100));
  const align = style.align ?? "center";
  result.left = `${xPercent}%`;
  result.right = "auto";
  if (align === "left") {
    result.transform = "translateX(0)";
    result.maxWidth = `${Math.max(10, Math.min(84, 96 - xPercent))}%`;
  } else if (align === "right") {
    result.transform = "translateX(-100%)";
    result.maxWidth = `${Math.max(10, Math.min(84, xPercent - 2))}%`;
  } else {
    result.transform = "translateX(-50%)";
    result.maxWidth = "84%";
  }
  return result;
});
const stageSegments = computed(() =>
  translationSegments.value.map((segment) => {
    const { startMs, endMs } = segmentWindow(segment);
    return { id: segment.id, startMs, endMs, text: segment.text };
  }),
);
const stageAuditionLabel = computed(() =>
  playback.kind === "audio" && playback.key.startsWith("candidate:")
    ? t("mcs.stage.audition")
    : "",
);
function onPlaybackError(): void {
  // AssetPlayer 的失败键固定为已注册的播放失败文案；不把运行时字符串当键。
  playback.playing = false;
  notice.value = messageNotice("pipeline.playback.failed");
}

// ---- 导出（默认 outputs；面板按 kind 校验当前交付绑定） ----
const exportRevisionId = computed(() => translationRevision.value?.id);
/**
 * 有 08 成片阶段的 Run 走交付审核门禁；纯字幕工具/克隆工具没有交付门禁，
 * 字幕导出按无 run_id 的工具导出处理，不能伪造审核门槛。
 */
const exportRunId = computed(() =>
  correctionCaps.value.style ? latestRunForLanguage.value?.id : undefined,
);
const bilingualAvailable = computed(() => Boolean(sourceRevision.value));
const exportPanelAvailable = computed(() => Boolean(translationTrack.value));

/** 打开导出面板时读取一次审核投影；晚回包不得覆盖已切换的语种/运行。 */
async function loadReviews(): Promise<void> {
  const run = latestRunForLanguage.value;
  const requestedId = projectId.value;
  const seq = (reviewsSeq += 1);
  reviewReadFailed.value = false;
  if (!run) {
    reviews.value = [];
    reviewsLoading.value = false;
    return;
  }
  reviewsLoading.value = true;
  try {
    const list = await api.listReviews(requestedId, run.id);
    if (
      seq !== reviewsSeq ||
      projectId.value !== requestedId ||
      latestRunForLanguage.value?.id !== run.id
    ) {
      return;
    }
    reviews.value = list;
  } catch {
    if (seq !== reviewsSeq || projectId.value !== requestedId) return;
    reviews.value = [];
    reviewReadFailed.value = true;
  } finally {
    if (seq === reviewsSeq) reviewsLoading.value = false;
  }
}

function openExport(): void {
  exportOpen.value = true;
  void loadReviews();
}

// ---- 重新合成（当前语种） ----
/** 右上角直接重新合成：打开进度面板并立即提交，不再经过“确认译文”步骤。 */
function openRemix(): void {
  remixChangedSegments.value = changedSegmentCount.value;
  remixStyleChanged.value = styleDirty.value;
  remixOpen.value = true;
  remixBusy.value = false;
  remixDone.value = false;
  remixStatus.value = null;
  remixError.value = null;
  void startRemix();
}

function stopRemixPolling(): void {
  remixSeq += 1;
  if (remixTimer !== undefined) {
    clearTimeout(remixTimer);
    remixTimer = undefined;
  }
}

function resetRemix(): void {
  stopRemixPolling();
  remixOpen.value = false;
  remixBusy.value = false;
  remixDone.value = false;
  remixStatus.value = null;
  remixError.value = null;
}

function isRemixCurrent(token: number): boolean {
  return token === remixSeq;
}

function mixNode(run: WorkflowRun) {
  return run.nodes.find((node) => node.key === "08_mix");
}

function cloneNodeStatus(run: WorkflowRun) {
  return run.nodes.find((node) => node.key === "07_clone")?.status;
}

async function pollRemix(runId: string, token: number): Promise<void> {
  const deadline = Date.now() + 5 * 60 * 1000;
  const tick = async (): Promise<void> => {
    remixTimer = undefined;
    if (!isRemixCurrent(token)) return;
    try {
      const run = await api.getRun(runId);
      if (!isRemixCurrent(token)) return;
      const mix = mixNode(run);
      const clone = cloneNodeStatus(run);
      if (run.status === "PAUSED" || run.status === "PAUSE_REQUESTED") {
        remixError.value = messageNotice("mcs.remix.paused");
        remixBusy.value = false;
        return;
      }
      if (mix?.status === "failed") {
        remixError.value = messageNotice("mcs.remix.failed");
        remixBusy.value = false;
        return;
      }
      if (
        mix?.status === "waiting_review" ||
        (mix?.status === "done" && TERMINAL_RUN_STATUS.has(run.status))
      ) {
        remixDone.value = true;
        remixBusy.value = false;
        remixStatus.value = messageNotice("mcs.remix.waitingDelivery");
        void load({ background: true });
        return;
      }
      if (mix?.status === "running") {
        remixStatus.value = messageNotice("mcs.remix.mixing");
      } else if (clone === "pending" || clone === "running") {
        remixStatus.value = messageNotice("mcs.remix.running");
      } else {
        remixStatus.value = messageNotice("mcs.remix.started");
      }
      if (TERMINAL_RUN_STATUS.has(run.status)) {
        if (mix?.status === "done") {
          remixDone.value = true;
          remixStatus.value = messageNotice("mcs.remix.done");
        } else {
          remixError.value = messageNotice("mcs.remix.failed");
        }
        remixBusy.value = false;
        return;
      }
    } catch (err) {
      if (!isRemixCurrent(token)) return;
      remixError.value = errorNotice(err, "mcs.remix.failed");
      remixBusy.value = false;
      return;
    }
    if (!isRemixCurrent(token)) return;
    if (Date.now() < deadline) {
      remixTimer = setTimeout(() => void tick(), 1500);
    } else {
      remixError.value = messageNotice("mcs.remix.timeout");
      remixBusy.value = false;
    }
  };
  await tick();
}

/**
 * 确认当前 revision：必要时先保存，然后只放行与当前 (run, language, revision)
 * 精确匹配的 pending translation gate（携带 currentBinding，由 Core 复核）；
 * 找不到当前绑定就 fail closed，绝不按摘要裸批。
 */
async function startRemix(): Promise<void> {
  if (remixBusy.value) return;
  const run = runForLanguage.value;
  if (!run) {
    remixError.value = latestRunForLanguage.value
      ? messageNotice("mcs.remix.terminal")
      : messageNotice("mcs.remix.needRun");
    return;
  }
  if (run.status === "PAUSED" || run.status === "PAUSE_REQUESTED") {
    remixError.value = messageNotice("mcs.remix.paused");
    return;
  }
  if (hasErrors.value) {
    remixError.value = messageNotice("mcs.remix.fixErrors");
    return;
  }
  remixSeq += 1;
  const token = remixSeq;
  remixBusy.value = true;
  remixDone.value = false;
  remixStatus.value = null;
  remixError.value = null;
  try {
    if (dirty.value) {
      const outcome = await persistCorrections();
      if (!isRemixCurrent(token)) return;
      if (!outcome) {
        remixBusy.value = false;
        remixError.value = notice.value?.error ? notice.value : messageNotice("mcs.saveFailed");
        return;
      }
      if (!outcome.applied || translationRevision.value?.id !== outcome.saved.id) {
        // 快照未应用或权威重读已指向其他 revision：不能基于旧草稿放行审核。
        remixBusy.value = false;
        remixError.value = messageNotice("mcs.remix.refreshRequired");
        return;
      }
    }
    const revision = translationRevision.value;
    if (!revision) {
      remixBusy.value = false;
      remixError.value = messageNotice("mcs.remix.noPending");
      return;
    }
    const reviews: ReviewGate[] = await api.listReviews(projectId.value, run.id);
    if (!isRemixCurrent(token)) return;
    const view = translationReviewView(reviews, {
      runId: run.id,
      language: selectedLanguage.value,
      revisionId: revision.id,
    });
    if (view.projectionUnknown) {
      // 旧 Core 未提供 current_bindings：不能猜当前门槛，更不能按摘要裸批。
      remixBusy.value = false;
      remixError.value = messageNotice("mcs.remix.unknownBinding");
      return;
    }
    const current = view.current;
    if (!current) {
      remixBusy.value = false;
      remixError.value = messageNotice("mcs.remix.noPending");
      return;
    }
    if (current.gate.status === "pending") {
      await api.approveReview({
        reviewId: current.gate.id,
        revisionDigest: current.gate.revisionDigest,
        type: "translation",
        currentBinding: current.binding,
      });
      if (!isRemixCurrent(token)) return;
    }
    remixStatus.value = messageNotice("mcs.remix.started");
    await pollRemix(run.id, token);
  } catch (err) {
    if (!isRemixCurrent(token)) return;
    remixBusy.value = false;
    remixError.value = errorNotice(err, "mcs.remix.failed");
  }
}

function goDelivery(): void {
  remixOpen.value = false;
  void router.push(`/projects/${projectId.value}/pipeline`);
}

/**
 * 页面级快捷键：Ctrl/Cmd+S 走唯一保存入口；Ctrl/Cmd+Enter 打开重新合成；
 * Ctrl/Cmd+Z（Shift 重做）在非输入控件上执行本地撤销/重做；1/2/3 切换页签；
 * ? 打开快捷键帮助。输入法组合、对话框焦点、输入控件与本页不可用状态都不拦截。
 */
function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  return Boolean(target.closest('input, textarea, select, [contenteditable="true"]'));
}
function inDialog(target: EventTarget | null): boolean {
  return target instanceof Element && Boolean(target.closest('[role="dialog"]'));
}

function onPageKeydown(event: KeyboardEvent): void {
  if (event.defaultPrevented || event.isComposing) return;
  const target = event.target;
  const mod = event.ctrlKey || event.metaKey;
  const key = event.key.toLowerCase();
  if (mod && !event.altKey && !event.shiftKey && key === "s") {
    if (inDialog(target)) return;
    event.preventDefault();
    if (canSave.value) void saveCorrections();
    return;
  }
  if (inDialog(target)) return;
  if (mod && !event.altKey) {
    if (event.key === "Enter" && !event.shiftKey) {
      event.preventDefault();
      if (
        !remixBusy.value &&
        !saving.value &&
        translationTrack.value &&
        runForLanguage.value
      ) {
        openRemix();
      }
      return;
    }
    if (key === "z" && !isEditableTarget(target)) {
      event.preventDefault();
      if (event.shiftKey) redo();
      else undo();
    }
    return;
  }
  if (!mod && !event.altKey && !isEditableTarget(target)) {
    if (event.key === "Escape" && eraseDrawingArmed.value) {
      event.preventDefault();
      eraseDrawingArmed.value = false;
      return;
    }
    if (event.key === "?") {
      event.preventDefault();
      shortcutsOpen.value = true;
      return;
    }
    if (!event.shiftKey) {
      const numeric = Number(event.key);
      if (Number.isInteger(numeric) && numeric >= 1 && numeric <= availableTabs.value.length) {
        const tab = availableTabs.value[numeric - 1];
        if (tab) {
          event.preventDefault();
          activeTab.value = tab;
        }
      }
    }
  }
}

// ---- 候选 ----
const expandedCandidates = computed(() =>
  expandedSegmentId.value ? candidatesBySegment.value[expandedSegmentId.value] ?? [] : [],
);
const expandedCandidateId = computed(() =>
  expandedSegmentId.value ? selectedCandidates.value[expandedSegmentId.value] : undefined,
);
const candidateLanguage = computed(() => translationTrack.value?.language ?? "");
/** 参考句选项：当前句 + 同语种所有译文句（序号即句段顺序）。 */
const candidateReferenceOptions = computed(() => [
  { value: "", label: t("pipeline.candidates.referenceCurrent") },
  ...editorRows.value.map((row, index) => {
    // 参考音色来自该句原文音轨；下拉同时带出原文与译文，避免只看到译文时无法判断原声内容。
    const original = row.original?.text.trim() ?? "";
    const translation = row.translation.text.trim();
    const content =
      original && translation && original !== translation
        ? `${original} · ${translation}`
        : original || translation;
    const clipped = content.length > 42 ? `${content.slice(0, 42)}…` : content;
    return {
      value: row.translation.id,
      label: `${String(index + 1).padStart(2, "0")} · ${clipped}`,
    };
  }),
]);

/**
 * 候选生成绑定最近一次 Run（Core 取项目最新 Run 派发）。已成功 Run 在完成后
 * 仍允许句级重抽（Core 只执行 07 收尾，不重开 Run）；失败/部分/取消的 Run
 * 会拒绝新执行，界面不再发起请求，避免把可预期的状态提示成“候选生成失败”。
 */
const candidateGenerationAllowed = computed(() => {
  const runs = [...(project.value?.runs ?? [])].sort(
    (a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt),
  );
  const run = runs.at(-1);
  if (!run) return false;
  if (
    run.status === "FAILED" ||
    run.status === "PARTIAL" ||
    run.status === "CANCELED"
  ) {
    return false;
  }
  if (!run.nodes.some((node) => node.key === "07_clone")) return false;
  return run.languages.includes(candidateLanguage.value);
});
const candidateTerminalHint = computed(() =>
  candidateGenerationAllowed.value ? "" : t("pipeline.candidates.terminal"),
);

function delay(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function readCandidates(
  segmentId: string,
  language: string,
  knownCount: number,
  expectedCount = 1,
): Promise<AudioCandidate[]> {
  const target = knownCount + Math.max(1, expectedCount);
  const deadline = Date.now() + 90_000;
  let list = await api.listCandidates(segmentId, language);
  while (Date.now() < deadline) {
    if (list.length >= target) return list;
    await delay(500);
    list = await api.listCandidates(segmentId, language);
  }
  if (list.length < target) notice.value = messageNotice("pipeline.candidates.pending");
  return list;
}

async function restoreSelectionFor(segmentId: string | null): Promise<void> {
  if (!segmentId || !candidateLanguage.value) return;
  try {
    const selection = await api.getSelection(segmentId, candidateLanguage.value);
    if (selection) {
      selectedCandidates.value = {
        ...selectedCandidates.value,
        [segmentId]: selection.candidateId,
      };
    }
  } catch {
    // 保持空选择，用户可以重新选择。
  }
}

/** 展开行时只读回已有候选（不隐式创建 TTS 任务）；生成由显式按钮触发。 */
async function loadCandidatesFor(segmentId: string): Promise<void> {
  if (!segmentId || !candidateLanguage.value) return;
  candidateLoading.value = true;
  candidateError.value = null;
  try {
    if (!selectedCandidates.value[segmentId]) await restoreSelectionFor(segmentId);
    const list = await api.listCandidates(segmentId, candidateLanguage.value);
    candidatesBySegment.value = { ...candidatesBySegment.value, [segmentId]: list };
  } catch (err) {
    candidateError.value = errorNotice(err, "pipeline.candidates.error");
  } finally {
    candidateLoading.value = false;
  }
}

function toggleCandidates(id: string): void {
  if (!hasClone.value) return;
  if (expandedSegmentId.value === id) {
    expandedSegmentId.value = null;
    return;
  }
  if (expandedSegmentId.value !== id) candidateReferenceId.value = "";
  selectedSegmentId.value = id;
  expandedSegmentId.value = id;
  candidateError.value = null;
  // 每次展开都从 Core 重读，避免抽卡追加后仍展示旧的候选缓存。
  void loadCandidatesFor(id);
}

async function ensureCandidates(force = false): Promise<void> {
  const segmentId = selectedSegmentId.value;
  if (!segmentId || !candidateLanguage.value) return;
  if (!force && candidatesBySegment.value[segmentId]) return;
  candidateLoading.value = true;
  candidateError.value = null;
  try {
    if (!selectedCandidates.value[segmentId]) await restoreSelectionFor(segmentId);
    let candidates = force
      ? candidatesBySegment.value[segmentId] ?? []
      : await api.listCandidates(segmentId, candidateLanguage.value);
    if (force || candidates.length === 0) {
      if (!candidateGenerationAllowed.value) {
        // 运行已结束：只读回既有候选，不再派发新任务。
        if (force) notice.value = messageNotice("pipeline.candidates.terminal");
      } else {
        const drawCount = force
          ? Math.min(MAX_DRAW_COUNT, Math.max(1, candidateCount.value))
          : 1;
        const knownCount = force ? candidates.length : 0;
        await api.generateCandidates({
          segmentId,
          language: candidateLanguage.value,
          referenceSegmentId: candidateReferenceId.value || undefined,
          candidateCount: drawCount,
        });
        candidates = await readCandidates(
          segmentId,
          candidateLanguage.value,
          knownCount,
          drawCount,
        );
      }
    }
    candidatesBySegment.value = { ...candidatesBySegment.value, [segmentId]: candidates };
  } catch (err) {
    candidateError.value = errorNotice(err, "pipeline.candidates.error");
  } finally {
    candidateLoading.value = false;
  }
}

function setCandidateCount(value: number): void {
  candidateCount.value = Math.min(MAX_DRAW_COUNT, Math.max(1, Math.floor(value) || 1));
}

// ---- 擦除块：视频上拖拽框选，随当前译文 revision 一起保存 ----
let eraseSeq = 0;
function nextEraseBlockId(): string {
  eraseSeq += 1;
  return `local-eb-${Date.now().toString(36)}-${eraseSeq}`;
}

const eraseEditable = computed(
  () => playbackSupported && mediaKind.value === "video" && Boolean(sourceAssetId.value),
);
const MAX_ERASE_BLOCK_AREA = 90000;
const eraseBlockTooLarge = computed(() =>
  eraseBlocks.value.some(
    (block) =>
      (block.bbox[2] - block.bbox[0]) * (block.bbox[3] - block.bbox[1]) >
      MAX_ERASE_BLOCK_AREA,
  ),
);
function setEraseRunState(ids: string[], state: EraseBlockRunState): void {
  if (ids.length === 0) return;
  const next = { ...eraseBlockRunState.value };
  for (const id of ids) next[id] = state;
  eraseBlockRunState.value = next;
}

function setEraseBlockBusy(ids: string[], busy: boolean): void {
  if (ids.length === 0) return;
  const next = { ...eraseBlockBusy.value };
  for (const id of ids) {
    if (busy) next[id] = true;
    else delete next[id];
  }
  eraseBlockBusy.value = next;
}

const eraseSubmittable = computed(
  () =>
    eraseBlocks.value.length > 0 &&
    !eraseBlockTooLarge.value &&
    !eraseBusy.value &&
    Boolean(translationTrack.value) &&
    Boolean(translationRevision.value) &&
    !hasErrors.value &&
    saveState.value !== "refresh-pending",
);

function addEraseBlock(input: {
  startMs: number;
  endMs: number;
  bbox: [number, number, number, number];
  segmentId?: string;
  source?: "clean" | "source";
}): void {
  const block: EraseBlock = {
    id: nextEraseBlockId(),
    segmentId: input.segmentId,
    startMs: Math.max(0, Math.round(input.startMs)),
    endMs: Math.max(1, Math.round(input.endMs)),
    bbox: [...input.bbox],
    source: input.source ?? "clean",
  };
  if (block.endMs <= block.startMs) block.endMs = block.startMs + 500;
  eraseBlocks.value = [...eraseBlocks.value, block];
  selectedEraseBlockId.value = block.id ?? null;
  if (block.id) setEraseRunState([block.id], "idle");
  eraseDrawingArmed.value = false;
  notice.value = messageNotice("mcs.erase.added");
}

/**
 * 进入/退出框选准备态：不预建固定选框、不改播放头；只在用户于画面拖拽后创建选框。
 * 进入时暂停在当前帧并确保舞台落在可框选的视频源上。
 */
function toggleEraseDrawing(): void {
  if (!eraseEditable.value) return;
  if (eraseDrawingArmed.value) {
    eraseDrawingArmed.value = false;
    return;
  }
  eraseDrawingArmed.value = true;
  playback.playing = false;
  // 试听候选等音频播放会把舞台切到音频；进入框选前同步回当前模式的视频资产。
  resetStagePlayback({ preserve: true });
}

/** 选中选框时把预览定位到该选框的起始帧，方便直接核对擦除区间。 */
function selectEraseBlock(id: string): void {
  selectedEraseBlockId.value = id;
  const block = eraseBlocks.value.find((item) => item.id === id);
  if (!block) return;
  seekStageMs(block.startMs);
}

function removeEraseBlock(id: string): void {
  eraseBlocks.value = eraseBlocks.value.filter((block) => block.id !== id);
  if (selectedEraseBlockId.value === id) selectedEraseBlockId.value = null;
  const states = { ...eraseBlockRunState.value };
  delete states[id];
  eraseBlockRunState.value = states;
  const busy = { ...eraseBlockBusy.value };
  delete busy[id];
  eraseBlockBusy.value = busy;
  notice.value = messageNotice("mcs.erase.cleared.one");
}

function clearEraseBlocks(): void {
  if (eraseBlocks.value.length === 0) return;
  eraseBlocks.value = [];
  selectedEraseBlockId.value = null;
  eraseBlockRunState.value = {};
  eraseBlockBusy.value = {};
  notice.value = messageNotice("mcs.erase.cleared");
}

function updateEraseBlock(
  id: string,
  patch: { startMs?: number; endMs?: number; bbox?: [number, number, number, number] },
): void {
  eraseBlocks.value = eraseBlocks.value.map((block) => {
    if (block.id !== id) return block;
    return {
      ...block,
      ...patch,
      bbox: patch.bbox ? [...patch.bbox] : block.bbox,
    };
  });
  // 几何/时间被修改后，旧的“已完成”不再可信，需重新提交。
  setEraseRunState([id], "idle");
}

async function runEraseTasks(
  result: { taskIds: string[]; tasks: Array<{ taskId: string; blockIds: string[] }> },
  relevantIds: string[],
): Promise<boolean> {
  const blocksByTask = new Map<string, string[]>();
  if (result.tasks.length > 0) {
    for (const task of result.tasks) blocksByTask.set(task.taskId, task.blockIds);
  } else {
    for (const taskId of result.taskIds) blocksByTask.set(taskId, relevantIds);
  }
  setEraseRunState(relevantIds, "running");
  eraseStatus.value = messageNotice("mcs.erase.running");
  if (eraseCancelRequested) {
    for (const taskId of result.taskIds) {
      try {
        await api.cancelTask(taskId);
      } catch {
        // 任务可能已结束；取消是尽力而为。
      }
    }
    return false;
  }
  const generation = ++erasePollGeneration;
  const pending = new Set(result.taskIds);
  activeEraseTaskIds = [...pending];
  let failed = false;
  // 以后端任务终态为准持续轮询；不在前端伪造 10 分钟超时。
  while (pending.size > 0) {
    await delay(1500);
    if (generation !== erasePollGeneration) return false;
    for (const taskId of [...pending]) {
      if (generation !== erasePollGeneration) return false;
      const task = await api.getTask(taskId);
      if (generation !== erasePollGeneration) return false;
      const ids = blocksByTask.get(taskId) ?? relevantIds;
      if (task.status === "SUCCEEDED") {
        setEraseRunState(ids, "done");
        pending.delete(taskId);
      } else if (task.status === "FAILED" || task.status === "CANCELED") {
        setEraseRunState(ids, "failed");
        failed = true;
        pending.delete(taskId);
      }
      activeEraseTaskIds = [...pending];
    }
  }
  activeEraseTaskIds = [];
  await load({ force: true });
  stageMode.value = "final";
  stageCurrentMs.value = 0;
  resetStagePlayback();
  if (failed) {
    eraseError.value = messageNotice("mcs.erase.failed");
    eraseStatus.value = null;
    return false;
  }
  eraseStatus.value = messageNotice("mcs.erase.done");
  notice.value = messageNotice("mcs.erase.done");
  return true;
}

async function cancelEraseTasks(): Promise<void> {
  if (!eraseBusy.value) return;
  eraseCancelRequested = true;
  erasePollGeneration += 1;
  const taskIds = [...activeEraseTaskIds];
  activeEraseTaskIds = [];
  for (const taskId of taskIds) {
    try {
      await api.cancelTask(taskId);
    } catch {
      // 任务可能已结束；取消是尽力而为，不覆盖真实终态。
    }
  }
  const blockIds = eraseBlocks.value
    .map((block) => block.id)
    .filter((id): id is string => Boolean(id));
  setEraseRunState(blockIds, "idle");
  eraseStatus.value = null;
  eraseError.value = null;
}

async function submitEraseBlocks(): Promise<void> {
  if (eraseBusy.value) return;
  if (eraseBlocks.value.length === 0) {
    eraseError.value = messageNotice("mcs.erase.needBlocks");
    return;
  }
  if (eraseBlockTooLarge.value) {
    eraseError.value = messageNotice("mcs.erase.tooLarge");
    return;
  }
  if (hasErrors.value) {
    eraseError.value = messageNotice("mcs.erase.failed");
    return;
  }
  eraseCancelRequested = false;
  eraseBusy.value = true;
  eraseError.value = null;
  eraseStatus.value = messageNotice("mcs.erase.submitting");
  const ids = eraseBlocks.value.map((block) => block.id).filter((id): id is string => Boolean(id));
  try {
    if (dirty.value) {
      const outcome = await saveNow("manual");
      if (!outcome?.applied) {
        eraseError.value = notice.value ?? messageNotice("mcs.erase.failed");
        eraseStatus.value = null;
        return;
      }
    }
    const track = editTrack.value;
    const revision = editRevision.value;
    if (!track || !revision) {
      eraseError.value = messageNotice("mcs.erase.failed");
      return;
    }
    const result = await api.executeEraseBlocks({
      projectId: projectId.value,
      trackId: track.id,
      revisionId: revision.id,
      fps: projectFps.value,
      blockIds: ids,
    });
    if (result.taskIds.length === 0) {
      eraseError.value = messageNotice("mcs.erase.failed");
      return;
    }
    await runEraseTasks(result, ids);
  } catch (err) {
    setEraseRunState(ids, "failed");
    eraseError.value = errorNotice(err, "mcs.erase.failed");
    eraseStatus.value = null;
  } finally {
    eraseBusy.value = false;
  }
}

async function rerunEraseBlock(id: string): Promise<void> {
  if (eraseBusy.value || eraseBlockBusy.value[id]) return;
  const block = eraseBlocks.value.find((item) => item.id === id);
  if (!block) return;
  const area = (block.bbox[2] - block.bbox[0]) * (block.bbox[3] - block.bbox[1]);
  if (area > MAX_ERASE_BLOCK_AREA) {
    eraseError.value = messageNotice("mcs.erase.tooLarge");
    return;
  }
  if (hasErrors.value) {
    eraseError.value = messageNotice("mcs.erase.failed");
    return;
  }
  eraseCancelRequested = false;
  eraseBusy.value = true;
  eraseError.value = null;
  eraseStatus.value = messageNotice("mcs.erase.submitting");
  setEraseBlockBusy([id], true);
  try {
    if (dirty.value) {
      const outcome = await saveNow("manual");
      if (!outcome?.applied) {
        eraseError.value = notice.value ?? messageNotice("mcs.erase.failed");
        eraseStatus.value = null;
        return;
      }
    }
    const track = editTrack.value;
    const revision = editRevision.value;
    if (!track || !revision) {
      eraseError.value = messageNotice("mcs.erase.failed");
      return;
    }
    const result = await api.executeEraseBlocks({
      projectId: projectId.value,
      trackId: track.id,
      revisionId: revision.id,
      fps: projectFps.value,
      blockIds: [id],
    });
    if (result.taskIds.length === 0) {
      eraseError.value = messageNotice("mcs.erase.failed");
      return;
    }
    await runEraseTasks(result, [id]);
  } catch (err) {
    setEraseRunState([id], "failed");
    eraseError.value = errorNotice(err, "mcs.erase.failed");
    eraseStatus.value = null;
  } finally {
    setEraseBlockBusy([id], false);
    eraseBusy.value = false;
  }
}

function regenerateCandidates(): void {
  const segmentId = expandedSegmentId.value;
  if (segmentId) selectedSegmentId.value = segmentId;
  void ensureCandidates(true);
}

async function chooseCandidate(candidateId: string): Promise<void> {
  const segmentId = selectedSegmentId.value;
  if (!segmentId) return;
  try {
    await api.selectCandidate(segmentId, candidateLanguage.value, candidateId);
    selectedCandidates.value = { ...selectedCandidates.value, [segmentId]: candidateId };
    notice.value = messageNotice("pipeline.candidates.selectedNotice");
  } catch (err) {
    notice.value = errorNotice(err);
  }
}

// ---- 播放 ----
function ensurePlaybackSupported(): boolean {
  if (playbackSupported) return true;
  notice.value = messageNotice("pipeline.playback.desktopOnly");
  return false;
}

function startPlayback(target: {
  key: string;
  assetId: string;
  kind: "audio" | "video";
  startMs?: number;
  endMs?: number;
}): void {
  playback.key = target.key;
  playback.assetId = target.assetId;
  playback.kind = target.kind;
  playback.startMs = target.startMs;
  playback.endMs = target.endMs;
  playback.playing = true;
}

function auditionSegment(id: string): void {
  if (!ensurePlaybackSupported()) return;
  if (!sourceAssetId.value) {
    notice.value = messageNotice("mcs.noMedia");
    return;
  }
  const segment = translationSegments.value.find((item) => item.id === id);
  if (!segment) return;
  const { startMs, endMs } = segmentWindow(segment);
  if (startMs < 0 || endMs <= startMs) return;
  const key = `segment:${id}`;
  if (stageMode.value !== "source") stageMode.value = "source";
  if (
    playback.key === key &&
    playback.assetId === sourceAssetId.value &&
    playback.startMs === startMs &&
    playback.endMs === endMs
  ) {
    playback.playing = !playback.playing;
    return;
  }
  startPlayback({
    key,
    assetId: sourceAssetId.value,
    kind: mediaKind.value,
    startMs,
    endMs,
  });
  stageCurrentMs.value = startMs;
}

function auditionCandidate(candidateId: string): void {
  if (!ensurePlaybackSupported()) return;
  const candidate = expandedCandidates.value.find((item) => item.id === candidateId);
  if (!candidate) return;
  const key = `candidate:${candidateId}`;
  if (playback.key === key) {
    playback.playing = !playback.playing;
    return;
  }
  startPlayback({ key, assetId: candidate.audioAssetId, kind: "audio" });
}

const auditionableSegments = computed<Record<string, boolean>>(() => {
  const hasSource = Boolean(sourceAssetId.value);
  const result: Record<string, boolean> = {};
  for (const segment of translationSegments.value) {
    const { startMs, endMs } = segmentWindow(segment);
    result[segment.id] = hasSource && startMs >= 0 && endMs > startMs;
  }
  return result;
});

// 行内候选的生成/选择/试听都以 selectedSegmentId 为准；选中行变化时收起旧展开行，
// 避免把 A 行的候选操作写到 B 行。
watch(selectedSegmentId, (id) => {
  if (expandedSegmentId.value && expandedSegmentId.value !== id) {
    expandedSegmentId.value = null;
  }
});

watch(eraseBlockRunState, () => persistEraseRunStates(), { deep: true });

watch(selectedLanguage, () => {
  eraseDrawingArmed.value = false;
  resetRemix();
  hydrateEditor();
  // 成品/译文资产按语种选择；切换语种后舞台回到当前语种的可用资产。
  resetStagePlayback();
  // 导出面板在本页打开时，交付审核绑定按语种重新读取。
  if (exportOpen.value) void loadReviews();
});

// 页签决定第二个预览位读取哪类产物；切换页签时立即切到对应资产。
// 擦除校正默认以纯净版为定位画面，原片作为局部重擦来源。
watch(activeTab, (tab) => {
  if (tab !== "erase") eraseDrawingArmed.value = false;
  if (tab === "erase" && finalAssetId.value) {
    stageMode.value = "final";
    resetStagePlayback();
    return;
  }
  if (stageMode.value === "final") resetStagePlayback();
});

watch(eraseEditable, (editable) => {
  if (!editable) eraseDrawingArmed.value = false;
});

watch(remixOpen, (open) => {
  if (open) return;
  stopRemixPolling();
  remixBusy.value = false;
});

// 宿主重连：干净页按新连接重读项目；有草稿/保存在飞时保留本地文本与基准 revision，
// 只显示固定恢复提示，不自动保存或放行审核。
let refreshedEpoch = runtime.readyEpoch;
watch(
  () => runtime.readyEpoch,
  (epoch) => {
    if (!runtime.gated || !epoch || epoch === refreshedEpoch) return;
    refreshedEpoch = epoch;
    if (saving.value || dirty.value || hasErrors.value) {
      recoveryNotice.value = true;
      return;
    }
    recoveryNotice.value = false;
    // 后台恢复不闪 loading：编辑器保持可交互，提交前再复核 dirty/saving。
    void load(project.value ? { background: true } : {});
  },
);

onMounted(() => {
  document.addEventListener("keydown", onPageKeydown);
  document.addEventListener("mousedown", closeDownloadMenu);
  window.addEventListener("beforeunload", onBeforeUnload);
  void loadProjectSeq();
  void load();
});

onBeforeUnmount(() => {
  document.removeEventListener("keydown", onPageKeydown);
  document.removeEventListener("mousedown", closeDownloadMenu);
  window.removeEventListener("beforeunload", onBeforeUnload);
  clearSaveTimer();
  stopRemixPolling();
  erasePollGeneration += 1;
  activeEraseTaskIds = [];
  eraseCancelRequested = false;
  reviewsSeq += 1;
  if (undoTimer !== undefined) clearTimeout(undoTimer);
});
</script>

<template>
  <div class="mcs-page">
    <header class="mcs-top">
      <YmBackButton
        :label="backLabel"
        :text="backLabel"
        @click="goBack"
      />
      <span class="mcs-top__divider" aria-hidden="true"></span>
      <span v-if="project?.id" class="mcs-top__id mono" :title="project.id">
        <bdi dir="ltr">{{ t("workbench.card.id") }}:{{ projectDisplayId }}</bdi>
      </span>
      <div class="mcs-top__title">
        <h1 class="mcs-top__name truncate">{{ project?.name ?? t("mcs.title") }}</h1>
        <span class="mcs-status mcs-top__save" :class="`is-${saveStatus}`">
          <span class="mcs-status__dot" aria-hidden="true"></span>
          {{ saveStatusText }}
        </span>
      </div>
      <span v-if="languageLabel" class="mcs-top__lang">
        <bdi>{{ languageLabel }}</bdi>
      </span>
      <div class="mcs-top__controls">
        <YmIconButton
          name="undo"
          :label="t('mcs.undo')"
          :size="15"
          :disabled="!canUndo"
          @click="undo"
        />
        <YmIconButton
          name="redo"
          :label="t('mcs.redo')"
          :size="15"
          :disabled="!canRedo"
          @click="redo"
        />
        <span class="mcs-top__divider" aria-hidden="true"></span>
        <YmIconButton
          name="help"
          :label="t('mcs.shortcuts')"
          :size="15"
          @click="shortcutsOpen = true"
        />
        <YmIconButton
          name="refresh"
          :label="t('mcs.reload')"
          :size="15"
          :disabled="loading || saving || dirty || hasErrors"
          @click="load()"
        />
      </div>
      <div class="mcs-top__actions">
        <YmButton
          size="md"
          variant="secondary"
          :loading="saving"
          :disabled="!canSave"
          @click="saveCorrections"
        >
          {{ t("mcs.save") }}
        </YmButton>
      </div>
      <div ref="downloadMenuRoot" class="mcs-top__download">
        <YmIconButton
          v-if="downloadItems.length"
          name="download"
          :label="t('workbench.card.download')"
          :size="15"
          :disabled="loading || !project"
          :aria-expanded="downloadMenuOpen"
          data-testid="mcs-download-open"
          @click="toggleDownloadMenu"
        />
        <div
          v-if="downloadMenuOpen && downloadItems.length"
          class="mcs-download-menu"
          role="menu"
          data-testid="mcs-download-menu"
        >
          <section
            v-for="section in regularDownloadSections"
            :key="section.category"
            class="mcs-download-menu__group"
            :data-category="section.category"
            :data-testid="`mcs-download-category-${section.category}`"
          >
            <h3 class="file-category-heading mcs-download-menu__heading">
              <span class="file-category-heading__icon">
                <YmIcon :name="FILE_CATEGORY_ICON[section.category]" :size="13" />
              </span>
              <span class="file-category-heading__label">{{ t(section.labelKey) }}</span>
              <span class="file-category-heading__count">{{ downloadSectionCount(section) }}</span>
            </h3>
            <button
              v-for="item in section.items"
              :key="item.asset.id"
              type="button"
              role="menuitem"
              class="mcs-download-menu__item"
              :data-testid="`mcs-download-${item.asset.id}`"
              @click="downloadProjectItem(item)"
            >
              <YmIcon
                :name="
                  item.group === 'video'
                    ? 'film'
                    : item.group === 'audio'
                      ? 'volume'
                      : 'subtitles'
                "
                :size="15"
              />
              <span class="mcs-download-menu__main">
                <span class="mcs-download-menu__label"><bdi dir="auto">{{ item.label }}</bdi></span>
                <span class="mcs-download-menu__name" :title="item.filename">
                  <bdi dir="auto">{{ item.filename }}</bdi>
                </span>
              </span>
              <span class="mcs-download-menu__ext mono"><bdi dir="ltr">{{ item.extension }}</bdi></span>
            </button>
            <button
              v-if="section.category === 'dubbing' && sliceDownloadItems.length"
              type="button"
              role="menuitem"
              class="mcs-download-menu__item mcs-download-menu__item--folder"
              data-testid="mcs-download-dub-slice-folder"
              @click="openSliceDialog"
            >
              <YmIcon name="folder" :size="15" />
              <span class="mcs-download-menu__main">
                <span class="mcs-download-menu__label">
                  {{ t("workbench.card.dl.dubSliceFolder", { count: sliceDownloadItems.length }) }}
                </span>
              </span>
              <span v-if="sliceDownloadItems[0]" class="mcs-download-menu__ext mono">
                <bdi dir="ltr">{{ sliceDownloadItems[0].extension }}</bdi>
              </span>
            </button>
          </section>
        </div>
      </div>
      <YmIconButton
        v-if="exportPanelAvailable"
        class="mcs-top__export"
        name="gear"
        :label="t('pipeline.export.title')"
        :size="15"
        :disabled="loading || !project"
        data-testid="mcs-export-open"
        @click="openExport"
      />
      <YmButton
        v-if="translationTrack"
        class="mcs-top__remix"
        size="md"
        variant="primary"
        icon="play"
        :aria-label="t('mcs.remix.button')"
        :disabled="!translationTrack || remixBusy || saving || !runForLanguage"
        :title="remixDisabledReason || undefined"
        @click="openRemix"
      >
        <span class="mcs-top__remix-label">{{ t("mcs.remix.button") }}</span>
      </YmButton>
    </header>

    <div
      v-if="noticeVisibleText || sourceStale || sourceUnknown || recoveryNotice || saveRefreshPending"
      class="mcs-notices"
    >
      <YmNotice v-if="noticeVisibleText" :tone="noticeTone">
        <bdi>{{ noticeVisibleText }}</bdi>
      </YmNotice>
      <YmNotice
        v-if="sourceStale"
        tone="warning"
        data-testid="source-changed-notice"
      >
        <bdi>{{ t("mcs.source.changed") }}</bdi>
      </YmNotice>
      <YmNotice
        v-else-if="sourceUnknown"
        tone="warning"
        data-testid="source-unknown-notice"
      >
        <bdi>{{ t("mcs.source.unknown") }}</bdi>
      </YmNotice>
      <YmNotice
        v-if="recoveryNotice"
        tone="warning"
        data-testid="runtime-recovery-notice"
      >
        <bdi>{{ t("runtime.recovery.dirty") }}</bdi>
      </YmNotice>
      <YmNotice
        v-if="saveRefreshPending"
        tone="warning"
        data-testid="save-refresh-pending"
      >
        <bdi>{{ t("mcs.savedReloadRequired") }}</bdi>
      </YmNotice>
    </div>

    <div v-if="loading" class="mcs-state">
      <YmSpinner :size="22" />
      <span>{{ t("mcs.loading") }}</span>
    </div>
    <YmEmpty
      v-else-if="loadErrorText"
      icon="subtitles"
      :title="t('mcs.loadError')"
      :description="loadErrorText"
    >
      <template #action>
        <YmButton size="sm" icon="refresh" @click="load()">{{ t("common.retry") }}</YmButton>
      </template>
    </YmEmpty>

    <div v-else class="mcs-body">
      <section class="mcs-stage">
        <McsStage
          :source="playerSource"
          :playing="playback.playing"
          :mode="stageMode"
          :final-available="Boolean(finalAssetId)"
          :final-unavailable-label="stageFinalUnavailable"
          :source-label="t('mcs.stage.source')"
          :final-label="stageFinalLabel"
          :empty-title="t('mcs.preview')"
          :empty-description="stageEmptyDescription"
          :segments="stageSegments"
          :selected-id="selectedSegmentId"
          :current-ms="stageCurrentMs"
          :duration-ms="mediaDurationMs"
          :subtitle-text="stageSubtitleText"
          :subtitle-style="stageSubtitleStyle"
          :subtitle-overlay="stageSubtitleOverlay"
          :audition-label="stageAuditionLabel"
          :language-label="languageLabel"
          :duration-label="durationLabel"
          :segment-count="translationSegments.length"
          :total-frames="totalFrames"
          :current-frame="currentFrame"
          :erase-active="activeTab === 'erase'"
          :show-locator="activeTab === 'subtitle'"
          :erase-editable="eraseEditable"
          :erase-blocks="eraseBlocks"
          :selected-erase-id="selectedEraseBlockId"
          :erase-drawing="eraseDrawingArmed"
          @update:playing="playback.playing = $event"
          @update:mode="setStageMode"
          @update:current-ms="stageCurrentMs = $event"
          @seek-segment="auditionSegment"
          @seek-frame="seekStageFrame"
          @seek-ms="seekStageMs"
          @add-erase-block="addEraseBlock"
          @select-erase-block="selectEraseBlock"
          @update-erase-block="updateEraseBlock"
          @error="onPlaybackError"
        />
      </section>

      <aside class="mcs-panel">
        <nav class="mcs-tabs" role="tablist">
          <button
            v-for="tab in availableTabs"
            :key="tab"
            :id="`mcs-tab-${tab}`"
            type="button"
            role="tab"
            :aria-controls="`mcs-tabpanel-${tab}`"
            :aria-selected="activeTab === tab"
            :tabindex="activeTab === tab ? 0 : -1"
            :class="{ 'is-active': activeTab === tab }"
            @click="activeTab = tab"
            @keydown="onTabKeydown"
          >
            {{ t(`mcs.tab.${tab}`) }}
          </button>
        </nav>

        <div
          :id="`mcs-tabpanel-${activeTab}`"
          class="mcs-panel__body"
          :class="{ 'is-erase': activeTab === 'erase' }"
          role="tabpanel"
          :aria-labelledby="`mcs-tab-${activeTab}`"
          tabindex="0"
        >
          <SubtitlePanel
            v-if="activeTab === 'subtitle'"
            :rows="editorRows"
            :drafts="drafts"
            :errors="rowErrors"
            :selected-id="selectedSegmentId"
            :language-label="languageLabel"
            :languages="languageOptions"
            :language="selectedLanguage"
            :source-editable="Boolean(sourceTrack)"
            :source-only="sourceOnly"
            :playing-id="playingSegmentId"
            :auditionable="auditionableSegments"
            :actions="segmentActions"
            :expanded-id="expandedSegmentId"
            :candidates="expandedCandidates"
            :candidate-loading="candidateLoading"
            :candidate-error="candidateErrorText"
            :candidate-disabled="!candidateGenerationAllowed"
            :candidate-disabled-reason="candidateTerminalHint"
            :show-candidates="hasClone"
            :reference-options="candidateReferenceOptions"
            :reference-segment-id="candidateReferenceId"
            :candidate-count="candidateCount"
            :selected-candidate-id="expandedCandidateId"
            :playing-candidate-id="playingCandidateId"
            @select="selectedSegmentId = $event"
            @update:text="onSegmentText"
            @update:source-text="onSourceText"
            @update:time="onSegmentTime"
            @audition="auditionSegment"
            @merge="onMergeSegment"
            @split="onSplitSegment"
            @toggle-candidates="toggleCandidates"
            @select-language="selectedLanguage = $event"
            @generate-candidates="regenerateCandidates"
            @update:reference-segment-id="candidateReferenceId = $event"
            @update:candidate-count="setCandidateCount"
            @choose="chooseCandidate"
            @audition-candidate="auditionCandidate"
          />
          <StylePanel v-else-if="activeTab === 'style'" v-model="styleForm" />
          <ErasePanel
            v-else
            :blocks="eraseBlocks"
            :editable="eraseEditable"
            :drawing="eraseDrawingArmed"
            :fps="projectFps"
            :selected-id="selectedEraseBlockId"
            :current-frame="currentFrame"
            :total-frames="totalFrames"
            :busy="eraseBusy"
            :status="eraseStatusText"
            :error="eraseErrorText"
            :warning="eraseBlockTooLarge ? t('mcs.erase.tooLarge') : ''"
            :can-submit="eraseSubmittable"
            :run-states="eraseBlockRunState"
            :block-busy="eraseBlockBusy"
            @select="selectEraseBlock"
            @add="toggleEraseDrawing"
            @remove="removeEraseBlock"
            @clear="clearEraseBlocks"
            @update="updateEraseBlock"
            @seek-frame="seekStageFrame"
            @rerun="rerunEraseBlock"
            @submit="submitEraseBlocks"
            @cancel="cancelEraseTasks"
          />
        </div>
      </aside>
    </div>

    <ShortcutHelp v-model="shortcutsOpen" />

    <YmDialog
      :model-value="leaveDialogOpen"
      :title="t('mcs.leave.title')"
      @update:model-value="onLeaveDialogVisibility"
    >
      <p class="mcs-leave__body">{{ t("mcs.leave.body") }}</p>
      <YmNotice v-if="hasErrors" class="mcs-leave__notice" tone="error">
        {{ t("mcs.leave.errors") }}
      </YmNotice>
      <YmNotice v-else-if="leaveError" class="mcs-leave__notice" tone="error">
        {{ leaveError }}
      </YmNotice>
      <template #footer>
        <YmButton variant="secondary" @click="cancelLeave">
          {{ t("mcs.leave.stay") }}
        </YmButton>
        <YmButton variant="danger" :disabled="saving" @click="discardAndLeave">
          {{ t("mcs.leave.discardAndLeave") }}
        </YmButton>
        <YmButton
          variant="primary"
          :loading="saving"
          :disabled="!canSave"
          @click="saveAndLeave"
        >
          {{ t("mcs.leave.saveAndLeave") }}
        </YmButton>
      </template>
    </YmDialog>

    <YmDialog
      v-if="exportPanelAvailable"
      :model-value="exportOpen"
      :title="t('pipeline.export.title')"
      @update:model-value="exportOpen = $event"
    >
      <McsExportPanel
        :project-id="projectId"
        :project-name="project?.name ?? ''"
        :run-id="exportRunId"
        :language="selectedLanguage"
        :language-options="languageOptions"
        :current-revision-id="exportRevisionId"
        :reviews="reviews"
        :reviews-loading="reviewsLoading"
        :review-read-failed="reviewReadFailed"
        :bilingual-available="bilingualAvailable"
        :dirty="dirty"
        :has-errors="hasErrors"
        :busy="saving"
        @update:language="selectedLanguage = $event"
      />
      <template #footer="{ close }">
        <YmButton variant="secondary" @click="close">{{ t("common.close") }}</YmButton>
      </template>
    </YmDialog>

    <YmDialog
      :model-value="sliceDialogOpen"
      :title="t('workbench.card.dl.dubSliceFolder', { count: sliceDownloadItems.length })"
      @update:model-value="sliceDialogOpen = $event"
    >
      <div class="mcs-download-menu mcs-download-menu--dialog" role="menu">
        <button
          v-for="item in sliceDownloadItems"
          :key="item.asset.id"
          type="button"
          role="menuitem"
          class="mcs-download-menu__item"
          :data-testid="`mcs-download-slice-${item.asset.id}`"
          @click="downloadProjectItem(item)"
        >
          <YmIcon name="volume" :size="15" />
          <span class="mcs-download-menu__main">
            <span class="mcs-download-menu__label"><bdi dir="auto">{{ item.label }}</bdi></span>
            <span class="mcs-download-menu__name" :title="item.filename">
              <bdi dir="auto">{{ item.filename }}</bdi>
            </span>
          </span>
          <span class="mcs-download-menu__ext mono"><bdi dir="ltr">{{ item.extension }}</bdi></span>
        </button>
      </div>
      <template #footer="{ close }">
        <YmButton variant="secondary" @click="close">{{ t("common.close") }}</YmButton>
      </template>
    </YmDialog>

    <RemixDialog
      :model-value="remixOpen"
      :remixing="remixBusy"
      :done="remixDone"
      :subtitle-changes="remixChangedSegments"
      :style-changed="remixStyleChanged"
      :source-stale="sourceStale"
      :source-unknown="sourceUnknown"
      :language-label="languageLabel"
      :status-text="remixStatusText"
      :error-text="remixErrorText"
      @update:model-value="remixOpen = $event"
      @go-delivery="goDelivery"
    />
  </div>
</template>

<style scoped>
.mcs-page {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-width: 0;
  background: var(--color-bg);
  /* 界面缩放桌面端用 Chromium 页面缩放、浏览器回退用 html zoom；两栏切换始终按实际可用宽度判断。 */
  container-type: inline-size;
  container-name: mcs;
}
.mcs-top {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  min-height: 60px;
  padding: 0 var(--page-gutter);
  background: var(--color-surface);
  border-block-end: 1px solid var(--color-border);
  flex: none;
}
.mcs-top__divider {
  width: 1px;
  height: 18px;
  flex: none;
  background: var(--color-border);
}
.mcs-top__id {
  flex: none;
  padding: 2px 8px;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-sm);
  background: var(--color-surface-2);
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
}
.mcs-top__title {
  display: flex;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
}
.mcs-top__name {
  max-width: 360px;
  font-size: var(--font-size-lg);
  font-weight: 600;
  line-height: 20px;
}
.mcs-top__save {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
}
.mcs-top__lang {
  flex: none;
  padding: 2px 8px;
  border-radius: var(--radius-pill);
  background: var(--color-primary-soft);
  color: var(--color-primary-ink);
  font-size: var(--font-size-xs);
}
.mcs-top__controls {
  margin-inline-start: auto;
  display: flex;
  align-items: center;
  gap: var(--space-1);
  flex: none;
}
.mcs-top__actions {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex: none;
}
.mcs-top__remix {
  flex: none;
}
.mcs-top__remix-label {
  white-space: nowrap;
}
.mcs-top__export {
  flex: none;
}
.mcs-top__download {
  position: relative;
  flex: none;
}
.mcs-download-menu {
  position: absolute;
  top: calc(100% + 8px);
  right: 0;
  z-index: 60;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  width: min(380px, calc(100vw - 24px));
  max-height: min(480px, calc(100vh - 96px));
  padding: 8px;
  overflow-y: auto;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-lg);
  background: var(--color-surface);
  box-shadow: var(--shadow-lg);
}
.mcs-download-menu__group {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.mcs-download-menu__group + .mcs-download-menu__group {
  padding-top: var(--space-2);
  border-top: 1px solid var(--color-border);
}
.mcs-download-menu__heading {
  padding: 0 10px 4px;
}
.mcs-download-menu__item {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  padding: 9px 10px;
  border-radius: var(--radius-md);
  color: var(--color-text);
  text-align: start;
}
.mcs-download-menu__item:hover {
  background: var(--color-surface-2);
}
.mcs-download-menu__item--folder {
  background: var(--color-surface-2);
}
.mcs-download-menu__item--folder .mcs-download-menu__label {
  font-weight: 600;
}
.mcs-download-menu--dialog {
  position: static;
  width: 100%;
  max-height: 52vh;
  padding: 0;
  border: 0;
  background: transparent;
  box-shadow: none;
}
.mcs-download-menu__main {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
}
.mcs-download-menu__label {
  min-width: 0;
  font-size: var(--font-size-sm);
  overflow-wrap: anywhere;
}
.mcs-download-menu__name {
  overflow: hidden;
  color: var(--color-text-faint);
  font-size: 10px;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.mcs-download-menu__ext {
  flex: none;
  color: var(--color-text-faint);
  font-size: 10px;
}
.mcs-status {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
}
.mcs-status__dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--color-success);
}
.mcs-status.is-dirty .mcs-status__dot {
  background: var(--color-warning);
}
.mcs-status.is-saving .mcs-status__dot {
  background: var(--color-primary);
  animation: mcs-status-pulse var(--motion-duration-pulse) var(--motion-ease-in-out) infinite;
}
@keyframes mcs-status-pulse {
  50% {
    opacity: 0.35;
  }
}
.mcs-status.is-dirty {
  color: var(--color-warning-strong);
}
.mcs-status.is-saving {
  color: var(--color-primary);
}
.mcs-status.is-conflict,
.mcs-status.is-error {
  color: var(--color-error-strong);
}
.mcs-status.is-refresh-pending {
  color: var(--color-warning-strong);
}
.mcs-notices {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding: var(--space-3) var(--page-gutter, 24px) 0;
}
.mcs-leave__body {
  margin: 0;
  color: var(--color-text);
  line-height: 1.6;
}
.mcs-leave__notice {
  margin: var(--space-2) 0 0;
}
.mcs-state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: var(--space-2);
  padding: var(--space-8);
  color: var(--color-text-muted);
}
.mcs-body {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 440px;
  gap: var(--space-3);
  flex: 1;
  min-height: 0;
  padding: var(--space-4) var(--page-gutter, 24px);
}
.mcs-stage {
  min-width: 0;
  min-height: 0;
  overflow: hidden;
  background: var(--color-surface);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-sm);
}
.mcs-panel {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
  background: var(--color-surface);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-sm);
}
.mcs-tabs {
  display: flex;
  gap: 3px;
  flex: none;
  padding: 3px;
  margin: var(--space-3) var(--space-3) 0;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-control);
  background: var(--color-surface-2);
}
.mcs-tabs button {
  flex: 1;
  min-width: 0;
  height: 32px;
  padding: 0 8px;
  border-radius: var(--radius-sm);
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
  font-weight: 500;
  white-space: nowrap;
}
.mcs-tabs button.is-active {
  background: var(--color-surface);
  color: var(--color-primary-ink);
  box-shadow: var(--shadow-sm);
}
.mcs-tabs button:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}
.mcs-panel__body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-gutter: stable;
  padding: var(--space-3);
}
/* 擦除校正：顶部说明/提交区固定，只有选框列表滚动。 */
.mcs-panel__body.is-erase {
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.mcs-panel__body.is-erase > :deep(.erase-panel) {
  flex: 1;
  min-height: 0;
}
/*
 * 可用内容宽度不足时（窄窗或 125%/150% 界面缩放）先收起次要的顶栏信息，
 * 保证保存栏、标题与操作仍可见且页面没有横向溢出。
 */
@container mcs (max-width: 900px) {
  .mcs-top {
    gap: var(--space-2);
  }
  .mcs-top__id,
  .mcs-top__lang {
    display: none;
  }
  .mcs-top__name {
    max-width: 200px;
  }
  .mcs-top__remix-label {
    display: none;
  }
}
/*
 * 可用内容宽度不足时（窄窗或 125%/150% 界面缩放）改为单列堆叠：
 * 舞台在上、面板在下，整体在内容区内滚动；保存栏仍在页头。
 * 保持 DOM 顺序，避免视觉顺序与阅读/焦点顺序不一致。
 * @media 在浏览器回退的 html zoom 下感知不到真实宽度，因此用容器查询；
 * 桌面 Chromium 页面缩放同样按容器实际宽度生效。
 */
@container mcs (max-width: 700px) {
  .mcs-body {
    grid-template-columns: minmax(0, 1fr);
    grid-auto-rows: max-content;
    align-content: start;
    overflow-y: auto;
  }
  .mcs-panel {
    overflow: visible;
  }
  .mcs-panel__body {
    overflow: visible;
  }
  .mcs-panel__body.is-erase {
    display: block;
    overflow: visible;
  }
}
@media (min-width: 1600px) {
  .mcs-body {
    grid-template-columns: minmax(0, 1fr) 480px;
  }
}
</style>
