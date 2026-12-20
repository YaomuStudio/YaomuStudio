<script setup lang="ts">
import { computed } from "vue";
import { useRouter } from "vue-router";
import { formatDate, t } from "@/i18n";
import { taskStatusLabelKey, taskStatusTone } from "@/domain/status";
import type { ExportRecord } from "@/domain/types";
import { useProjectsStore } from "@/stores/projects";
import YmBadge from "@/components/ui/YmBadge.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmIcon from "@/components/ui/YmIcon.vue";

const props = defineProps<{
  records: ExportRecord[];
  loading?: boolean;
  error?: boolean;
}>();

const router = useRouter();
const projects = useProjectsStore();

const sorted = computed(() =>
  [...props.records].sort((a, b) => {
    const rank = (status: ExportRecord["status"]) =>
      status === "RUNNING" || status === "QUEUED" || status === "WAITING_RESOURCE"
        ? 0
        : status === "FAILED" || status === "INTERRUPTED"
          ? 1
          : 2;
    return rank(a.status) - rank(b.status) || b.createdAt.localeCompare(a.createdAt);
  }),
);

function kindLabel(record: ExportRecord): string {
  const key =
    record.kind === "video"
      ? "exportCenter.kind.video"
      : record.kind === "audio"
        ? "exportCenter.kind.audio"
        : "exportCenter.kind.subtitle";
  return t(key);
}

function projectName(record: ExportRecord): string {
  return projects.items.find((item) => item.id === record.projectId)?.name ?? record.projectId;
}

function containingDirectory(filePath: string): string {
  const normalized = filePath.replace(/\\/g, "/");
  const slash = normalized.lastIndexOf("/");
  return slash > 0 ? filePath.slice(0, slash) : filePath;
}

function openProject(record: ExportRecord): void {
  void router.push(`/projects/${encodeURIComponent(record.projectId)}`);
}

async function openOutput(record: ExportRecord): Promise<void> {
  if (!record.outputPath) return;
  const desktopApi = typeof window !== "undefined" ? window.yaomu?.api : undefined;
  if (!desktopApi?.openPath) return;
  try {
    // Main 只授权 Core 返回的导出目录，不授权任意文件路径。
    await desktopApi.openPath(containingDirectory(record.outputPath));
  } catch {
    // 打不开时保持列表，不暴露底层错误。
  }
}
</script>

<template>
  <p v-if="error" class="export-record-list__error" role="alert">
    {{ t("exportCenter.error") }}
  </p>
  <div v-else-if="!loading && records.length === 0" class="export-record-list__empty">
    <YmIcon name="download" :size="24" />
    <p>{{ t("exportCenter.empty") }}</p>
  </div>
  <ul v-else class="export-record-list">
    <li v-for="record in sorted" :key="record.id" class="export-record-list__item">
      <div class="export-record-list__main">
        <div class="export-record-list__row">
          <span class="export-record-list__kind">{{ kindLabel(record) }} · {{ record.format }}</span>
          <YmBadge :tone="taskStatusTone(record.status)">
            {{ t(taskStatusLabelKey(record.status)) }}
          </YmBadge>
        </div>
        <div class="export-record-list__meta">
          <span>{{ projectName(record) }}</span>
          <span>{{ formatDate(record.createdAt) }}</span>
          <span v-if="record.outputPath" class="export-record-list__path" :title="record.outputPath">
            {{ record.outputPath }}
          </span>
        </div>
      </div>
      <div class="export-record-list__actions">
        <YmButton variant="ghost" size="sm" @click="openProject(record)">
          {{ t("exportCenter.openProject") }}
        </YmButton>
        <YmButton
          v-if="record.outputPath"
          variant="ghost"
          size="sm"
          icon="folder-open"
          @click="openOutput(record)"
        >
          {{ t("pipeline.export.openFolder") }}
        </YmButton>
      </div>
    </li>
  </ul>
</template>

<style scoped>
.export-record-list__error {
  margin: 0;
  color: var(--color-error-strong);
  font-size: var(--font-size-xs);
}
.export-record-list__empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: var(--space-5) var(--space-4);
  color: var(--color-text-faint);
  font-size: var(--font-size-sm);
  text-align: center;
}
.export-record-list__empty p {
  margin: 0;
}
.export-record-list {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin: 0;
  padding: 0;
  list-style: none;
}
.export-record-list__item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
  padding: var(--space-2);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface);
}
.export-record-list__main {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  flex: 1;
}
.export-record-list__row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}
.export-record-list__kind {
  font-size: var(--font-size-sm);
  font-weight: 600;
}
.export-record-list__meta {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 10px;
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
  min-width: 0;
}
.export-record-list__path {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 100%;
}
.export-record-list__actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
  flex: none;
}
</style>
