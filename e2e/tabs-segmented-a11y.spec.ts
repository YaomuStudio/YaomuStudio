import { expect, test } from "@playwright/test";
import { seedOnboardedSettings } from "./support";

test.beforeEach(async ({ page }) => {
  await seedOnboardedSettings(page);
});

test("renders segmented controls as radio groups with roving focus", async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem(
      "yaomu.settings",
      JSON.stringify({ onboarded: true, locale: "en", theme: "light" }),
    );
  });
  await page.goto("/#/settings/appearance");

  const light = page.getByRole("radio", { name: "Light" });
  const dark = page.getByRole("radio", { name: "Dark" });
  const system = page.getByRole("radio", { name: "System" });

  await expect(light).toHaveAttribute("aria-checked", "true");
  await expect(dark).toHaveAttribute("aria-checked", "false");
  // 只保留一个 Tab 停靠点；未选中项不可聚焦。
  await expect(light).toHaveAttribute("tabindex", "0");
  await expect(dark).toHaveAttribute("tabindex", "-1");

  await light.focus();
  await page.keyboard.press("ArrowRight");
  await expect(dark).toHaveAttribute("aria-checked", "true");
  await expect(light).toHaveAttribute("aria-checked", "false");
  await expect(dark).toBeFocused();

  await page.keyboard.press("ArrowRight");
  await expect(system).toHaveAttribute("aria-checked", "true");
  await expect(system).toBeFocused();
});

test("links pipeline result tabs to their tabpanels and supports arrow keys", async ({ page }) => {
  await page.goto("/#/pipeline?project=proj-demo");
  await expect(page.getByRole("heading", { level: 1, name: "Full Pipeline" })).toBeVisible();

  const editorTab = page.getByRole("tab", { name: "Subtitle correction" });
  const tabId = await editorTab.getAttribute("id");
  expect(tabId).toBeTruthy();
  const controls = await editorTab.getAttribute("aria-controls");
  expect(controls).toBeTruthy();

  const panel = page.locator(`[role="tabpanel"][id="${controls}"]`);
  await expect(panel).toHaveCount(1);
  await expect(panel).toHaveAttribute("aria-labelledby", tabId!);
  await expect(panel).not.toHaveAttribute("hidden");

  // 未激活页签不可聚焦，方向键切换并移动焦点。
  const candidates = page.getByRole("tab", { name: "Dubbing candidates" });
  await expect(candidates).toHaveAttribute("tabindex", "-1");
  await editorTab.focus();
  await page.keyboard.press("ArrowRight");
  await expect(candidates).toHaveAttribute("aria-selected", "true");
  await expect(candidates).toBeFocused();
  await expect(page.locator("#pipeline-result-panel-candidates")).not.toHaveAttribute("hidden");
});
