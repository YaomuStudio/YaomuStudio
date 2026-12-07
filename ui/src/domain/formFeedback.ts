import { nextTick } from "vue";

/**
 * 创建被必填校验拦截时调用：把第一个错误字段滚到可视区并聚焦，
 * 避免用户以为「点创建没反应」（错误通常渲染在页面顶部而被滚出视野）。
 */
export async function revealFirstFieldError(): Promise<void> {
  await nextTick();
  const alert = document.querySelector<HTMLElement>(".ym-field__error");
  if (!alert) return;
  alert.scrollIntoView({ block: "center", behavior: "smooth" });
  const field = alert
    .closest(".ym-field")
    ?.querySelector<HTMLElement>("input, textarea, select, [contenteditable='true']");
  field?.focus({ preventScroll: true });
}
