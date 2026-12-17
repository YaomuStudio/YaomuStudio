<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch, nextTick } from "vue";
import { t } from "@/i18n";
import { hasDesktopMethod, safeDesktopApi } from "@/api/bridge-access";
import PageHeader from "@/components/layout/PageHeader.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmNotice from "@/components/ui/YmNotice.vue";
import YmSwitch from "@/components/ui/YmSwitch.vue";
import YmTextInput from "@/components/ui/YmTextInput.vue";

const desktopApi = safeDesktopApi();
const hasLogApi = hasDesktopMethod(desktopApi, "getDiagnosticsLog");

const raw = ref("");
const loaded = ref(false);
const error = ref("");
const query = ref("");
const autoRefresh = ref(true);
const hidePolling = ref(true);
const errorsOnly = ref(false);
const updatedAt = ref("");
const previewMode = ref(false);

const pane = ref<HTMLElement | null>(null);
let stick = true;
let timer: number | undefined;

// 轮询 / 心跳：访问日志里过滤轮询 GET 后，仍会出现 gateway ready / resident 之类的
// 就绪日志，默认隐藏，避免刷屏淹没真正的报错。含 error/warn 的行仍保留。
const POLLING_RE =
  /gateway ready|resident[ _]|heartbeat|model_preparing|model_starting|"method":"GET"/i;
const ERROR_RE = /"level":"error"|flashcli\.error|\berror\b|\bfail(?:ed|ure)?\b/i;
const WARN_RE = /"level":"warn"|\bwarn(?:ing)?\b/i;

const SAMPLE = [
  "===== Desktop log (tail) =====",
  "[yaomu] app ready (build beta.20)",
  "[flashcli] request POST /v1/chat/completions model=Tencent-Hunyuan/Hy-MT2-7B",
  "[flashcli] response 200 content_type=application/json bytes=1047 duration_ms=612",
  "===== Core log (tail) =====",
  '{"level":"info","event":"node.translate","slot":"translate","msg":"batch 2/5"}',
  '{"level":"info","event":"gateway.ready","model":"zibojia/minimax-remover"}',
  '{"level":"warn","event":"flashcli.error","slot":"separation","msg":"model_not_found"}',
  '{"level":"error","event":"task.failed","msg":"caption separation failed"}',
  '{"level":"info","event":"core.ready","msg":"server listening"}',
].join("\n");

function classify(line: string): "section" | "error" | "warn" | "" {
  if (/^\s*=====\s/.test(line)) return "section";
  if (ERROR_RE.test(line)) return "error";
  if (WARN_RE.test(line)) return "warn";
  return "";
}

const filtered = computed(() => {
  const q = query.value.trim().toLowerCase();
  return raw.value.split("\n").filter((line) => {
    if (!line.trim()) return false;
    if (hidePolling.value && POLLING_RE.test(line) && !ERROR_RE.test(line) && !WARN_RE.test(line))
      return false;
    if (errorsOnly.value && !ERROR_RE.test(line) && !WARN_RE.test(line)) return false;
    if (q && !line.toLowerCase().includes(q)) return false;
    return true;
  });
});

async function load(): Promise<void> {
  if (!hasLogApi || !desktopApi?.getDiagnosticsLog) return;
  try {
    raw.value = await desktopApi.getDiagnosticsLog();
    updatedAt.value = new Date().toLocaleTimeString();
    error.value = "";
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err);
  } finally {
    loaded.value = true;
  }
}

function onScroll(): void {
  const el = pane.value;
  if (!el) return;
  stick = el.scrollHeight - el.scrollTop - el.clientHeight < 32;
}

watch(
  filtered,
  async () => {
    if (!stick) return;
    await nextTick();
    const el = pane.value;
    if (el) el.scrollTop = el.scrollHeight;
  },
  { flush: "post" },
);

async function copyLogs(): Promise<void> {
  const text = filtered.value.join("\n");
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    // 剪贴板不可用时静默降级，不影响浏览。
  }
}

async function saveLogs(): Promise<void> {
  if (!desktopApi?.saveTextFile) return;
  await desktopApi.saveTextFile({
    suggestedName: "yaomu-logs.txt",
    text: filtered.value.join("\n"),
    title: t("settings.nav.logs"),
    filters: [{ name: "Log", extensions: ["txt", "log"] }],
  });
}

function openWindow(): void {
  void desktopApi?.openLogWindow?.();
}

onMounted(() => {
  if (!hasLogApi) {
    // 浏览器 / 无桌面桥（如开发预览）时展示样例，仅用于呈现样式。
    if (import.meta.env.DEV) {
      raw.value = SAMPLE;
      previewMode.value = true;
      updatedAt.value = new Date().toLocaleTimeString();
      loaded.value = true;
    }
    return;
  }
  void load();
  timer = window.setInterval(() => {
    if (autoRefresh.value && !document.hidden) void load();
  }, 2000);
});

