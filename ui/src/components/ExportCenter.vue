<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from "vue";
import { t } from "@/i18n";
import YmButton from "@/components/ui/YmButton.vue";
import YmIcon from "@/components/ui/YmIcon.vue";
import ExportRecordList from "@/components/ExportRecordList.vue";
import { useExportsStore } from "@/stores/exports";
import { useProjectsStore } from "@/stores/projects";

const store = useExportsStore();
const projects = useProjectsStore();

const open = ref(false);
const root = ref<HTMLElement | null>(null);

let timer: number | undefined;

async function load(): Promise<void> {
  await store.refresh();
  if (projects.items.length === 0) await projects.load().catch(() => undefined);
}

function onFocus(): void {
  void load();
}

function toggle(): void {
  open.value = !open.value;
  if (open.value) void load();
}

function closeOnOutside(event: MouseEvent): void {
  if (root.value && !root.value.contains(event.target as Node)) open.value = false;
}

onMounted(() => {
  document.addEventListener("mousedown", closeOnOutside);
  window.addEventListener("focus", onFocus);
  void load();
  timer = window.setInterval(() => void load(), 15_000);
});
onBeforeUnmount(() => {
  document.removeEventListener("mousedown", closeOnOutside);
  window.removeEventListener("focus", onFocus);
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
      <div class="export-center__body">
        <ExportRecordList
          :records="store.items"
          :loading="store.loading"
          :error="store.error"
        />
      </div>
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
.export-center__body {
  max-height: 360px;
  margin-top: 10px;
  overflow: auto;
}
</style>
