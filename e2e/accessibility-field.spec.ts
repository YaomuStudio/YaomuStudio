import { expect, test } from "@playwright/test";
import { seedOnboardedSettings } from "./support";

test.beforeEach(async ({ page }) => {
  await seedOnboardedSettings(page);
});

test("associates text inputs inside YmField with their labels", async ({ page }) => {
  await page.goto("/#/tools/translate");

  const inputs = page.locator(".ym-field input.ym-input");
  await expect(inputs.first()).toBeVisible();

  const count = await inputs.count();
  expect(count).toBeGreaterThan(0);
  for (let index = 0; index < count; index += 1) {
    const input = inputs.nth(index);
    const id = await input.getAttribute("id");
    expect(id).toBeTruthy();
    const label = page.locator(`.ym-field__label[for="${id}"]`);
    await expect(label).toHaveCount(1);
  }
});
