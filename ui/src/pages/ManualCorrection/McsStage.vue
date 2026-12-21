<script setup lang="ts">
// 校正舞台：源/成品媒体预览 + 字幕定位条。
//
// 媒体一律经桌面桥 assetUrl 生成的 PlayerSource 播放（由页面持有单一播放状态），
// 组件不自拼资产 URL、不伪造播放；没有可用资产或没有桌面桥时显示明确空态。
// 擦除页签在视频画面内提供框选层；框选结果交给页面随 revision 保存。
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { formatTimestamp, t, tCount } from "@/i18n";
import type { EraseBlock } from "@/domain/types";
import type { PlayerSource } from "@/components/media/types";
import AssetPlayer from "@/components/media/AssetPlayer.vue";
import YmIcon from "@/components/ui/YmIcon.vue";
import YmIconButton from "@/components/ui/YmIconButton.vue";

interface StageSegment {
  id: string;
  startMs: number;
  endMs: number;
  text: string;
}

const props = defineProps<{
  source: PlayerSource | null;
  playing: boolean;
  mode: "source" | "final";
  /** 成品资产是否存在；不存在时成品页签禁用并在舞台说明原因。 */
  finalAvailable: boolean;
  finalUnavailableLabel: string;
  sourceLabel: string;
  finalLabel: string;
  emptyTitle: string;
  emptyDescription: string;
  segments: StageSegment[];
  selectedId: string | null;
  currentMs: number;
  durationMs: number;
  subtitleText: string;
  subtitleStyle: Record<string, string>;
  /** 当前画面是否为纯净版；只有纯净版才叠加实时译文字幕。 */
  subtitleOverlay?: boolean;
  auditionLabel: string;
  languageLabel: string;
  durationLabel: string;
  segmentCount: number;
  /** 源视频总帧数；用于预览信息展示。 */
  totalFrames?: number;
  /** 当前帧（与选框内帧控件同一口径）。 */
  currentFrame?: number;
  /** 擦除页签：显示框选层与已有擦除块。 */
  eraseActive?: boolean;
  /** 是否显示句段定位条；仅内容校正页显示。 */
  showLocator?: boolean;
  /** 有可绘制视频时才允许框选。 */
  eraseEditable?: boolean;
  /** 已点击“新增擦除区域”进入待框选态；只有此时拖拽画面才创建选框。 */
  eraseDrawing?: boolean;
  eraseBlocks?: EraseBlock[];
  selectedEraseId?: string | null;
}>();

const emit = defineEmits<{
  (e: "update:playing", value: boolean): void;
  (e: "update:mode", value: "source" | "final"): void;
  (e: "update:currentMs", value: number): void;
  (e: "seekSegment", id: string): void;
  (e: "seekFrame", frame: number): void;
  (e: "seekMs", ms: number): void;
  (e: "addEraseBlock", block: {
    startMs: number;
    endMs: number;
    bbox: [number, number, number, number];
    segmentId?: string;
    source: "clean" | "source";
  }): void;
  (e: "selectEraseBlock", id: string): void;
  (e: "updateEraseBlock", id: string, patch: {
    bbox?: [number, number, number, number];
  }): void;
  (e: "error", messageKey: string): void;
}>();

const hasVideo = computed(() => props.source?.kind === "video");
const hasAudio = computed(() => props.source?.kind === "audio");
/** 克隆配音等纯音频项目：画面区改为音轨频谱，播放器固定到底部。 */
const spectrumMode = computed(() => hasAudio.value && !hasVideo.value);
const SPECTRUM_BAR_COUNT = 64;

function spectrumHeights(seedText: string): number[] {
  let seed = 2166136261;
  for (let index = 0; index < seedText.length; index += 1) {
    seed ^= seedText.charCodeAt(index);
    seed = Math.imul(seed, 16777619);
  }
  const random = () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
    return seed / 4294967296;
  };
  return Array.from({ length: SPECTRUM_BAR_COUNT }, () => 8 + Math.round(random() * 40));
}

/** 同一音轨使用稳定但看起来随机的柱高，避免每次重渲染跳动。 */
const spectrumBars = computed(() =>
  spectrumHeights(`${props.source?.key ?? ""}:${props.source?.src ?? ""}`),
);
const spectrumProgress = computed(() => {
  if (props.durationMs <= 0) return 0;
  return Math.max(0, Math.min(1, props.currentMs / props.durationMs));
});
const activeSegment = computed(() =>
  props.segments.find(
    (segment) => props.currentMs >= segment.startMs && props.currentMs <= segment.endMs,
  ),
);
/**
 * 译文预览只在纯净版（final）视频上叠加译文字幕；擦除校正页签不叠字幕，
 * 避免遮住待擦除的原字幕残影。
 */
