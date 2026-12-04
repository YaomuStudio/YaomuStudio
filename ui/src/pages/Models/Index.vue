<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { useRoute } from "vue-router";
import { t } from "@/i18n";
import { fallbackErrorNotice, renderNotice } from "@/i18n/notice";
import { api } from "@/api";
import { useModelGatewayStore } from "@/stores/modelGateway";
import type {
  ModelGatewayView,
  ModelResidentState,
  ModelSlotView,
} from "@/domain/types";
import YmBadge from "@/components/ui/YmBadge.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmNotice from "@/components/ui/YmNotice.vue";
import YmTextInput from "@/components/ui/YmTextInput.vue";

const route = useRoute();
const gateway = useModelGatewayStore();

const view = ref<ModelGatewayView | null>(null);
const loading = ref(false);
const errorText = ref("");
const busySlot = ref<string | null>(null);
const editingSlot = ref<string | null>(null);
const modelDraft = ref("");

const highlightedSlots = computed<Set<string>>(() => {
  const raw = route.query.slots;
  const values = (Array.isArray(raw) ? raw : raw ? [raw] : []).flatMap((value) =>
    String(value).split(","),
  );
  return new Set(values.map((value) => value.trim()).filter((value) => value.length > 0));
});

function slotLabel(slot: string): string {
  switch (slot) {
    case "asr":
      return t("slot.asr");
    case "translate":
      return t("slot.translate");
    case "voice-clone":
      return t("slot.voiceClone");
    case "ocr":
      return t("slot.ocr");
    case "subtitle-erase":
      return t("slot.subtitleErase");
    case "separation":
      return t("slot.separation");
    case "tts":
      return t("slot.tts");
    default:
      return slot;
  }
}

function residentLabel(state: ModelResidentState): string {
  switch (state) {
    case "starting":
      return t("models.gateway.resident.starting");
    case "ready":
      return t("models.gateway.resident.ready");
    case "busy":
      return t("models.gateway.resident.busy");
    case "stopping":
      return t("models.gateway.resident.stopping");
    default:
      return t("models.gateway.resident.stopped");
  }
}

function residentTone(state: ModelResidentState): "neutral" | "success" | "warning" | "info" {
  switch (state) {
    case "ready":
      return "success";
    case "busy":
      return "info";
    case "starting":
    case "stopping":
      return "warning";
    default:
      return "neutral";
  }
}

function isTransient(state: ModelGatewayView | null): boolean {
  return !!state?.slots.some(
    (slot) => slot.resident === "starting" || slot.resident === "stopping",
  );
}

function hasActiveJob(state: ModelGatewayView | null): boolean {
  return !!state?.slots.some((slot) => slot.jobState === "running");
}

// flashserver 的 preload 即磁盘/下载状态：preloading = 正在下载（即便不是本次点击发起）。
// 只有 job 明确失败时才不算「下载中」，交给错误块 + 重试。
function isSlotBusy(slot: ModelSlotView): boolean {
  if (slot.jobState === "failed") return false;
  return (
    slot.jobState === "running" ||
    slot.preload === "preloading" ||
    slot.preload === "unloading"
  );
}

function preloadText(slot: ModelSlotView): string {
  if (
    slot.jobState === "running" ||
    (slot.preload === "preloading" && slot.jobState !== "failed")
  ) {
    return t("models.gateway.preload.preloading");
  }
  if (slot.preload === "preloaded") return t("models.gateway.preload.preloaded");
  if (slot.preload === "unloading") return t("models.gateway.preload.unloading");
  return t("models.gateway.preload.absent");
}

let pollTimer: ReturnType<typeof setInterval> | undefined;
// 点击预载后强制轮询一段时间：flashserver 注册 job 有延迟，立即刷新可能仍是 absent。
let forcedPollUntil = 0;

function syncPolling(): void {
  if (view.value?.slots.some((slot) => slot.jobState === "failed")) {
    // 已拿到失败结果（错误已展示），停止强制轮询。
    forcedPollUntil = 0;
  }
  // 引擎暂时未连接时也要持续重试，等 flashserver 起来后自动恢复，不用手动刷新。
  const unreachable = view.value !== null && !view.value.reachable;
  const needPoll =
    unreachable ||
    isTransient(view.value) ||
    hasActiveJob(view.value) ||
    Date.now() < forcedPollUntil;
  if (needPoll) {
    if (!pollTimer) pollTimer = setInterval(() => void load(true), 3000);
  } else if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = undefined;
  }
}

