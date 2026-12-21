<script setup lang="ts">
// 擦除校正面板：在视频上框选擦除块，随当前 revision 保存，并可提交 Core 本地 05 局部重算。
// 二次擦除完成后可另存最新纯净视频；项目素材、下载与预览共用同一个 clean_video 资产。
import { computed } from "vue";
import { formatTimestamp, t, tCount } from "@/i18n";
import type { EraseBlock, EraseBlockRunState } from "@/domain/types";
import YmBadge from "@/components/ui/YmBadge.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmIcon from "@/components/ui/YmIcon.vue";
import YmIconButton from "@/components/ui/YmIconButton.vue";
import YmTextInput from "@/components/ui/YmTextInput.vue";

const props = withDefaults(
  defineProps<{
    blocks: EraseBlock[];
    /** 有可绘制视频时为 true；否则保持只读说明。 */
    editable?: boolean;
    /** 已进入待框选态：按钮切换为取消，并提示在画面上拖拽创建选框。 */
    drawing?: boolean;
    /** 源视频帧率；用于毫秒与帧号互转。 */
    fps?: number;
    selectedId?: string | null;
    /** 播放器当前帧；用于“设为起始帧/结束帧”。 */
    currentFrame?: number;
    totalFrames?: number;
    busy?: boolean;
    status?: string;
    error?: string;
    warning?: string;
    canSubmit?: boolean;
    /** 每个选框的本地运行态。 */
    runStates?: Record<string, EraseBlockRunState>;
    /** 正在单独重跑的选框。 */
    blockBusy?: Record<string, boolean>;
  }>(),
  {
    editable: false,
    drawing: false,
    fps: 30,
    selectedId: null,
    currentFrame: 0,
    totalFrames: 0,
    busy: false,
    status: "",
    error: "",
    warning: "",
    canSubmit: false,
    runStates: () => ({}),
    blockBusy: () => ({}),
  },
);

const emit = defineEmits<{
  (e: "select", id: string): void;
  (e: "remove", id: string): void;
  (e: "clear"): void;
  (e: "update", id: string, patch: { startMs?: number; endMs?: number }): void;
  (e: "seekFrame", frame: number): void;
  (e: "add"): void;
  (e: "rerun", id: string): void;
  (e: "submit"): void;
  (e: "cancel"): void;
}>();

const effectiveFps = computed(() => (props.fps > 0 ? props.fps : 30));

function frameOf(ms: number): number {
  return Math.max(0, Math.round((ms / 1000) * effectiveFps.value));
}

function msOf(frame: number): number {
  return Math.max(0, Math.round((frame / effectiveFps.value) * 1000));
}

function framePercent(frame: number): number {
  const total = props.totalFrames > 0 ? props.totalFrames : 1;
  return Math.min(100, Math.max(0, (frame / total) * 100));
}

function blockFrameCount(block: EraseBlock): number {
  return Math.max(1, frameOf(block.endMs) - frameOf(block.startMs) + 1);
}

function blockDurationMs(block: EraseBlock): number {
  // 起止帧是包含关系；1 帧范围也要显示一帧的实际时长，而不是 1ms。
  return Math.max(1, Math.round((blockFrameCount(block) / effectiveFps.value) * 1000));
}

function rangeFillStyle(block: EraseBlock): Record<string, string> {
  const start = framePercent(frameOf(block.startMs));
  const end = framePercent(frameOf(block.endMs));
  return {
    left: `${start}%`,
    width: `${Math.max(0, end - start)}%`,
  };
}

function onFrame(block: EraseBlock, field: "start" | "end", raw: string): void {
  if (!block.id) return;
  const parsed = Number(raw.trim());
  if (!Number.isFinite(parsed)) return;
  const frame = Math.max(0, Math.round(parsed));
  const total = Math.max(0, props.totalFrames);
  const startFrame = frameOf(block.startMs);
  const endFrame = frameOf(block.endMs);
  // 起止帧是包含关系：允许起始帧 == 结束帧（1 帧范围）。
  const nextStart = field === "start" ? Math.max(0, Math.min(frame, endFrame)) : startFrame;
  const nextEnd =
    field === "end" ? Math.max(nextStart, Math.min(frame, total || frame)) : endFrame;
  const startMs = msOf(nextStart);
  // Core 要求 end_ms > start_ms；1 帧时保留最小 1ms 的闭区间。
  const endMs = Math.max(startMs + 1, msOf(nextEnd));
  emit("update", block.id, { startMs, endMs });
  emit("seekFrame", field === "start" ? nextStart : nextEnd);
}

