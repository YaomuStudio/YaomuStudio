// 新建页提交/结果导航：主按钮始终代表「创建当前表单」，查看最近结果放在次级动作。
import { computed } from "vue";
import { useRouter } from "vue-router";
import { t } from "@/i18n";

export function useCreationFlow(options: {
  /** 已创建的 Run 或项目；为空表示当前还没有可查看的结果 */
  projectId: () => string | undefined;
  busy: () => boolean;
  create: () => void;
}) {
  const router = useRouter();
  /** 最近一次提交的项目入口，可在运行中或完成后随时查看。 */
  const hasProject = computed(() => Boolean(options.projectId()));

  const primaryLabel = computed(() =>
    options.busy() ? t("creation.footer.running") : t("common.create"),
  );

  async function openProject(): Promise<void> {
    const id = options.projectId();
    if (!id) return;
    await router.push(`/projects/${id}`);
  }

  function onPrimary(): void {
    if (options.busy()) return;
    options.create();
  }

  return { hasProject, primaryLabel, onPrimary, openProject };
}
