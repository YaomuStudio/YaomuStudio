import { expect, test } from "@playwright/test";
import { seedOnboardedSettings } from "./support";

test.beforeEach(async ({ page }) => {
  await seedOnboardedSettings(page);
});

test("shows a global export center with cross-project records and status", async ({ page }) => {
  await page.addInitScript(() => {
    const scope = window as Window & { __yaomuMock?: Record<string, unknown> };
    scope.__yaomuMock = {
      ...(scope.__yaomuMock ?? {}),
      seedExports: [
        {
          id: "exp-1",
          projectId: "proj-demo",
          kind: "subtitle",
          format: "srt",
          status: "SUCCEEDED",
          outputPath: "/tmp/demo.srt",
          createdAt: "2026-01-01T00:00:00Z",
        },
        {
          id: "exp-2",
          projectId: "proj-demo",
          kind: "video",
          format: "mp4_h264",
          status: "FAILED",
          createdAt: "2026-01-02T00:00:00Z",
        },
      ],
    };
  });

  await page.goto("/#/");

  const trigger = page.getByTestId("export-center-trigger");
  await expect(trigger).toBeVisible();
  await expect(trigger.locator(".export-center__badge")).toHaveText("1");

  await trigger.click();
  const panel = page.locator(".export-center__panel");
  await expect(panel).toBeVisible();
  await expect(panel).toContainText("Subtitle · srt");
  await expect(panel).toContainText("Video · mp4_h264");
  await expect(panel).toContainText("星际译制");

  await panel.getByRole("button", { name: "Open project" }).first().click();
  await expect(page).toHaveURL(/#\/projects\/proj-demo/);
});

test("keeps a global export entry under settings for all project types", async ({ page }) => {
  await page.addInitScript(() => {
    const scope = window as Window & { __yaomuMock?: Record<string, unknown> };
    scope.__yaomuMock = {
      ...(scope.__yaomuMock ?? {}),
      seedExports: [
        {
          id: "exp-settings-1",
          projectId: "proj-demo",
          kind: "subtitle",
          format: "srt",
          status: "SUCCEEDED",
          outputPath: "/tmp/demo.srt",
          createdAt: "2026-01-01T00:00:00Z",
        },
      ],
    };
  });

  await page.goto("/#/settings/general");
  await page.getByRole("link", { name: "Export", exact: true }).click();
  await expect(page).toHaveURL(/#\/settings\/exports$/);
  await expect(page.getByRole("heading", { level: 1, name: "Export" })).toBeVisible();
  await expect(page.locator(".export-record-list__item")).toContainText("Subtitle · srt");
  await expect(page.locator(".export-record-list__item")).toContainText("/tmp/demo.srt");
});