const showSubtitle = computed(
  () =>
    props.mode === "final" &&
    !props.eraseActive &&
    props.subtitleOverlay === true &&
    videoMetaReady.value &&
    hasVideo.value &&
    !hasAudio.value &&
    Boolean(activeSegment.value) &&
    props.subtitleText.trim() !== "" &&
    eraseFrame.value.width > 0 &&
    eraseFrame.value.height > 0,
);

/** 样式字号/行距/描边以 1080p 为基准，与 Core/08 烧录同口径。 */
const SUBTITLE_BASE_HEIGHT = 1080;

function scalePx(value: string | undefined, scale: number): string | undefined {
  if (!value) return value;
  const px = /^(-?\d+(?:\.\d+)?)px$/.exec(value.trim());
  if (!px) return value;
  const next = Number(px[1]) * scale;
  return `${Math.round(next * 100) / 100}px`;
}

function scaleShadow(value: string | undefined, scale: number): string | undefined {
  if (!value) return value;
  return value.replace(/(-?\d+(?:\.\d+)?)px/g, (_, raw: string) => {
    const next = Number(raw) * scale;
    return `${Math.round(next * 100) / 100}px`;
  });
}

/** 字幕层严格贴合 object-fit: contain 后的真实画面矩形，适配任意分辨率/比例。 */
const subtitleLayerStyle = computed<Record<string, string>>(() => ({
  left: `${eraseFrame.value.left}px`,
  top: `${eraseFrame.value.top}px`,
  width: `${eraseFrame.value.width}px`,
  height: `${eraseFrame.value.height}px`,
}));

function previewFontSize(value: string, scale: number, shortSide: number): string {
  const number = Number.parseFloat(value);
  if (!Number.isFinite(number) || number <= 0) return value;
  // 0~1 相对短边；>1 为 1080p 基准像素，按实际渲染高度等比例缩放。
  if (number <= 1) return `${Math.round(number * shortSide * 100) / 100}px`;
  return `${Math.round(number * scale * 100) / 100}px`;
}

const previewSubtitleStyle = computed<Record<string, string>>(() => {
  const scale =
    eraseFrame.value.height > 0 ? eraseFrame.value.height / SUBTITLE_BASE_HEIGHT : 1;
  const shortSide = Math.min(eraseFrame.value.width, eraseFrame.value.height);
  const style: Record<string, string> = { ...props.subtitleStyle };
  if (style.fontSize) style.fontSize = previewFontSize(style.fontSize, scale, shortSide);
  if (style.lineHeight) style.lineHeight = scalePx(style.lineHeight, scale) ?? style.lineHeight;
  if (style.textShadow) style.textShadow = scaleShadow(style.textShadow, scale) ?? style.textShadow;
  return style;
});
function offsetPercent(ms: number): number {
  if (props.durationMs <= 0) return 0;
  return Math.max(0, Math.min(100, (ms / props.durationMs) * 100));
}

function segmentStyle(segment: StageSegment): Record<string, string> {
  const left = offsetPercent(segment.startMs);
  const width = offsetPercent(segment.endMs) - left;
  return {
    left: `${left}%`,
    width: `${Math.max(0.5, width)}%`,
  };
}

function isActive(segment: StageSegment): boolean {
  return props.currentMs >= segment.startMs && props.currentMs <= segment.endMs;
}

function setMode(mode: "source" | "final"): void {
  // 试听候选时舞台由单一播放状态接管音频；再点当前页签应回到该视频资产。
  if (mode === props.mode && !hasAudio.value) return;
  if (mode === "final" && !props.finalAvailable) return;
  emit("update:mode", mode);
}

function onPlaying(value: boolean): void {
  emit("update:playing", value);
}
function onCurrentMs(value: number): void {
  emit("update:currentMs", value);
}
function onError(messageKey: string): void {
  emit("update:playing", false);
  emit("error", messageKey);
}

// ---- 擦除框选 --------------------------------------------------------------
// bbox 契约使用源视频像素坐标；这里按 object-fit: contain 的实际画面矩形
// 把指针位置换算成原始像素，避免把黑边算进擦除区域。
const viewportEl = ref<HTMLElement | null>(null);
const videoMetaReady = ref(false);
const eraseFrame = ref({
  left: 0,
  top: 0,
  width: 0,
  height: 0,
  naturalWidth: 1,
  naturalHeight: 1,
});
const dragStart = ref<{ x: number; y: number } | null>(null);
const dragCurrent = ref<{ x: number; y: number } | null>(null);
type EraseHandle = "nw" | "n" | "ne" | "e" | "se" | "s" | "sw" | "w";
const ERASE_HANDLES: EraseHandle[] = ["nw", "n", "ne", "e", "se", "s", "sw", "w"];
type BBox = [number, number, number, number];
const eraseInteraction = ref<
  | { kind: "move"; blockId: string; start: { x: number; y: number }; bbox: BBox }
  | { kind: "resize"; blockId: string; handle: EraseHandle; bbox: BBox }
  | null
