<script setup lang="ts">
import { computed } from "vue";
import { t, formatPercent } from "@/i18n";
import type { NodeStatus, PipelineNodeKey, PipelineNodeState, WorkflowRun } from "@/domain/types";
import { nodeStatusLabelKey, nodeStatusTone, runStatusLabelKey, runStatusTone } from "@/domain/status";
import YmBadge from "@/components/ui/YmBadge.vue";
import YmProgress from "@/components/ui/YmProgress.vue";

const props = defineProps<{
  nodes: PipelineNodeState[];
  run?: WorkflowRun | null;
  currentKey?: PipelineNodeKey | null;
}>();

const emit = defineEmits<{ (e: "select", key: PipelineNodeKey): void }>();

const NODE_LABEL_KEYS: Record<PipelineNodeKey, string> = {
  "01_import": "pipeline.node.01_import",
  "02_analyze": "pipeline.node.02_analyze",
  "03_separate": "pipeline.node.03_separate",
  "04_extract": "pipeline.node.04_extract",
  "05_erase": "pipeline.node.05_erase",
  "06_translate": "pipeline.node.06_translate",
  "07_clone": "pipeline.node.07_clone",
  "08_mix": "pipeline.node.08_mix",
};

const runLabel = computed(() => (props.run ? t(runStatusLabelKey(props.run.status)) : ""));
const runTone = computed(() => (props.run ? runStatusTone(props.run.status) : "neutral"));
const overallPct = computed(() =>
  props.nodes.length
    ? Math.round(props.nodes.reduce((sum, node) => sum + node.progress, 0) / props.nodes.length)
    : 0,
);

function statusLabel(status: NodeStatus): string {
  return t(nodeStatusLabelKey(status));
}

function select(key: PipelineNodeKey): void {
  emit("select", key);
}
</script>

<template>
  <section class="pipeline-run" data-testid="pipeline-phase">
    <header class="pipeline-run__head">
      <div class="pipeline-run__title">
        <span class="pipeline-run__name truncate">
          {{ run?.name || t("pipeline.noRun") }}
        </span>
        <span class="pipeline-run__pct mono" dir="ltr">{{ formatPercent(overallPct) }}</span>
      </div>
      <YmBadge :tone="runTone">{{ runLabel || t("pipeline.noRun") }}</YmBadge>
    </header>

    <YmProgress :value="overallPct" :tone="runTone" :aria-label="t('pipeline.pipelineTitle')" />

    <ul v-if="nodes.length" class="pipeline-run__nodes">
      <li v-for="node in nodes" :key="node.key">
        <button
          type="button"
          class="pipeline-run__row"
          :class="{ 'is-current': currentKey === node.key }"
          @click="select(node.key)"
        >
          <span class="pipeline-run__node-name">{{ t(NODE_LABEL_KEYS[node.key]) }}</span>
          <YmBadge :tone="nodeStatusTone(node.status)">{{ statusLabel(node.status) }}</YmBadge>
          <span class="pipeline-run__node-pct mono" dir="ltr">{{ node.progress }}%</span>
        </button>
      </li>
    </ul>
    <p v-else class="pipeline-run__empty">{{ t("pipeline.noRun") }}</p>
  </section>
</template>

<style scoped>
.pipeline-run {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
  background: var(--color-surface);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-lg);
}
.pipeline-run__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
}
.pipeline-run__title {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  min-width: 0;
}
.pipeline-run__name {
  min-width: 0;
  font-size: var(--font-size-md);
  font-weight: 600;
  color: var(--color-text);
}
.pipeline-run__pct {
  flex: none;
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  font-variant-numeric: tabular-nums;
}
.pipeline-run__nodes {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 0;
  list-style: none;
}
.pipeline-run__row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto 48px;
  align-items: center;
  gap: var(--space-2);
  width: 100%;
  padding: 7px 8px;
  border: 1px solid transparent;
  border-radius: var(--radius-sm);
  background: transparent;
  color: var(--color-text);
  text-align: start;
  cursor: pointer;
}
.pipeline-run__row:hover {
  background: var(--color-surface-2);
}
.pipeline-run__row.is-current {
  border-color: var(--color-primary);
  background: color-mix(in srgb, var(--color-primary) 5%, var(--color-surface));
}
.pipeline-run__row:focus-visible {
  box-shadow: var(--focus-ring);
}
.pipeline-run__node-name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--font-size-sm);
}
.pipeline-run__node-pct {
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
  text-align: end;
  font-variant-numeric: tabular-nums;
}
.pipeline-run__empty {
  margin: 0;
  color: var(--color-text-muted);
  font-size: var(--font-size-sm);
}
</style>