type RunTone = "neutral" | "info" | "success" | "error";

const RUN_TONE: Record<EraseBlockRunState, RunTone> = {
  idle: "neutral",
  running: "info",
  done: "success",
  failed: "error",
};

const RUN_LABEL: Record<EraseBlockRunState, string> = {
  idle: "mcs.erase.stateIdle",
  running: "mcs.erase.stateRunning",
  done: "mcs.erase.stateDone",
  failed: "mcs.erase.stateFailed",
};

function requestRerun(block: EraseBlock): void {
  if (!block.id || !canRerun(block)) return;
  emit("rerun", block.id);
}

function runStateOf(block: EraseBlock): EraseBlockRunState {
  if (!block.id) return "idle";
  return props.runStates[block.id] ?? "idle";
}

function runToneOf(block: EraseBlock): RunTone {
  return RUN_TONE[runStateOf(block)];
}

function runLabelOf(block: EraseBlock): string {
  return t(RUN_LABEL[runStateOf(block)]);
}

function canRerun(block: EraseBlock): boolean {
  if (!props.editable || !block.id || props.busy) return false;
  if (props.blockBusy[block.id]) return false;
  const state = runStateOf(block);
  return state === "done" || state === "failed";
}

/** 每个端点有自己的上一帧/下一帧，避免用户不知道按钮在调起始帧还是结束帧。 */
function canStepFrame(block: EraseBlock, field: "start" | "end", delta: number): boolean {
  if (!props.editable || !block.id) return false;
  const start = frameOf(block.startMs);
  const end = frameOf(block.endMs);
  if (field === "start") {
    const next = start + delta;
    return next >= 0 && next <= end;
  }
  const next = end + delta;
  return next >= start && next <= Math.max(0, props.totalFrames);
}

function stepFrame(block: EraseBlock, field: "start" | "end", delta: number): void {
  if (!canStepFrame(block, field, delta)) return;
  const current = field === "start" ? frameOf(block.startMs) : frameOf(block.endMs);
  onFrame(block, field, String(current + delta));
}
</script>

