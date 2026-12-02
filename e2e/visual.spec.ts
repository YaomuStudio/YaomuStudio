import { expect, test } from "@playwright/test";

const PAGES = [
  { name: "workbench", url: "/#/" },
  { name: "settings-general", url: "/#/settings/general" },
  { name: "settings-models", url: "/#/settings/models" },
  { name: "projects", url: "/#/projects" },
  { name: "pipeline-new", url: "/#/pipeline/new" },
  { name: "tools-translate", url: "/#/tools/translate" },
] as const;

const THEMES = ["light", "dark"] as const;

for (const theme of THEMES) {
  for (const page of PAGES) {
    test(`${page.name} · ${theme}`, async ({ page: pw }) => {
      await pw.setViewportSize({ width: 1280, height: 800 });
      await pw.addInitScript((value) => {
        localStorage.setItem(
          "yaomu.settings",
          JSON.stringify({ onboarded: true, locale: "en", theme: value }),
        );
      }, theme);
      await pw.goto(page.url);
      await pw.waitForLoadState("networkidle");
      await expect(pw).toHaveScreenshot(`${page.name}-${theme}.png`, {
        fullPage: false,
        animations: "disabled",
        maxDiffPixelRatio: 0.02,
      });
    });
  }
}
