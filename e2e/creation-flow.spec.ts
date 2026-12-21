import { expect, test } from "@playwright/test";
import { SAMPLE_MEDIA, seedOnboardedSettings } from "./support";

test("creation page resets form after success and keeps next upload", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/tools/separate");
  await page.getByPlaceholder("Project name").fill("E2E continuous create");
  await page.locator('input[type="file"]').setInputFiles(SAMPLE_MEDIA);
  await page.getByRole("button", { name: "Create" }).click();

  // 创建后保持当前页面：右侧进度/结果面板不能一闪而过或自动跳转。
  await expect(page.locator(".results-stack")).toBeVisible();
  await expect(
    page.locator(".results-stack").getByText("E2E continuous create").first(),
  ).toBeVisible({ timeout: 20_000 });
  await expect(page).toHaveURL(/#\/tools\/separate$/);

  // 提交成功后自动清空左侧表单，底部只保留查看入口；空表单时主按钮禁用直到再次填完整。
  await expect(page.getByPlaceholder("Project name")).toHaveValue("");
  await expect(page.locator(".ym-file-row")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "View details" })).toHaveCount(1);
  await expect(page.getByRole("button", { name: "Create another" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeDisabled();

  // 用户直接上传下一份素材并点击 Create：新内容不会被清空，且应直接建出第二个项目。
  await page.getByPlaceholder("Project name").fill("E2E second create");
  await page.locator('input[type="file"]').setInputFiles(SAMPLE_MEDIA);
  await expect(page.locator(".ym-file-row")).toHaveCount(1);
  await expect(page.getByPlaceholder("Project name")).toHaveValue("E2E second create");
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeEnabled();
  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect(
    page.locator(".results-stack").getByText("E2E second create").first(),
  ).toBeVisible({ timeout: 20_000 });
  await expect(page.getByPlaceholder("Project name")).toHaveValue("");

  // 两个创建出的项目都确实进入项目页。
  await page.goto("/#/projects");
  await expect(
    page.locator("article.recent-card").filter({ hasText: "E2E continuous create" }),
  ).toBeVisible();
  await expect(
    page.locator("article.recent-card").filter({ hasText: "E2E second create" }),
  ).toBeVisible();
});

test("creation page releases form after submission while run continues", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.addInitScript(() => {
    const scope = window as unknown as { __yaomuMock?: Record<string, unknown> };
    (scope.__yaomuMock ??= {}).toolRunDelayMs = 5_000;
  });
  await page.goto("/#/tools/extract");
  await page.getByPlaceholder("Project name").fill("E2E running create");
  await page.locator('input[type="file"]').setInputFiles(SAMPLE_MEDIA);
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeEnabled();
  await page.getByRole("button", { name: "Create", exact: true }).click();

  // 任务已提交但仍在运行：左侧表单立刻释放，右侧持续显示该任务，底部可查看详情。
  await expect(
    page.locator(".results-stack").getByText("E2E running create").first(),
  ).toBeVisible({ timeout: 10_000 });
  await expect(page.getByPlaceholder("Project name")).toHaveValue("");
  await expect(page.locator(".ym-file-row")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "View details" })).toHaveCount(1);
  await expect(page.getByRole("button", { name: "Create another" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeDisabled();

  // 不等上一任务完成，马上上传并创建下一个项目；上一任务继续在后台执行。
  await page.getByPlaceholder("Project name").fill("E2E next create");
  await page.locator('input[type="file"]').setInputFiles(SAMPLE_MEDIA);
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeEnabled();
  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect(
    page.locator(".results-stack").getByText("E2E next create").first(),
  ).toBeVisible({ timeout: 10_000 });
  await expect(page.getByPlaceholder("Project name")).toHaveValue("");
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeDisabled();
});

test("creation page restores an in-flight run after leaving and returning", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.addInitScript(() => {
    const scope = window as unknown as { __yaomuMock?: Record<string, unknown> };
    (scope.__yaomuMock ??= {}).toolRunDelayMs = 4_000;
  });
  await page.goto("/#/tools/extract");
  await page.getByPlaceholder("Project name").fill("E2E restore in flight");
  await page.locator('input[type="file"]').setInputFiles(SAMPLE_MEDIA);
  await page.getByRole("button", { name: "Create", exact: true }).click();

  // 提交后离开再回来：恢复同一个进行中的 Run 并继续轮询，而不是回到空白结果页。
  await expect(page.getByPlaceholder("Project name")).toHaveValue("");
  await expect(
    page.locator(".results-stack").getByText("E2E restore in flight").first(),
  ).toBeVisible({ timeout: 10_000 });
  await page.evaluate(() => {
    location.hash = "#/";
  });
  await expect(page.getByRole("heading", { level: 1, name: "Workbench" })).toBeVisible();
  await page.evaluate(() => {
    location.hash = "#/tools/extract";
  });
  await expect(page.getByRole("heading", { level: 1, name: "Subtitle extraction" })).toBeVisible();
  await expect(
    page.locator(".results-stack").getByText("E2E restore in flight").first(),
  ).toBeVisible({ timeout: 10_000 });
  await expect(page.getByRole("button", { name: "View details" })).toHaveCount(1);
  await expect(page.getByPlaceholder("Project name")).toHaveValue("");
  // 恢复后仍能拿到终态结果与执行日志。
  await expect(page.getByText("Extracted line one.")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText("ASR 完成，生成 2 条字幕")).toBeVisible();
});