>(null);
const previewBbox = ref<BBox | null>(null);
const MIN_BOX_PX = 4;
let resizeObserver: ResizeObserver | null = null;
let boundVideo: HTMLVideoElement | null = null;

const eraseFrameStyle = computed(() => ({
  left: `${eraseFrame.value.left}px`,
  top: `${eraseFrame.value.top}px`,
  width: `${eraseFrame.value.width}px`,
  height: `${eraseFrame.value.height}px`,
}));

function updateEraseFrame(): void {
  const viewport = viewportEl.value;
  if (!viewport) return;
  const rect = viewport.getBoundingClientRect();
  const video = viewport.querySelector<HTMLVideoElement>("video");
  const naturalWidth = video?.videoWidth ?? 0;
  const naturalHeight = video?.videoHeight ?? 0;
  if (!naturalWidth || !naturalHeight || rect.width <= 0 || rect.height <= 0) {
    videoMetaReady.value = false;
    eraseFrame.value = {
      left: 0,
      top: 0,
      width: rect.width,
      height: rect.height,
      naturalWidth: Math.max(1, Math.round(rect.width)),
      naturalHeight: Math.max(1, Math.round(rect.height)),
    };
    return;
  }
  videoMetaReady.value = true;
  const scale = Math.min(rect.width / naturalWidth, rect.height / naturalHeight);
  const width = naturalWidth * scale;
  const height = naturalHeight * scale;
  eraseFrame.value = {
    left: (rect.width - width) / 2,
    top: (rect.height - height) / 2,
    width,
    height,
    naturalWidth,
    naturalHeight,
  };
}

function bindVideo(): void {
  const video = viewportEl.value?.querySelector<HTMLVideoElement>("video") ?? null;
  if (video === boundVideo) {
    updateEraseFrame();
    return;
  }
  boundVideo?.removeEventListener("loadedmetadata", updateEraseFrame);
  boundVideo?.removeEventListener("resize", updateEraseFrame);
  boundVideo = video;
  boundVideo?.addEventListener("loadedmetadata", updateEraseFrame);
  boundVideo?.addEventListener("resize", updateEraseFrame);
  updateEraseFrame();
}

function normalizedPoint(event: PointerEvent): { x: number; y: number } | null {
  const viewport = viewportEl.value;
  const frame = eraseFrame.value;
  if (!viewport || frame.width <= 0 || frame.height <= 0) return null;
  const rect = viewport.getBoundingClientRect();
  const x = (event.clientX - rect.left - frame.left) / frame.width;
  const y = (event.clientY - rect.top - frame.top) / frame.height;
  return {
    x: Math.min(1, Math.max(0, x)),
    y: Math.min(1, Math.max(0, y)),
  };
}

const dragRectStyle = computed(() => {
  const start = dragStart.value;
  const current = dragCurrent.value;
  if (!start || !current) return null;
  const x1 = Math.min(start.x, current.x);
  const y1 = Math.min(start.y, current.y);
  const x2 = Math.max(start.x, current.x);
  const y2 = Math.max(start.y, current.y);
  if (x2 - x1 < 0.002 || y2 - y1 < 0.002) return null;
  return {
    left: `${x1 * 100}%`,
    top: `${y1 * 100}%`,
    width: `${(x2 - x1) * 100}%`,
    height: `${(y2 - y1) * 100}%`,
  };
});

function eraseBlockStyle(block: EraseBlock, bbox?: BBox | null): Record<string, string> {
  const frame = eraseFrame.value;
  const [x1, y1, x2, y2] = bbox ?? block.bbox;
  return {
    left: `${(x1 / frame.naturalWidth) * 100}%`,
    top: `${(y1 / frame.naturalHeight) * 100}%`,
    width: `${Math.max(0.3, ((x2 - x1) / frame.naturalWidth) * 100)}%`,
    height: `${Math.max(0.3, ((y2 - y1) / frame.naturalHeight) * 100)}%`,
  };
}

function displayedBbox(block: EraseBlock): BBox | null {
  const interaction = eraseInteraction.value;
  if (interaction?.blockId === block.id && previewBbox.value) return previewBbox.value;
  return null;
}

function clamp(value: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, value));
}

function moveBbox(start: { x: number; y: number }, point: { x: number; y: number }, bbox: BBox): BBox {
  const frame = eraseFrame.value;
  const width = bbox[2] - bbox[0];
  const height = bbox[3] - bbox[1];
  const dx = (point.x - start.x) * frame.naturalWidth;
  const dy = (point.y - start.y) * frame.naturalHeight;
  const x1 = clamp(bbox[0] + dx, 0, Math.max(0, frame.naturalWidth - width));
  const y1 = clamp(bbox[1] + dy, 0, Math.max(0, frame.naturalHeight - height));
  return [
    Math.round(x1),
    Math.round(y1),
    Math.round(x1 + width),
    Math.round(y1 + height),
  ];
}

