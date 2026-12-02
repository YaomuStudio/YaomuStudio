import { expect, test } from "@playwright/test";
import { seedOnboardedSettings } from "./support";

test.beforeEach(async ({ page }) => {
  await seedOnboardedSettings(page);
});

test("cleans the selected storage category", async ({ page }) => {
  await page.addInitScript(() => {
    const scope = window as Window & { __yaomuMock?: Record<string, unknown> };
    scope.__yaomuMock = { ...(scope.__yaomuMock ?? {}) };
  });
  await page.goto("/#/settings/storage");

  const modelsRow = page.locator(".usage__row").filter({ hasText: "Model packages" });
  await modelsRow.getByRole("button", { name: "Clean" }).click();

  const dialog = page.getByRole("dialog", { name: "Clean Model packages" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: "Clean" }).click();

  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (
            window as Window & { __yaomuMock?: { lastCleanupCategory?: string } }
          ).__yaomuMock?.lastCleanupCategory,
      ),
    )
    .toBe("models");
});