test("project card shows an estimated remaining time while a run is producing", async ({
  page,
}) => {
  await seedOnboardedSettings(page);
  await page.addInitScript(() => {
    const scope = window as unknown as { __yaomuMock?: Record<string, unknown> };
    (scope.__yaomuMock ??= {}).toolRunDelayMs = 60_000;
  });
  await page.goto("/#/tools/erase");
  await page.getByPlaceholder("Project name").fill("E2E ETA erase");
  await page.locator('input[type="file"]').setInputFiles(SAMPLE_MEDIA);
  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect(page.getByPlaceholder("Project name")).toHaveValue("");

  await page.goto("/#/projects");
  const card = page.locator("article.recent-card").filter({ hasText: "E2E ETA erase" });
  await expect(card).toBeVisible();
  const producing = card.locator(".recent-card__producing-text");
  await expect(producing).toBeVisible();
  await expect(producing).toContainText("Producing");
  await expect(producing).toContainText("min left");
  expect(await producing.innerText()).toMatch(/\d+/);
  // 制作中封面只显示 loading + 剩余时间，不提供预览入口，避免和制作遮罩互相遮挡。
  await expect(card.locator(".recent-card__producing-ring")).toBeVisible();
  await expect(card.locator(".recent-card__play")).toHaveCount(0);
});

test("projects page creation entry picks a task type", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/projects");
  await page.getByTestId("project-create").click();
  await expect(page.getByTestId("project-create-types")).toBeVisible();

  await page.getByTestId("project-create-type-separation").click();
  await expect(page).toHaveURL(/#\/tools\/separate$/);
  await expect(page.getByRole("heading", { level: 1, name: "Audio separation" })).toBeVisible();
});

test("project card shows resource waiting instead of running", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.addInitScript(() => {
    const scope = window as unknown as { __yaomuMock?: Record<string, unknown> };
    const control = (scope.__yaomuMock ??= {});
    control.runStatusOverride = "RUNNING";
    control.projectRunStatusFixtures = { "proj-demo": "RUNNING" };
    control.projectWaitingResourceFixtures = { "proj-demo": true };
  });

  await page.goto("/#/projects");
  const card = page
    .locator("article.recent-card")
    .filter({ hasText: "星际译制 · 试播集" });
  // 右上角只有项目四态：等待执行器仍属于「制作中」，具体原因在封面提示里。
  await expect(card.getByText("In production", { exact: true })).toBeVisible();
  await expect(card.getByText("Waiting for resources").first()).toBeVisible();
  await expect(card.getByText("Running", { exact: true })).toHaveCount(0);
});
