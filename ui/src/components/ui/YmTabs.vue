<script setup lang="ts">
import { useId } from "vue";

export interface Tab {
  value: string;
  label: string;
}

const props = defineProps<{
  modelValue: string;
  tabs: Tab[];
  ariaLabel?: string;
  /** 稳定前缀，用于生成 tab/panel 的 id（跨挂载确定，便于消费方写 tabpanel）。 */
  idPrefix?: string;
}>();
const emit = defineEmits<{ (e: "update:modelValue", v: string): void }>();

const baseId = props.idPrefix ?? useId();
const tabId = (value: string): string => `${baseId}-tab-${value}`;
const panelId = (value: string): string => `${baseId}-panel-${value}`;

function focusTab(value: string): void {
  document.getElementById(tabId(value))?.focus();
}

function onKeydown(event: KeyboardEvent): void {
  const index = props.tabs.findIndex((t) => t.value === props.modelValue);
  if (index < 0) return;
  let next: number | undefined;
  switch (event.key) {
    case "ArrowRight":
    case "ArrowDown":
      next = (index + 1) % props.tabs.length;
      break;
    case "ArrowLeft":
    case "ArrowUp":
      next = (index - 1 + props.tabs.length) % props.tabs.length;
      break;
    case "Home":
      next = 0;
      break;
    case "End":
      next = props.tabs.length - 1;
      break;
    default:
      return;
  }
  event.preventDefault();
  const target = props.tabs[next];
  emit("update:modelValue", target.value);
  focusTab(target.value);
}
</script>

<template>
  <div class="ym-tabs" role="tablist" :aria-label="ariaLabel" @keydown="onKeydown">
    <button
      v-for="t in tabs"
      :key="t.value"
      :id="tabId(t.value)"
      type="button"
      role="tab"
      class="ym-tabs__item"
      :class="{ 'is-active': modelValue === t.value }"
      :aria-selected="modelValue === t.value"
      :aria-controls="panelId(t.value)"
      :tabindex="modelValue === t.value ? 0 : -1"
      @click="emit('update:modelValue', t.value)"
    >
      {{ t.label }}
    </button>
  </div>
</template>

<style scoped>
.ym-tabs {
  display: inline-flex;
  gap: var(--space-1);
  border-bottom: 1px solid var(--color-border);
}
.ym-tabs__item {
  padding: var(--space-2) var(--space-3);
  font-size: var(--font-size-md);
  color: var(--color-text-muted);
  border-bottom: 2px solid transparent;
  margin-bottom: -1px;
  white-space: nowrap;
  transition:
    color var(--motion-duration-snap) var(--motion-ease-snap),
    border-color var(--motion-duration-snap) var(--motion-ease-snap);
}
.ym-tabs__item.is-active {
  color: var(--color-text);
  border-bottom-color: var(--color-primary);
  font-weight: 500;
}
</style>