function resizeBbox(handle: EraseHandle, point: { x: number; y: number }, bbox: BBox): BBox {
  const frame = eraseFrame.value;
  const px = clamp(point.x * frame.naturalWidth, 0, frame.naturalWidth);
  const py = clamp(point.y * frame.naturalHeight, 0, frame.naturalHeight);
  let [x1, y1, x2, y2] = bbox;
  if (handle.includes("w")) x1 = Math.min(px, x2 - MIN_BOX_PX);
  if (handle.includes("e")) x2 = Math.max(px, x1 + MIN_BOX_PX);
  if (handle.includes("n")) y1 = Math.min(py, y2 - MIN_BOX_PX);
  if (handle.includes("s")) y2 = Math.max(py, y1 + MIN_BOX_PX);
  return [
    Math.round(clamp(x1, 0, frame.naturalWidth)),
    Math.round(clamp(y1, 0, frame.naturalHeight)),
    Math.round(clamp(x2, 0, frame.naturalWidth)),
    Math.round(clamp(y2, 0, frame.naturalHeight)),
  ];
}

function onEraseBlockPointerDown(event: PointerEvent, block: EraseBlock): void {
  if (!props.eraseActive || !props.eraseEditable || event.button !== 0) return;
  // 待框选态下已有选框不抢占拖拽：让事件冒泡到画面，按新区域创建选框。
  if (props.eraseDrawing) return;
  event.preventDefault();
  event.stopPropagation();
  const point = normalizedPoint(event);
  if (!point) return;
  emit("selectEraseBlock", block.id ?? "");
  eraseInteraction.value = {
    kind: "move",
    blockId: block.id ?? "",
    start: point,
    bbox: [...block.bbox] as BBox,
  };
  previewBbox.value = [...block.bbox] as BBox;
  (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
}

function onEraseHandlePointerDown(
  event: PointerEvent,
  block: EraseBlock,
  handle: EraseHandle,
): void {
  if (!props.eraseActive || !props.eraseEditable || event.button !== 0) return;
  if (props.eraseDrawing) return;
  event.preventDefault();
  event.stopPropagation();
  emit("selectEraseBlock", block.id ?? "");
  eraseInteraction.value = {
    kind: "resize",
    blockId: block.id ?? "",
    handle,
    bbox: [...block.bbox] as BBox,
  };
  previewBbox.value = [...block.bbox] as BBox;
  (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
}

function isStageBlock(block: EraseBlock): boolean {
  return (block.source ?? "clean") === (props.mode === "final" ? "clean" : "source");
}

/** 只显示当前播放时间落在选框起止区间内的选框，避免时间外的框干扰画面。 */
const visibleEraseBlocks = computed(() =>
  (props.eraseBlocks ?? []).filter(
    (block) => props.currentMs >= block.startMs && props.currentMs <= block.endMs,
  ),
);

function onErasePointerDown(event: PointerEvent): void {
  if (!props.eraseActive || !props.eraseEditable || !props.eraseDrawing || event.button !== 0) {
    return;
  }
  const point = normalizedPoint(event);
  if (!point) return;
  event.preventDefault();
  dragStart.value = point;
  dragCurrent.value = point;
  (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
}

function onErasePointerMove(event: PointerEvent): void {
  const point = normalizedPoint(event);
  if (!point) return;
  if (dragStart.value) {
    dragCurrent.value = point;
    return;
  }
  const interaction = eraseInteraction.value;
  if (!interaction) return;
  previewBbox.value =
    interaction.kind === "move"
      ? moveBbox(interaction.start, point, interaction.bbox)
      : resizeBbox(interaction.handle, point, interaction.bbox);
}

function eraseTimeRange(): { startMs: number; endMs: number; segmentId?: string } {
  const active = props.segments.find(
    (segment) => props.currentMs >= segment.startMs && props.currentMs <= segment.endMs,
  );
  if (active) {
    return { startMs: active.startMs, endMs: active.endMs, segmentId: active.id };
  }
  const duration = props.durationMs > 0 ? props.durationMs : props.currentMs + 3000;
  const start = Math.max(0, Math.round(Math.min(props.currentMs, Math.max(0, duration - 500))));
  return { startMs: start, endMs: Math.max(start + 500, Math.min(duration, start + 3000)) };
}

function onErasePointerUp(event: PointerEvent): void {
  const interaction = eraseInteraction.value;
  if (interaction) {
    const point = normalizedPoint(event);
    const bbox =
      previewBbox.value ??
      (point
        ? interaction.kind === "move"
          ? moveBbox(interaction.start, point, interaction.bbox)
          : resizeBbox(interaction.handle, point, interaction.bbox)
        : interaction.bbox);
    eraseInteraction.value = null;
    previewBbox.value = null;
    if (interaction.blockId) {
      emit("updateEraseBlock", interaction.blockId, { bbox });
    }
    return;
  }
  const start = dragStart.value;
  const current = dragCurrent.value;
  dragStart.value = null;
  dragCurrent.value = null;
  if (!start || !current) return;
  const point = normalizedPoint(event) ?? current;
  const frame = eraseFrame.value;
  const x1 = Math.round(Math.min(start.x, point.x) * frame.naturalWidth);
  const y1 = Math.round(Math.min(start.y, point.y) * frame.naturalHeight);
  const x2 = Math.round(Math.max(start.x, point.x) * frame.naturalWidth);
  const y2 = Math.round(Math.max(start.y, point.y) * frame.naturalHeight);
  if (x2 - x1 < 2 || y2 - y1 < 2) return;
  const range = eraseTimeRange();
  emit("addEraseBlock", {
    startMs: range.startMs,
    endMs: range.endMs,
    bbox: [x1, y1, x2, y2],
    segmentId: range.segmentId,
    source: props.mode === "final" ? "clean" : "source",
  });
}

onMounted(() => {
  resizeObserver = new ResizeObserver(updateEraseFrame);
  if (viewportEl.value) resizeObserver.observe(viewportEl.value);
  void nextTick(bindVideo);
});
onBeforeUnmount(() => {
  resizeObserver?.disconnect();
  resizeObserver = null;
  boundVideo?.removeEventListener("loadedmetadata", updateEraseFrame);
  boundVideo?.removeEventListener("resize", updateEraseFrame);
  boundVideo = null;
});
watch(
  () => [props.source?.src, props.source?.kind, props.eraseActive, props.mode] as const,
  async () => {
    await nextTick();
    bindVideo();
  },
);
watch(
  () => props.eraseDrawing,
  (drawing) => {
    if (drawing) return;
    dragStart.value = null;
    dragCurrent.value = null;
  },
);
</script>

<template>
  <div class="stage">
    <header class="stage__head">
      <div class="stage__modes" role="group" :aria-label="t('mcs.preview')">
        <button
          type="button"
          class="stage__mode"
          :class="{ 'is-active': mode === 'source' }"
          :aria-pressed="mode === 'source'"
          @click="setMode('source')"
        >
          {{ sourceLabel }}
        </button>
        <button
          type="button"
          class="stage__mode"
          :class="{ 'is-active': mode === 'final' }"
          :aria-pressed="mode === 'final'"
          :disabled="!finalAvailable"
          :title="!finalAvailable ? finalUnavailableLabel : undefined"
          @click="setMode('final')"
        >
          {{ finalLabel }}
        </button>
      </div>
      <span v-if="source" class="stage__time mono" dir="ltr">
        {{ formatTimestamp(currentMs) }} / {{ formatTimestamp(durationMs) }}
      </span>
    </header>

    <div
      ref="viewportEl"
      class="stage__viewport"
      :class="{ 'is-erase-mode': eraseActive && hasVideo }"
    >
      <AssetPlayer
        v-if="source"
        :source="source"
        :playing="playing"
        :visible="!spectrumMode"
        :show-controls="hasAudio && !spectrumMode"
        :aria-label="t('mcs.preview')"
        @update:playing="onPlaying"
        @update:currentMs="onCurrentMs"
        @error="onError"
      />
      <div v-else class="stage__empty">
        <YmIcon name="film" :size="40" />
        <p class="stage__empty-title">{{ emptyTitle }}</p>
        <p class="stage__empty-desc">{{ emptyDescription }}</p>
      </div>

      <div
        v-if="spectrumMode && source"
        class="stage__spectrum"
        :class="{ 'is-playing': playing }"
        aria-hidden="true"
      >
        <span
          v-for="(height, index) in spectrumBars"
          :key="index"
          class="stage__spectrum-bar"
          :class="{
            'is-played': (index + 1) / spectrumBars.length <= spectrumProgress,
          }"
          :style="{ height: `${height}%`, animationDelay: `${index * -0.025}s` }"
        ></span>
      </div>

      <p v-if="hasAudio" class="stage__audio-label" :class="{ 'is-spectrum': spectrumMode }">
        <YmIcon name="volume" :size="14" />
        <bdi>{{ auditionLabel || t("mcs.preview") }}</bdi>
      </p>

      <div
        v-if="showSubtitle"
        class="stage__subtitle-layer"
        :style="subtitleLayerStyle"
        aria-hidden="true"
      >
        <p class="stage__subtitle" :style="previewSubtitleStyle" dir="auto">
          {{ subtitleText }}
        </p>
      </div>

      <div
        v-if="eraseActive && hasVideo && eraseDrawing"
        class="stage__erase-draw-hint"
        role="status"
        data-testid="erase-draw-hint"
      >
        <YmIcon name="eraser" :size="14" />
        <span>{{ t("mcs.erase.tipCreate") }}</span>
      </div>
      <div
        v-if="eraseActive && hasVideo"
        class="stage__erase-surface"
        :class="{ 'is-editable': eraseEditable, 'is-drawing': eraseDrawing }"
        @pointerdown="onErasePointerDown"
        @pointermove="onErasePointerMove"
        @pointerup="onErasePointerUp"
        @pointercancel="onErasePointerUp"
      >
        <div
          class="stage__erase-frame"
          :class="{ 'is-drawing': eraseDrawing }"
          :style="eraseFrameStyle"
        >
          <div
            v-for="(block, blockIndex) in visibleEraseBlocks"
            :key="block.id"
            class="stage__erase-box"
            :class="{
              'is-other-stage': !isStageBlock(block),
              'is-selected': selectedEraseId === block.id,
              'is-editable': eraseEditable,
              'is-armed': eraseDrawing,
            }"
            :style="eraseBlockStyle(block, displayedBbox(block))"
            :title="`${t('mcs.erase.blockName', { index: blockIndex + 1 })} · ${block.startMs}–${block.endMs} ms`"
            @pointerdown="onEraseBlockPointerDown($event, block)"
            @click.stop="emit('selectEraseBlock', block.id ?? '')"
          >
            <template v-if="eraseEditable && selectedEraseId === block.id">
              <span
                v-for="handle in ERASE_HANDLES"
                :key="handle"
                class="stage__erase-handle"
                :class="`is-${handle}`"
                @pointerdown="onEraseHandlePointerDown($event, block, handle)"
              ></span>
            </template>
          </div>
          <span
            v-if="dragRectStyle"
            class="stage__erase-box is-drawing"
            :style="dragRectStyle"
            aria-hidden="true"
          ></span>
        </div>
      </div>
    </div>

    <div
      v-if="source && (hasVideo || hasAudio)"
      class="stage__player-bar"
      :class="{ 'is-audio': spectrumMode }"
    >
      <YmIconButton
        :name="playing ? 'pause' : 'play'"
        :label="playing ? t('mcs.pause') : t('mcs.play')"
        :size="17"
        class="stage__player-toggle"
        @click="emit('update:playing', !playing)"
      />
      <span class="stage__player-time mono" dir="ltr">
        {{ formatTimestamp(currentMs) }}
      </span>
      <input
        class="stage__player-seek"
        type="range"
        min="0"
        :max="Math.max(1, durationMs)"
        step="20"
        :value="Math.min(currentMs, Math.max(1, durationMs))"
        :aria-label="t('mcs.preview')"
        @input="emit('seekMs', Number(($event.target as HTMLInputElement).value))"
      />
      <span class="stage__player-time mono" dir="ltr">
        {{ formatTimestamp(durationMs) }}
      </span>
    </div>

    <footer class="stage__foot">
      <div class="mcs-meta-row">
        <div class="mcs-meta">
          <span>{{ t("mcs.source") }}：<bdi>{{ languageLabel }}</bdi></span>
          <span>{{ t("mcs.duration") }}：<bdi dir="ltr">{{ durationLabel }}</bdi></span>
          <span><bdi>{{ tCount("mcs.segments", segmentCount) }}</bdi></span>
        </div>
        <div v-if="eraseActive && hasVideo" class="stage__frame-bar">
          <span class="stage__frame-info mono" dir="ltr">
            {{ t("mcs.erase.frameInfo", { current: currentFrame ?? 0, total: totalFrames ?? 0 }) }}
          </span>
          <YmIconButton
            name="chevron-left"
            :label="t('mcs.erase.prevFrame')"
            :size="15"
            :disabled="(currentFrame ?? 0) <= 0"
            @click="emit('seekFrame', Math.max(0, (currentFrame ?? 0) - 1))"
          />
          <YmIconButton
            name="chevron-right"
            :label="t('mcs.erase.nextFrame')"
            :size="15"
            :disabled="(currentFrame ?? 0) >= (totalFrames ?? 0)"
            @click="emit('seekFrame', Math.min(totalFrames ?? 0, (currentFrame ?? 0) + 1))"
          />
        </div>
      </div>
      <div v-if="showLocator !== false" class="stage__locator" :aria-label="t('mcs.preview')">
        <button
          v-for="(segment, index) in segments"
          :key="segment.id"
          type="button"
          class="stage__loc"
          :class="{
            'is-active': isActive(segment),
            'is-selected': selectedId === segment.id,
          }"
          :style="segmentStyle(segment)"
          :title="segment.text"
          :aria-label="t('pipeline.editor.rowLabel', { index: index + 1 })"
          @click="emit('seekSegment', segment.id)"
        ></button>
      </div>
    </footer>
  </div>
