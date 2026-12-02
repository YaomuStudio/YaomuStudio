<script setup lang="ts">
import { useId } from "vue";

export interface SegmentOption {
  value: string;
  label: string;
}

const props = defineProps<{
  modelValue: string;
  options: SegmentOption[];
  ariaLabel?: string;
}>();
const emit = defineEmits<{ (e: "update:modelValue", v: string): void }>();

const baseId = useId();
const itemId = (value: string): string => `${baseId}-item-${value}`;

function focusItem(value: string): void {
  document.getElementById(itemId(value))?.focus();
}

function onKeydown(event: KeyboardEvent): void {
  const index = props.options.findIndex((o) => o.value === props.modelValue);
  if (index < 0) return;
  let next: number | undefined;
  switch (event.key) {
    case "ArrowRight":
    case "ArrowDown":
      next = (index + 1) % props.options.length;
      break;
    case "ArrowLeft":
    case "ArrowUp":
      next = (index - 1 + props.options.length) % props.options.length;
      break;
    case "Home":
      next = 0;
      break;
    case "End":
      next = props.options.length - 1;
      break;
    default:
      return;
  }
  event.preventDefault();
  const target = props.options[next];
  emit("update:modelValue", target.value);
  focusItem(target.value);
}
</script>

<template>
  <div class="ym-segmented" role="radiogroup" :aria-label="ariaLabel" @keydown="onKeydown">
    <button
      v-for="o in options"
      :key="o.value"
      :id="itemId(o.value)"
      type="button"
      class="ym-segmented__item"
      :class="{ 'is-active': modelValue === o.value }"
      role="radio"
      :aria-checked="modelValue === o.value"
      :tabindex="modelValue === o.value ? 0 : -1"
      @click="emit('update:modelValue', o.value)"
    >
      {{ o.label }}
    </button>
  </div>
</template>

<style scoped>
.ym-segmented {
  display: inline-flex;
  padding: 2px;
  gap: 2px;
  background: var(--color-surface-2);
  border-radius: var(--radius-md);
}
.ym-segmented__item {
  padding: 4px 12px;
  font-size: var(--font-size-sm);
  color: var(--color-text-muted);
  border-radius: var(--radius-sm);
  white-space: nowrap;
  transform-origin: center;
  transition:
    background var(--motion-duration-snap) var(--motion-ease-snap),
    color var(--motion-duration-snap) var(--motion-ease-snap),
    box-shadow var(--motion-duration-snap) var(--motion-ease-snap),
    transform var(--motion-duration-fast) var(--motion-ease-snap);
}
.ym-segmented__item:active {
  transform: scale(0.97);
}
.ym-segmented__item.is-active {
  background: var(--color-surface);
  color: var(--color-text);
  box-shadow: var(--shadow-sm);
  font-weight: 500;
}
</style>
