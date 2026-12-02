<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { useRouter } from "vue-router";
import { formatDate, t } from "@/i18n";
import { taskStatusLabelKey, taskStatusTone } from "@/domain/status";
import type { ExportRecord } from "@/domain/types";
import YmBadge from "@/components/ui/YmBadge.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmIcon from "@/components/ui/YmIcon.vue";
import { useExportsStore } from "@/stores/exports";
import { useProjectsStore } from "@/stores/projects";

const router = useRouter();
const store = useExportsStore();
const projects = useProjectsStore();

const open = ref(false);
const root = ref<HTMLElement | null>(null);

const sorted = computed(() =>
  [...store.items].sort((a, b) => {
    const rank = (status: ExportRecord["status"]) =>
      status === "RUNNING" || status === "QUEUED" || status === "WAITING_RESOURCE"
        ? 0
        : status === "FAILED" || status === "INTERRUPTED"
          ? 1
          : 2;
    return rank(a.status) - rank(b.status) || b.createdAt.localeCompare(a.createdAt);
  }),
);

let timer: number | undefined;

async function load(): Promise<void> {
  await store.refresh();
  if (projects.items.length === 0) await projects.load().catch(() => undefined);
}

function toggle(): void {
  open.value = !open.value;
  if (open.value) void load();
}

function closeOnOutside(event: MouseEvent): void {
  if (root.value && !root.value.contains(event.target as Node)) open.value = false;
}

function openProject(record: ExportRecord): void {
  open.value = false;
  void router.push(`/projects/${encodeURIComponent(record.projectId)}`);
}

async function openOutput(record: ExportRecord): Promise<void> {
  if (!record.outputPath) return;
  const desktopApi = typeof window !== "undefined" ? window.yaomu?.api : undefined;
  if (desktopApi?.openPath) {
    try {
      await desktopApi.openPath(record.outputPath);
    } catch {
      /* 打不开时保持面板，不暴露底层错误 */
    }
  }
}

function kindLabel(record: ExportRecord): string {
  const key =
    record.kind === "video" ? "exportCenter.kind.video" : record.kind === "audio" ? "exportCenter.kind.audio" : "exportCenter.kind.subtitle";
  return t(key);
}

onMounted(() => {
  document.addEventListener("mousedown", closeOnOutside);
  window.addEventListener("focus", () => void load());
  void load();
  timer = window.setInterval(() => void load(), 15_000);
});
onBeforeUnmount(() => {
  document.removeEventListener("mousedown", closeOnOutside);
  window.removeEventListener("focus", () => void load());
  if (timer !== undefined) window.clearInterval(timer);
});
</script>

<template>
  <div ref="root" class="export-center">
    <button
      type="button"
      class="export-center__trigger"
      :aria-label="t('common.export')"
      :title="t('common.export')"
      :aria-expanded="open"
      data-testid="export-center-trigger"
      @click="toggle"
    >
      <YmIcon name="download" :size="16" />
      <span v-if="store.attentionCount" class="export-center__badge">
        {{ store.attentionCount > 99 ? "99+" : store.attentionCount }}
      </span>
    </button>

    <div v-if="open" class="export-center__panel" role="dialog" :aria-label="t('common.export')">
      <header class="export-center__head">
        <h3>{{ t("common.export") }}</h3>
        <YmButton variant="ghost" size="sm" :loading="store.loading" @click="load">
          {{ t("common.refresh") }}
        </YmButton>
      </header>

      <p v-if="store.error" class="export-center__error">{{ t("exportCenter.error") }}</p>
      <div v-else-if="store.items.length === 0" class="export-center__empty">
        <YmIcon name="download" :size="24" />
        <p>{{ t("exportCenter.empty") }}</p>
      </div>
      <ul v-else class="export-center__list">
        <li v-for="record in sorted" :key="record.id" class="export-center__item">
          <div class="export-center__main">
            <div class="export-center__row">
              <span class="export-center__kind">{{ kindLabel(record) }} · {{ record.format }}</span>
              <YmBadge :tone="taskStatusTone(record.status)">
                {{ t(taskStatusLabelKey(record.status)) }}
              </YmBadge>
            </div>
            <div class="export-center__meta">
              <span>{{ projects.items.find((p) => p.id === record.projectId)?.name ?? record.projectId }}</span>
              <span>{{ formatDate(record.createdAt) }}</span>
              <span v-if="record.outputPath" class="export-center__path">{{ record.outputPath }}</span>
            </div>
          </div>
          <div class="export-center__actions">
            <YmButton variant="ghost" size="sm" @click="openProject(record)">
              {{ t("exportCenter.openProject") }}
            </YmButton>
            <YmButton
              v-if="record.outputPath"
              variant="ghost"
              size="sm"
              icon="external"
              @click="openOutput(record)"
            >
              {{ t("exportCenter.openOutput") }}
            </YmButton>
          </div>
        </li>
      </ul>
    </div>
  </div>
</template>

<style scoped>
.export-center {
  position: relative;
}
.export-center__trigger {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  border-radius: var(--radius-md);
  color: var(--color-text-muted);
  transition: background var(--motion-duration-snap) var(--motion-ease-out);
}
.export-center__trigger:hover {
  background: var(--color-surface-2);
}
.export-center__badge {
  position: absolute;
  top: -2px;
  right: -3px;
  min-width: 15px;
  height: 15px;
  padding: 0 3px;
  border-radius: 999px;
  background: var(--color-primary-action);
  color: var(--color-on-primary-action);
  font-size: 9px;
  font-weight: 700;
  line-height: 15px;
  text-align: center;
}
.export-center__panel {
  position: absolute;
  top: calc(100% + 8px);
  right: 0;
  z-index: 40;
  width: min(420px, calc(100vw - 32px));
  padding: 12px;
  border: 1px solid var(--color-border-strong);
  border-radius: var(--radius-lg);
  background: var(--color-surface);
  box-shadow: var(--shadow-lg);
}
.export-center__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.export-center__head h3 {
  font-size: var(--font-size-sm);
  font-weight: 600;
}
.export-center__error {
  color: var(--color-error-strong);
  font-size: var(--font-size-xs);
}
.export-center__empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  padding: 20px 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
.export-center__list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 360px;
  margin: 10px 0 0;
  padding: 0;
  overflow: auto;
  list-style: none;
}
.export-center__item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 10px;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface);
}
.export-center__main {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}
.export-center__row {
  display: flex;
  align-items: center;
  gap: 8px;
}
.export-center__kind {
  font-size: var(--font-size-sm);
  font-weight: 600;
}
.export-center__meta {
  display: flex;
  flex-direction: column;
  gap: 1px;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
}
.export-center__path {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.export-center__actions {
  display: flex;
  flex: none;
  gap: 4px;
}
</style>
