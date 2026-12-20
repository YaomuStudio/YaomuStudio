import { expect, test } from "@playwright/test";
import {
  seedMockControl,
  seedOnboardedSettings,
  seedReviewScenario,
} from "./support";

test.beforeEach(async ({ page }) => {
  await seedOnboardedSettings(page);
});

// 使用 mock 预置的 proj-demo：06 翻译处于等待复核，Pipeline 直接进入第 3 步。
test("confirms delivery review and queues an export record", async ({ page }) => {
  await page.goto("/#/pipeline?project=proj-demo");
  await expect(page.getByRole("heading", { level: 1, name: "Full Pipeline" })).toBeVisible();

  await expect(page.getByRole("heading", { name: "Delivery review" })).toBeVisible();

  // A/B 收敛为“原声 / 最终混音”；没有后端依据的 dubbed/mixed 选项不出现。
  await expect(page.getByRole("radio", { name: "Original audio", exact: true })).toBeVisible();
  await expect(page.getByRole("radio", { name: "Final mix", exact: true })).toBeVisible();
  await expect(page.getByRole("radio", { name: "Dubbed audio", exact: true })).toHaveCount(0);
  await expect(page.getByText(/No final mix preview yet/)).toBeVisible();

  // 无交付放行时导出被阻断；勾选确认会绑定 Core 门槛摘要并放行。
  const exportButton = page.getByRole("button", { name: "Start export" });
  await expect(exportButton).toBeDisabled();
  await expect(page.getByText("Confirm delivery review before exporting")).toBeVisible();

  await page
    .getByText("I confirm the translation, voice selection and subtitle style", { exact: true })
    .click();
  // 另一条 current 交付门槛仍需逐条放行；全部放行后才恢复总体确认。
  await page
    .locator('[data-testid="review-gate"][data-source-kind="delivery_revision"]')
    .getByRole("button", { name: "Approve" })
    .click();
  await expect(exportButton).toBeEnabled();
  await exportButton.click();

  await expect(page.getByRole("status").filter({ hasText: "Export queued" })).toBeVisible();
  const record = page.locator(".export__record");
  await expect(record.getByText("Latest export")).toBeVisible();
  await expect(record.getByText("Queued", { exact: true })).toBeVisible();
  await expect(record.locator(".export__record-id")).toHaveText(/^exp-/);
});

test("keeps correction and delivery export hidden while the run is still producing", async ({
  page,
}) => {
  await seedReviewScenario(page, { runStatus: "RUNNING" });
  await page.goto("/#/pipeline?project=proj-demo");
  await expect(page.getByRole("heading", { level: 1, name: "Full Pipeline" })).toBeVisible();
  await expect(page.getByTestId("pipeline-summary")).toBeVisible();

  // 制作中只应看到真实状态与节点进度，不能提前出现“校正已保存”、校正、交付审核或导出。
  await expect(page.getByText("All corrections saved", { exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Edit configuration" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Subtitle correction" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Delivery & export" })).toHaveCount(0);
  await expect(page.getByTestId("pipeline-summary-actions")).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "Delivery review" })).toHaveCount(0);
  await expect(page.locator(".export")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Start export" })).toHaveCount(0);
});

test("completed runs expose only valid correction and delivery actions", async ({ page }) => {
  await page.goto("/#/pipeline?project=proj-demo");
  await expect(page.getByRole("heading", { level: 1, name: "Full Pipeline" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Delivery review" })).toBeVisible();
  await expect(page.getByTestId("pipeline-summary")).toBeVisible();
  await expect(page.getByText("All corrections saved", { exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Edit configuration" })).toHaveCount(0);
  await expect(page.getByTestId("pipeline-open-correction")).toBeVisible();
  await expect(page.getByTestId("pipeline-open-delivery")).toBeVisible();
  await expect(page.locator(".export")).toBeVisible();
});

test("exports audio as MP3 when the selected format is MP3", async ({ page }) => {
  await seedMockControl(page);
  await page.goto("/#/pipeline?project=proj-demo");
  await expect(page.getByRole("heading", { name: "Delivery review" })).toBeVisible();
  await page.getByRole("radio", { name: "Audio track", exact: true }).click();
  await page.getByRole("radio", { name: "MP3", exact: true }).click();
  await page
    .getByText("I confirm the translation, voice selection and subtitle style", { exact: true })
    .click();
  const exportButton = page.getByRole("button", { name: "Start export" });
  await expect(exportButton).toBeEnabled();
  await exportButton.click();
  await expect(page.getByRole("status").filter({ hasText: "Export queued" })).toBeVisible();
  const sent = await page.evaluate(() => {
    const scope = window as Window & {
      __yaomuMock?: { lastExportInput?: { kind?: string; format?: string } };
    };
    return scope.__yaomuMock?.lastExportInput;
  });
  expect(sent?.kind).toBe("audio");
  expect(sent?.format).toBe("mp3");
});

test("exports bilingual subtitles and sends the flag to Core", async ({ page }) => {
  await seedMockControl(page);
  await page.goto("/#/pipeline?project=proj-demo");
  const exportPanel = page.locator(".export");

  // 配置区的双语生成选项常驻；导出面板自身的双语选项只在字幕导出时出现。
  await expect(exportPanel.getByText("Bilingual subtitles", { exact: true })).toHaveCount(0);

  await page.getByRole("radio", { name: "Subtitles", exact: true }).click();
  const bilingual = page.getByText("Include original + translation lines", { exact: true });
  await expect(bilingual).toBeVisible();
  await bilingual.click();

  await page
    .getByText("I confirm the translation, voice selection and subtitle style", { exact: true })
    .click();
  // 字幕导出优先放行当前 revision；final mix 的当前 pending 仍需单独放行。
  await page
    .locator('[data-testid="review-gate"][data-source-kind="delivery_mix"]')
    .getByRole("button", { name: "Approve" })
    .click();
  const exportButton = page.getByRole("button", { name: "Start export" });
  await expect(exportButton).toBeEnabled();
  await exportButton.click();
  await expect(page.getByRole("status").filter({ hasText: "Export queued" })).toBeVisible();

  const sent = await page.evaluate(() => {
    const scope = window as Window & {
      __yaomuMock?: { lastExportInput?: { kind?: string; format?: string; bilingual?: boolean } };
    };
    return scope.__yaomuMock?.lastExportInput;
  });
  expect(sent?.kind).toBe("subtitle");
  expect(sent?.format).toBe("srt");
  expect(sent?.bilingual).toBe(true);
});