<template>
  <section class="erase-panel">
    <header class="erase-panel__head">
      <div class="erase-panel__headline">
        <h2 class="erase-panel__title">{{ t("mcs.erase.title") }}</h2>
        <YmBadge v-if="!editable" tone="neutral">{{ t("mcs.erase.readOnly") }}</YmBadge>
      </div>
      <div class="erase-panel__tip">
        <YmIcon name="info" :size="15" />
        <span v-if="editable">
          {{ t("mcs.erase.hint") }} {{ t("mcs.erase.tipSubmit") }}
        </span>
        <span v-else>{{ t("mcs.erase.pending") }}</span>
      </div>
    </header>

    <div v-if="editable" class="erase-panel__action-bar">
      <YmButton
        :variant="drawing ? 'primary' : 'secondary'"
        size="md"
        :icon="drawing ? 'x' : 'plus'"
        :aria-pressed="drawing"
        data-testid="erase-add"
        @click="emit('add')"
      >
        {{ drawing ? t("common.cancel") : t("mcs.erase.addRegion") }}
      </YmButton>
      <YmButton
        variant="primary"
        size="md"
        :loading="busy"
        :disabled="!canSubmit || busy"
        data-testid="erase-submit"
        @click="emit('submit')"
      >
        {{ t("mcs.erase.submit") }}
      </YmButton>
      <YmButton
        v-if="busy"
        variant="secondary"
        size="md"
        data-testid="erase-cancel"
        @click="emit('cancel')"
      >
        {{ t("common.cancel") }}
      </YmButton>
    </div>

    <p
      v-if="editable && drawing"
      class="erase-panel__drawing"
      role="status"
      data-testid="erase-drawing-hint"
    >
      <YmIcon name="eraser" :size="14" />
      <span>{{ t("mcs.erase.tipCreate") }}</span>
    </p>

    <div class="erase-panel__summary">
      <p v-if="blocks.length > 0" class="erase-panel__count">
        {{ tCount("mcs.erase.blocks", blocks.length) }}
      </p>
      <p v-else class="erase-panel__count">{{ t("mcs.erase.noBlocks") }}</p>
      <YmButton
        v-if="editable && blocks.length > 0"
        variant="ghost"
        size="sm"
        data-testid="erase-clear"
        @click="emit('clear')"
      >
        {{ t("mcs.erase.clear") }}
      </YmButton>
    </div>

    <p v-if="editable" class="erase-panel__meta">
      {{ t("mcs.erase.metaSummary", {
        total: totalFrames,
        fps: effectiveFps,
        frame: currentFrame,
      }) }}
    </p>

    <p v-if="warning" class="erase-panel__warning" role="status"><bdi>{{ warning }}</bdi></p>
    <p v-if="status" class="erase-panel__status" role="status"><bdi>{{ status }}</bdi></p>
    <p v-if="error" class="erase-panel__error" role="alert"><bdi>{{ error }}</bdi></p>

    <ul v-if="blocks.length > 0" class="erase-panel__list">
      <li
        v-for="(block, index) in blocks"
        :key="block.id ?? index"
        class="erase-panel__block"
        :class="{ 'is-selected': selectedId === block.id }"
        data-testid="erase-block"
        @click="block.id && emit('select', block.id)"
      >
        <div class="erase-panel__block-head">
          <span class="erase-panel__block-name">
            {{ t("mcs.erase.blockName", { index: index + 1 }) }}
          </span>
          <YmBadge
            v-if="editable && block.id"
            :tone="runToneOf(block)"
            class="erase-panel__block-state"
            data-testid="erase-block-state"
          >
            {{ runLabelOf(block) }}
          </YmBadge>
          <span class="erase-panel__block-source">
            {{ block.source === "source" ? t("mcs.stage.source") : t("mcs.stage.clean") }}
          </span>
          <YmIconButton
            v-if="editable && block.id"
            class="erase-panel__remove"
            name="trash"
            :label="t('mcs.erase.remove')"
            :size="15"
            variant="danger"
            data-testid="erase-remove"
            @click.stop="emit('remove', block.id)"
          />
        </div>

        <p class="erase-panel__note">{{ t("mcs.erase.patchNote") }}</p>
        <div class="erase-panel__range-head">
          <span class="erase-panel__range-label">{{ t("mcs.erase.rangeLabel") }}</span>
          <span class="erase-panel__range-value mono" dir="ltr">
            {{ frameOf(block.startMs) }}–{{ frameOf(block.endMs) }} 帧
          </span>
        </div>
        <div class="erase-panel__range-row">
          <div class="erase-panel__range-stack">
            <span class="erase-panel__range-track">
              <span class="erase-panel__range-fill" :style="rangeFillStyle(block)"></span>
            </span>
            <input
              class="erase-panel__range-input is-start"
              type="range"
              min="0"
              :max="Math.max(0, totalFrames)"
              step="1"
              :value="frameOf(block.startMs)"
              :disabled="!editable"
              :aria-label="t('mcs.erase.startFrame')"
              @input="onFrame(block, 'start', ($event.target as HTMLInputElement).value)"
            />
            <input
              class="erase-panel__range-input is-end"
              type="range"
              min="0"
              :max="Math.max(0, totalFrames)"
              step="1"
              :value="frameOf(block.endMs)"
              :disabled="!editable"
              :aria-label="t('mcs.erase.endFrame')"
              @input="onFrame(block, 'end', ($event.target as HTMLInputElement).value)"
            />
          </div>
        </div>
        <p class="erase-panel__range-summary">
          {{ t("mcs.erase.rangeSummary", {
            frames: blockFrameCount(block),
            ms: blockDurationMs(block),
          }) }}
        </p>

        <div class="erase-panel__frame-list">
          <div class="erase-panel__frame-row">
            <span class="erase-panel__frame-label">{{ t("mcs.erase.startFrame") }}</span>
            <YmIconButton
              name="chevron-left"
              :label="`${t('mcs.erase.startFrame')} · ${t('mcs.erase.prevFrame')}`"
              :size="15"
              :disabled="!canStepFrame(block, 'start', -1)"
              @click.stop="stepFrame(block, 'start', -1)"
            />
            <YmTextInput
              class="erase-panel__frame-input"
              dir="ltr"
              type="number"
              :model-value="String(frameOf(block.startMs))"
              :disabled="!editable"
              @update:model-value="onFrame(block, 'start', $event)"
            />
            <YmIconButton
              name="chevron-right"
              :label="`${t('mcs.erase.startFrame')} · ${t('mcs.erase.nextFrame')}`"
              :size="15"
              :disabled="!canStepFrame(block, 'start', 1)"
              @click.stop="stepFrame(block, 'start', 1)"
            />
          </div>

          <div class="erase-panel__frame-row">
            <span class="erase-panel__frame-label">{{ t("mcs.erase.endFrame") }}</span>
            <YmIconButton
              name="chevron-left"
              :label="`${t('mcs.erase.endFrame')} · ${t('mcs.erase.prevFrame')}`"
              :size="15"
              :disabled="!canStepFrame(block, 'end', -1)"
              @click.stop="stepFrame(block, 'end', -1)"
            />
            <YmTextInput
              class="erase-panel__frame-input"
              dir="ltr"
              type="number"
              :model-value="String(frameOf(block.endMs))"
              :disabled="!editable"
              @update:model-value="onFrame(block, 'end', $event)"
            />
            <YmIconButton
              name="chevron-right"
              :label="`${t('mcs.erase.endFrame')} · ${t('mcs.erase.nextFrame')}`"
              :size="15"
              :disabled="!canStepFrame(block, 'end', 1)"
              @click.stop="stepFrame(block, 'end', 1)"
            />
          </div>
        </div>

        <div class="erase-panel__facts">
          <span>
            {{ t("mcs.erase.correspondingTime", {
              start: formatTimestamp(block.startMs),
              end: formatTimestamp(block.endMs),
              fps: effectiveFps,
            }) }}
          </span>
          <span>bbox <bdi dir="ltr">{{ block.bbox.join(", ") }}</bdi></span>
        </div>

        <div v-if="canRerun(block)" class="erase-panel__block-foot">
          <YmButton
            size="sm"
            variant="secondary"
            :loading="Boolean(block.id && blockBusy[block.id])"
            data-testid="erase-rerun"
            @click.stop="requestRerun(block)"
          >
            {{ t("mcs.erase.rerun") }}
          </YmButton>
        </div>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.erase-panel {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: var(--space-3);
  min-height: 0;
}
.erase-panel__head {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding-bottom: var(--space-3);
  border-bottom: 1px solid var(--color-border);
}
.erase-panel__headline {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
}
.erase-panel__title {
  margin: 0;
  font-size: var(--font-size-lg);
  font-weight: 600;
  color: var(--color-text);
}
.erase-panel__tip {
  display: flex;
  gap: var(--space-2);
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-control);
  background: var(--color-surface-2);
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  line-height: 1.5;
}
.erase-panel__tip svg {
  flex: none;
  margin-top: 1px;
  color: var(--color-text-faint);
}
.erase-panel__action-bar {
  flex: none;
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
.erase-panel__action-bar :deep(.ym-btn) {
  flex: 1;
}
.erase-panel__drawing {
  display: flex;
  flex: none;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border: 1px dashed var(--color-primary);
  border-radius: var(--radius-control);
  background: var(--color-primary-soft);
  color: var(--color-primary-ink);
  font-size: var(--font-size-xs);
  font-weight: 600;
  line-height: 1.4;
}
.erase-panel__summary {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}
.erase-panel__meta {
  flex: none;
  margin: 0;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
  font-variant-numeric: tabular-nums;
}
.erase-panel__count {
  margin: 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.erase-panel__status,
.erase-panel__warning,
.erase-panel__error {
  flex: none;
  margin: 0;
  padding: 0 var(--space-1);
  font-size: var(--font-size-xs);
  line-height: 1.5;
}
.erase-panel__status {
  flex: none;
  color: var(--color-text-muted);
}
.erase-panel__warning {
  flex: none;
  color: var(--color-warning-strong);
}
.erase-panel__error {
  color: var(--color-error-strong);
}
.erase-panel__list {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: var(--space-2);
  min-height: 0;
  margin: 0;
  padding: 0 var(--space-1) 0 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-gutter: stable;
  list-style: none;
}
@container mcs (max-width: 700px) {
  .erase-panel__list {
    overflow: visible;
  }
}
.erase-panel__block {
  padding: var(--space-3);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-control);
  background: var(--color-surface);
  cursor: pointer;
  transition:
    border-color var(--motion-duration-base) var(--motion-ease-out),
    background var(--motion-duration-base) var(--motion-ease-out);
}
.erase-panel__block:hover {
  border-color: var(--color-border-strong);
}
.erase-panel__block.is-selected {
  border-color: var(--color-primary);
  background: color-mix(in srgb, var(--color-primary) 5%, var(--color-surface));
}
.erase-panel__block-foot {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--space-2);
  margin-top: var(--space-2);
}
.erase-panel__note {
  margin: var(--space-2) 0 0;
  padding: var(--space-2);
  border-radius: var(--radius-sm);
  background: var(--color-surface-2);
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  line-height: 1.5;
}
.erase-panel__block-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
.erase-panel__block-name {
  min-width: 0;
  font-size: var(--font-size-sm);
  font-weight: 600;
  color: var(--color-text);
}
.erase-panel__block-state {
  flex: none;
}
.erase-panel__block-source {
  margin-inline-start: auto;
  padding: 1px 7px;
  border-radius: var(--radius-pill);
  background: var(--color-surface-3);
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
}
.erase-panel__remove {
  flex: none;
}
.erase-panel__range-summary {
  margin: 4px 0 0;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
  text-align: end;
  font-variant-numeric: tabular-nums;
}
.erase-panel__frame-list {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin-top: var(--space-3);
}
.erase-panel__frame-row {
  display: flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
}
.erase-panel__frame-row :deep(.ym-icon-btn) {
  width: 26px;
  height: 26px;
  flex: none;
}
.erase-panel__frame-label {
  flex: none;
  min-width: 42px;
  white-space: nowrap;
}
.erase-panel__frame-input {
  flex: 1;
  min-width: 0;
}
.erase-panel__frame-input :deep(.ym-input) {
  width: 100%;
  min-width: 0;
}
.erase-panel__range-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
  margin-top: var(--space-3);
}
.erase-panel__range-label {
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  white-space: nowrap;
}
.erase-panel__range-row {
  display: flex;
  align-items: center;
  margin-top: 2px;
}
.erase-panel__range-stack {
  position: relative;
  flex: 1;
  min-width: 80px;
  height: 22px;
}
.erase-panel__range-track {
  position: absolute;
  inset-inline: 0;
  top: 50%;
  height: 4px;
  transform: translateY(-50%);
  border-radius: var(--radius-pill);
  background: var(--color-surface-3);
}
.erase-panel__range-fill {
  position: absolute;
  top: 0;
  bottom: 0;
  border-radius: var(--radius-pill);
  background: var(--color-primary);
}
.erase-panel__range-input {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 22px;
  margin: 0;
  padding: 0;
  appearance: none;
  background: transparent;
  pointer-events: none;
}
.erase-panel__range-input::-webkit-slider-runnable-track {
  background: transparent;
}
.erase-panel__range-input::-moz-range-track {
  background: transparent;
}
.erase-panel__range-input::-webkit-slider-thumb {
  appearance: none;
  width: 14px;
  height: 14px;
  margin-top: 1px;
  border: 2px solid var(--color-primary);
  border-radius: 50%;
  background: var(--color-surface);
  box-shadow: var(--shadow-sm);
  pointer-events: auto;
  cursor: ew-resize;
}
.erase-panel__range-input::-moz-range-thumb {
  width: 14px;
  height: 14px;
  border: 2px solid var(--color-primary);
  border-radius: 50%;
  background: var(--color-surface);
  box-shadow: var(--shadow-sm);
  pointer-events: auto;
  cursor: ew-resize;
}
.erase-panel__range-value {
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  text-align: end;
  font-variant-numeric: tabular-nums;
}
.erase-panel__facts {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-3);
  margin-top: var(--space-2);
  color: var(--color-text-faint);
  font-size: var(--font-size-2xs);
  font-variant-numeric: tabular-nums;
}
</style>
