<script setup lang="ts">
import { computed, onMounted, watch } from "vue";
import { useRoute } from "vue-router";
import { t } from "@/i18n";
import { useModelGatewayStore } from "@/stores/modelGateway";
import YmIcon from "@/components/ui/YmIcon.vue";

const props = defineProps<{ collapsed: boolean }>();
const route = useRoute();
const gateway = useModelGatewayStore();

// 与模型页共用同一份 flashserver 预载数据，避免两套口径。
function sync(): void {
  void gateway.refresh().catch(() => {
    /* 侧边栏不展示错误，保留上一次结果 */
  });
}
onMounted(sync);
watch(() => route.fullPath, sync);

const slots = computed(() => gateway.view.value?.slots ?? []);
const ready = computed(() => slots.value.filter((slot) => slot.preload === "preloaded").length);
const total = computed(() => slots.value.length);
const loaded = computed(() => gateway.view.value !== null);

const label = computed(() => {
  if (!loaded.value) return t("sidebar.models.loading");
  if (total.value === 0) return t("sidebar.models.unconfigured");
  return t("sidebar.models.ready", { ready: ready.value, total: total.value });
});

const compact = computed(() => {
  if (!loaded.value || total.value === 0) return "—";
  return `${ready.value}/${total.value}`;
});

const tone = computed(() => {
  if (!loaded.value || total.value === 0) return "neutral";
  if (ready.value === total.value) return "success";
  return ready.value > 0 ? "warning" : "neutral";
});
</script>

<template>
  <RouterLink
    to="/settings/models"
    class="sidebar-models"
    :class="{ 'sidebar-models--collapsed': props.collapsed }"
    data-testid="sidebar-model-summary"
    :aria-label="label"
    :title="label"
  >
    <YmIcon class="sidebar-models__icon" name="cpu" :size="15" />
    <span v-if="!props.collapsed" class="sidebar-models__label">{{ label }}</span>
    <span v-else class="sidebar-models__compact">{{ compact }}</span>
    <span class="sidebar-models__dot" :class="`is-${tone}`" aria-hidden="true"></span>
  </RouterLink>
</template>

<style scoped>
.sidebar-models {
  display: flex;
  align-items: center;
  gap: 8px;
  flex: none;
  margin-top: 8px;
  padding: 10px 12px 12px;
  border-top: 1px solid var(--color-border);
  color: var(--color-text-muted);
  font-size: var(--font-size-xs);
  font-weight: 500;
  text-decoration: none;
  transition:
    background var(--motion-duration-snap) var(--motion-ease-snap),
    color var(--motion-duration-snap) var(--motion-ease-snap);
}
.sidebar-models:hover,
.sidebar-models:focus-visible {
  background: var(--color-surface-2);
  color: var(--color-text);
  text-decoration: none;
}
.sidebar-models__icon {
  flex: none;
  color: var(--color-text-faint);
}
.sidebar-models__label {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  flex: 1;
}
.sidebar-models__compact {
  margin-left: auto;
  font-variant-numeric: tabular-nums;
}
.sidebar-models__dot {
  width: 6px;
  height: 6px;
  flex: none;
  border-radius: 50%;
  background: var(--color-text-faint);
}
.sidebar-models__dot.is-success {
  background: var(--color-success);
}
.sidebar-models__dot.is-warning {
  background: var(--color-warning);
}
.sidebar-models--collapsed {
  justify-content: center;
  gap: 4px;
  padding: 9px 0 10px;
  font-size: var(--font-size-2xs);
}
.sidebar-models--collapsed .sidebar-models__compact {
  margin-left: 0;
}
@media (prefers-reduced-motion: reduce) {
  .sidebar-models {
    transition: none;
  }
}
</style>