// quiet：后台轮询不点亮「刷新」按钮，避免每 3 秒闪一次转圈。
async function load(quiet = false): Promise<void> {
  if (!quiet) loading.value = true;
  try {
    view.value = await gateway.refresh();
    if (!quiet) errorText.value = "";
  } catch (err) {
    errorText.value = renderNotice(fallbackErrorNotice(err, "models.gateway.loadFailed"));
  } finally {
    if (!quiet) loading.value = false;
    syncPolling();
  }
}

async function runSlot(slot: string, action: "preload" | "unload"): Promise<void> {
  busySlot.value = slot;
  errorText.value = "";
  forcedPollUntil = Date.now() + 120_000;
  try {
    if (action === "preload") {
      await api.preloadModelSlot(slot);
    } else {
      await api.unloadModelSlot(slot);
    }
    view.value = await gateway.refresh();
  } catch (err) {
    errorText.value = renderNotice(fallbackErrorNotice(err, "models.gateway.loadFailed"));
  } finally {
    busySlot.value = null;
    syncPolling();
  }
}

function startEditModel(slot: ModelSlotView): void {
  editingSlot.value = slot.slot;
  modelDraft.value = slot.modelOverride ?? slot.modelId;
}

async function applyModel(slot: string, modelId: string): Promise<void> {
  busySlot.value = slot;
  errorText.value = "";
  try {
    await api.setModelSlot(slot, modelId);
    view.value = await gateway.refresh();
    editingSlot.value = null;
  } catch (err) {
    errorText.value = renderNotice(fallbackErrorNotice(err, "models.gateway.loadFailed"));
  } finally {
    busySlot.value = null;
    syncPolling();
  }
}

function saveModel(slot: string): void {
  void applyModel(slot, modelDraft.value.trim());
}

function resetModel(slot: string): void {
  void applyModel(slot, "");
}

onMounted(() => void load());

onBeforeUnmount(() => {
  if (pollTimer) clearInterval(pollTimer);
  pollTimer = undefined;
});
</script>