</template>

<style scoped>
.stage {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  height: 100%;
  min-height: 0;
  padding: var(--space-4);
}
.stage__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
  flex: none;
}
.stage__modes {
  display: inline-flex;
  gap: 3px;
  padding: 3px;
  border-radius: var(--radius-md);
  background: var(--color-surface-2);
}
.stage__mode {
  height: var(--control-height-md);
  padding: 0 12px;
  border-radius: var(--radius-sm);
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.stage__mode.is-active {
  background: var(--color-surface);
  color: var(--color-text);
  font-weight: 500;
  box-shadow: var(--shadow-sm);
}
.stage__mode:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.stage__time {
  flex: none;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
}
.stage__viewport {
  position: relative;
  flex: 1;
  min-height: 260px;
  display: flex;
  align-items: center;
  border-radius: var(--radius-control);
  overflow: hidden;
  background: var(--color-media);
  color: var(--color-media-text);
}
.stage__viewport.is-erase-mode {
  cursor: crosshair;
}
.stage__subtitle-layer {
  position: absolute;
  z-index: 1;
  pointer-events: none;
  overflow: hidden;
}
.stage__subtitle {
  position: absolute;
  left: 50%;
  bottom: 12%;
  margin: 0;
  line-height: 1.4;
  text-shadow: 0 1px 3px rgba(0, 0, 0, 0.75);
  white-space: pre-wrap;
  overflow-wrap: break-word;
}
.stage__erase-surface {
  position: absolute;
  inset: 0;
  z-index: 2;
  pointer-events: none;
}
/* 擦除层只覆盖真实画面，不盖住底部原生控制条；否则播放键点不到。 */
.stage__erase-surface.is-editable {
  pointer-events: none;
}
.stage__erase-surface.is-editable .stage__erase-frame {
  pointer-events: auto;
  touch-action: none;
  cursor: default;
}
.stage__erase-surface.is-editable.is-drawing .stage__erase-frame {
  cursor: crosshair;
}
.stage__erase-frame.is-drawing .stage__erase-box,
.stage__erase-frame.is-drawing .stage__erase-handle {
  pointer-events: none;
}
.stage__erase-draw-hint {
  position: absolute;
  top: var(--space-3);
  left: 50%;
  z-index: 6;
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px 12px;
  border-radius: var(--radius-pill);
  background: color-mix(in srgb, var(--color-primary-action) 92%, transparent);
  color: var(--color-on-primary-action);
  box-shadow: var(--shadow-md);
  font-size: var(--font-size-xs);
  font-weight: 600;
  pointer-events: none;
  transform: translateX(-50%);
  white-space: nowrap;
}
.stage__erase-frame {
  position: absolute;
  overflow: hidden;
}
.stage__erase-box {
  position: absolute;
  display: block;
  border: 2px solid var(--color-primary);
  border-radius: 3px;
  background: color-mix(in srgb, var(--color-primary) 18%, transparent);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--color-media) 55%, transparent);
  pointer-events: none;
}
.stage__erase-box.is-editable {
  pointer-events: auto;
  cursor: move;
  touch-action: none;
}
.stage__erase-box.is-selected {
  outline: 2px solid color-mix(in srgb, var(--color-primary) 62%, transparent);
  outline-offset: 1px;
}
.stage__erase-box.is-drawing {
  border-style: dashed;
  background: color-mix(in srgb, var(--color-primary) 12%, transparent);
}
.stage__erase-box.is-other-stage {
  border-color: var(--color-warning-strong, #d97706);
  background: color-mix(in srgb, var(--color-warning-strong, #d97706) 12%, transparent);
  opacity: 0.55;
}
.stage__erase-handle {
  position: absolute;
  width: 9px;
  height: 9px;
  border: 1px solid var(--color-surface);
  border-radius: 2px;
  background: var(--color-primary);
  box-shadow: var(--shadow-sm);
  touch-action: none;
}
.stage__erase-handle.is-nw { top: -6px; left: -6px; cursor: nwse-resize; }
.stage__erase-handle.is-n { top: -6px; left: calc(50% - 4px); cursor: ns-resize; }
.stage__erase-handle.is-ne { top: -6px; right: -6px; cursor: nesw-resize; }
.stage__erase-handle.is-e { top: calc(50% - 4px); right: -6px; cursor: ew-resize; }
.stage__erase-handle.is-se { bottom: -6px; right: -6px; cursor: nwse-resize; }
.stage__erase-handle.is-s { bottom: -6px; left: calc(50% - 4px); cursor: ns-resize; }
.stage__erase-handle.is-sw { bottom: -6px; left: -6px; cursor: nesw-resize; }
.stage__erase-handle.is-w { top: calc(50% - 4px); left: -6px; cursor: ew-resize; }
.stage__viewport :deep(.asset-player) {
  height: 100%;
  justify-content: center;
}
.stage__viewport :deep(video),
.stage__viewport :deep(audio) {
  width: 100%;
}
.stage__viewport :deep(video) {
  height: 100%;
  max-height: none;
  border-radius: 0;
  object-fit: contain;
}
.stage__empty {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: var(--space-2);
  padding: var(--space-5);
  text-align: center;
}
.stage__empty-title {
  margin: 0;
  font-size: var(--font-size-md);
  color: var(--color-media-text);
}
.stage__empty-desc {
  margin: 0;
  max-width: 320px;
  /* 媒体区是深色底：使用媒体前景色的降级混合，保证小字号仍达 WCAG AA。 */
  color: color-mix(in srgb, var(--color-media-text) 78%, transparent);
  font-size: var(--font-size-sm);
  line-height: 1.5;
}
.stage__audio-label {
  position: absolute;
  inset-inline: 0;
  top: 12px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  margin: 0;
  padding: 6px var(--space-3);
  background: color-mix(in srgb, var(--color-media) 82%, transparent);
  color: var(--color-media-text);
  font-size: var(--font-size-xs);
  pointer-events: none;
}
.stage__audio-label.is-spectrum {
  top: 0;
  padding-block: 10px;
  background: color-mix(in srgb, #ffffff 82%, transparent);
  border-bottom: 1px solid color-mix(in srgb, #0f172a 8%, transparent);
  color: #475569;
}
.stage__spectrum {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: flex-end;
  justify-content: center;
  gap: 3px;
  padding: 32px 24px 26px;
  /* 配音/克隆预览固定浅色底，避免纯音频项目出现整块深色画面。 */
  background:
    radial-gradient(circle at 50% 18%, color-mix(in srgb, var(--color-primary) 14%, transparent), transparent 58%),
    linear-gradient(180deg, #f8fafc 0%, #e8eef7 100%);
  overflow: hidden;
}
.stage__spectrum-bar {
  flex: 1 1 0;
  max-width: 12px;
  min-width: 2px;
  border-radius: 999px 999px 2px 2px;
  background: color-mix(in srgb, #0f172a 16%, transparent);
  transform-origin: bottom center;
  transition: background-color 120ms linear, transform 120ms linear;
}
.stage__spectrum-bar.is-played {
  background: linear-gradient(
    180deg,
    color-mix(in srgb, var(--color-primary) 78%, white),
    var(--color-primary)
  );
}
.stage__spectrum.is-playing .stage__spectrum-bar {
  animation: spectrum-pulse 900ms ease-in-out infinite alternate;
}
@keyframes spectrum-pulse {
  from { transform: scaleY(0.88); }
  to { transform: scaleY(1.08); }
}
.stage__player-bar {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex: none;
  padding: 2px 2px 0;
}
.stage__player-bar.is-audio {
  padding: var(--space-2) var(--space-3);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface-2);
}
.stage__player-toggle {
  flex: none;
}
.stage__player-time {
  flex: none;
  min-width: 62px;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
  font-variant-numeric: tabular-nums;
  text-align: center;
}
.stage__player-seek {
  flex: 1;
  min-width: 80px;
  accent-color: var(--color-primary);
  cursor: pointer;
}
.stage__player-seek:focus-visible {
  outline: 2px solid var(--color-focus);
  outline-offset: 2px;
}
.stage__foot {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  flex: none;
}
.mcs-meta-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--space-2) var(--space-4);
}
.mcs-meta {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2) var(--space-4);
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.stage__locator {
  position: relative;
  height: 12px;
  border-radius: var(--radius-sm);
  background: var(--color-surface-2);
  overflow: hidden;
}
.stage__loc {
  position: absolute;
  top: 0;
  bottom: 0;
  border-radius: var(--radius-sm);
  background: color-mix(in srgb, var(--color-primary) 32%, transparent);
}
.stage__loc.is-selected {
  background: color-mix(in srgb, var(--color-primary) 55%, transparent);
}
.stage__loc.is-active {
  background: var(--color-primary);
}
.stage__frame-bar {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--space-2);
  flex: none;
  margin-inline-start: auto;
}
.stage__frame-bar :deep(.ym-icon-btn) {
  width: 26px;
  height: 26px;
}
.stage__frame-info {
  margin: 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  font-variant-numeric: tabular-nums;
}
</style>