onBeforeUnmount(() => {
  if (timer) window.clearInterval(timer);
});
</script>

<template>
  <div class="page">
    <PageHeader
      :title="t('settings.nav.logs')"
      :description="t('settings.logs.desc')"
      icon="list"
    >
      <template v-if="hasLogApi" #actions>
        <YmButton variant="secondary" size="sm" icon="external" @click="openWindow">
          {{ t("settings.logs.openWindow") }}
        </YmButton>
      </template>
    </PageHeader>

    <YmNotice v-if="!hasLogApi && !previewMode" tone="warning">
      {{ t("settings.logs.unavailable") }}
    </YmNotice>
    <YmNotice v-if="error" tone="error">{{ error }}</YmNotice>

    <section class="logs">
      <div class="logs__toolbar">
        <YmTextInput
          v-model="query"
          class="logs__search"
          :placeholder="t('common.search')"
        />
        <div class="logs__toggles">
          <YmSwitch v-model="autoRefresh" :label="t('settings.logs.autoRefresh')" />
          <YmSwitch v-model="hidePolling" :label="t('settings.logs.hidePolling')" />
          <YmSwitch v-model="errorsOnly" :label="t('settings.logs.errorsOnly')" />
        </div>
        <div class="logs__actions">
          <YmButton size="sm" variant="ghost" icon="refresh" @click="load">
            {{ t("common.refresh") }}
          </YmButton>
          <YmButton size="sm" variant="ghost" @click="copyLogs">
            {{ t("settings.logs.copy") }}
          </YmButton>
          <YmButton size="sm" variant="secondary" @click="saveLogs">
            {{ t("common.export") }}
          </YmButton>
        </div>
      </div>

      <div class="logs__meta">
        <span v-if="updatedAt" class="logs__stamp">
          {{ t("settings.logs.updatedAt", { time: updatedAt }) }}
        </span>
        <span v-if="previewMode" class="logs__preview">{{ t("settings.logs.preview") }}</span>
        <span class="logs__count">{{ filtered.length }}</span>
      </div>

      <div ref="pane" class="logs__pane" data-testid="logs-pane" @scroll="onScroll">
        <div
          v-for="(line, i) in filtered"
          :key="i"
          class="logs__line"
          :class="`is-${classify(line) || 'plain'}`"
        >{{ line }}</div>
        <div v-if="loaded && !filtered.length" class="logs__empty">
          {{ t("settings.logs.empty") }}
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  max-width: 1240px;
}
.logs {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border: 1px solid var(--color-border);
  border-radius: 12px;
  background: var(--color-surface);
  box-shadow: var(--shadow-sm);
}
.logs__toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px 16px;
  padding: 12px 14px;
  border-block-end: 1px solid var(--color-border);
  background: var(--color-surface-2);
}
.logs__search {
  flex: 1 1 220px;
  min-width: 180px;
}
.logs__toggles {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 18px;
}
.logs__actions {
  display: flex;
  gap: 8px;
  margin-inline-start: auto;
}
.logs__meta {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 6px 16px;
  border-block-end: 1px solid var(--color-border);
  color: var(--color-text-faint);
  font-size: var(--font-size-xs);
}
.logs__preview {
  padding: 1px 8px;
  border-radius: var(--radius-pill);
  background: var(--color-primary-soft);
  color: var(--color-primary-ink);
  font-weight: 600;
}
.logs__count {
  margin-inline-start: auto;
  font-variant-numeric: tabular-nums;
}
.logs__pane {
  direction: ltr;
  margin: 0;
  padding: 12px 0;
  min-height: 420px;
  max-height: calc(100vh - 320px);
  overflow: auto;
  background: var(--color-surface);
  font: 12px/1.65 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
}
.logs__line {
  padding: 0 18px;
  color: var(--color-text-muted);
  white-space: pre-wrap;
  word-break: break-word;
}
.logs__line:hover {
  background: var(--color-surface-2);
}
.logs__line.is-section {
  margin-block: 6px 2px;
  color: var(--color-primary);
  font-weight: 600;
}
.logs__line.is-warn {
  color: var(--color-warning, #d8a23a);
}
.logs__line.is-error {
  color: var(--color-danger, #e5484d);
  background: color-mix(in srgb, var(--color-danger, #e5484d) 8%, transparent);
}
.logs__empty {
  padding: 28px 18px;
  color: var(--color-text-faint);
  text-align: center;
}
</style>