<template>
  <div class="page">
    <header class="page__head">
      <div>
        <h1 class="page__title">{{ t("models.title") }}</h1>
        <p class="page__desc">{{ t("models.desc") }}</p>
      </div>
      <YmButton
        variant="secondary"
        size="sm"
        icon="refresh"
        :loading="loading"
        @click="load"
      >
        {{ t("models.refresh") }}
      </YmButton>
    </header>

    <YmNotice v-if="errorText" tone="error">
      <bdi>{{ errorText }}</bdi>
    </YmNotice>
    <YmNotice v-if="view && !view.reachable" tone="warning">
      <div class="env-block">
        <bdi>{{ t("models.gateway.notReachable") }}</bdi>
        <p v-if="view.error" class="muted mono"><bdi>{{ view.error }}</bdi></p>
      </div>
    </YmNotice>

    <p v-if="loading && !view" class="muted">{{ t("common.loading") }}</p>
    <div v-else-if="view && view.slots.length" class="cards">
      <article
        v-for="slot in view.slots"
        :key="slot.slot"
        class="slot"
        :class="{ 'slot--needed': highlightedSlots.has(slot.slot) }"
      >
        <header class="slot__head">
          <div class="slot__title">
            <h3>{{ slotLabel(slot.slot) }}</h3>
          </div>
          <YmBadge :tone="residentTone(slot.resident)">
            {{ residentLabel(slot.resident) }}
          </YmBadge>
        </header>
        <p v-if="highlightedSlots.has(slot.slot)" class="slot__needed">
          {{ t("models.gateway.needed") }}
        </p>
        <dl class="meta">
          <div class="meta__row">
            <dt>{{ t("models.gateway.model") }}</dt>
            <dd class="mono"><bdi>{{ slot.modelId }}</bdi></dd>
          </div>
          <div class="meta__row">
            <dt>{{ t("models.gateway.preload") }}</dt>
            <dd>{{ preloadText(slot) }}</dd>
          </div>
          <div class="meta__row">
            <dt>{{ t("models.gateway.activeRequests") }}</dt>
            <dd>{{ slot.activeRequests }}</dd>
          </div>
        </dl>
        <div class="slot__model">
          <template v-if="editingSlot === slot.slot">
            <YmTextInput
              v-model="modelDraft"
              :placeholder="t('models.gateway.modelPlaceholder')"
            />
            <div class="slot__model-actions">
              <YmButton size="sm" :loading="busySlot === slot.slot" @click="saveModel(slot.slot)">
                {{ t("common.save") }}
              </YmButton>
              <YmButton
                variant="secondary"
                size="sm"
                :disabled="busySlot === slot.slot"
                @click="resetModel(slot.slot)"
              >
                {{ t("models.gateway.resetToDefault") }}
              </YmButton>
              <YmButton variant="ghost" size="sm" @click="editingSlot = null">
                {{ t("common.cancel") }}
              </YmButton>
            </div>
          </template>
          <YmButton v-else variant="secondary" size="sm" @click="startEditModel(slot)">
            {{ t("models.gateway.changeModel") }}
          </YmButton>
        </div>
        <p v-if="slot.jobError" class="slot__error">
          <strong>{{ t("models.gateway.jobFailed") }}</strong>
          <bdi>{{ slot.jobError }}</bdi>
        </p>
        <div class="slot__actions">
          <YmButton v-if="isSlotBusy(slot)" variant="secondary" size="sm" loading disabled>
            {{ t("models.gateway.preload.preloading") }}
          </YmButton>
          <YmButton
            v-else-if="slot.jobState === 'failed'"
            size="sm"
            :loading="busySlot === slot.slot"
            :disabled="!view.reachable || (busySlot !== null && busySlot !== slot.slot)"
            @click="runSlot(slot.slot, 'preload')"
          >
            {{ t("common.retry") }}
          </YmButton>
          <YmButton
            v-else-if="slot.preload === 'preloaded'"
            variant="secondary"
            size="sm"
            :loading="busySlot === slot.slot"
            :disabled="!view.reachable || (busySlot !== null && busySlot !== slot.slot)"
            @click="runSlot(slot.slot, 'unload')"
          >
            {{ t("models.gateway.unload") }}
          </YmButton>
          <YmButton
            v-else
            size="sm"
            :loading="busySlot === slot.slot"
            :disabled="!view.reachable || (busySlot !== null && busySlot !== slot.slot)"
            @click="runSlot(slot.slot, 'preload')"
          >
            {{ t("models.gateway.preload") }}
          </YmButton>
        </div>
      </article>
    </div>
    <p v-else class="muted">{{ t("models.gateway.empty") }}</p>
  </div>
</template>

<style scoped>
.page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  max-width: 1080px;
}
.page__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-4);
}
.page__title {
  font-size: var(--font-size-xl);
}
.page__desc {
  margin-top: var(--space-1);
  color: var(--color-text-muted);
}
.cards {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(320px, 1fr));
  gap: var(--space-3);
}
.slot {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
  background: var(--color-surface);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-lg);
}
.slot--needed {
  border-color: var(--color-primary);
  box-shadow: 0 0 0 1px var(--color-primary-soft);
}
.slot__needed {
  color: var(--color-primary);
  font-size: var(--font-size-xs);
  font-weight: 500;
}
.slot__model {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}
.slot__model-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}
.slot__error {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  padding: var(--space-2) var(--space-3);
  border-radius: var(--radius-md);
  background: var(--color-error-soft);
  color: var(--color-error-strong);
  font-size: var(--font-size-xs);
  word-break: break-word;
}
.slot__error strong {
  font-weight: 600;
}
.slot__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}
.slot__title h3 {
  font-size: var(--font-size-lg);
}
.meta {
  margin: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  font-size: var(--font-size-sm);
}
.meta__row {
  display: grid;
  grid-template-columns: 96px minmax(0, 1fr);
  gap: var(--space-2);
}
.meta__row dt {
  color: var(--color-text-faint);
}
.meta__row dd {
  margin: 0;
  color: var(--color-text-muted);
  word-break: break-word;
}
.slot__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  padding-top: var(--space-2);
  border-top: 1px solid var(--color-border);
}
.muted {
  color: var(--color-text-muted);
}
</style>
