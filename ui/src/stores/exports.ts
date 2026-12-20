// 导出中心 store：跨项目、跨路由的导出任务视图。
// 后端 GET /api/v1/exports 不带 project_id 即返回工作区全部导出；
// 这里只做低频轮询 + 焦点刷新，不推进业务游标。
import { defineStore } from "pinia";
import { computed, ref } from "vue";
import { api } from "@/api";
import type { ExportRecord } from "@/domain/types";

const ACTIVE: readonly ExportRecord["status"][] = ["QUEUED", "RUNNING", "WAITING_RESOURCE"];

export const useExportsStore = defineStore("exports", () => {
  const items = ref<ExportRecord[]>([]);
  const loading = ref(false);
  const error = ref(false);
  let inFlight = false;
  let pending = false;

  const activeCount = computed(() => items.value.filter((r) => ACTIVE.includes(r.status)).length);
  const failedCount = computed(
    () => items.value.filter((r) => r.status === "FAILED" || r.status === "INTERRUPTED").length,
  );
  const attentionCount = computed(() => activeCount.value + failedCount.value);

  function handleEvent(_event: unknown): void {
    void refresh();
  }

  async function refresh(): Promise<void> {
    if (inFlight) {
      pending = true;
      return;
    }
    inFlight = true;
    loading.value = true;
    try {
      items.value = await api.listExports("");
      error.value = false;
    } catch {
      error.value = true;
    } finally {
      inFlight = false;
      loading.value = false;
      if (pending) {
        pending = false;
        void refresh();
      }
    }
  }

  return { items, loading, error, activeCount, failedCount, attentionCount, refresh, handleEvent };
});
