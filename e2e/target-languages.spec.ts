import { expect, test } from "@playwright/test";
import { TARGET_LANGUAGES } from "../ui/src/domain/languages";
import { seedOnboardedSettings } from "./support";

const RETIRED_CODES = ["pt-br", "es-mx", "zh-tw", "uk", "cs", "hu"];

const RETIRED_LABELS = [
  "Português (Brasil)",
  "Español (México)",
  "普通话（台湾）",
  "Українська",
  "Čeština",
  "Magyar",
];

const PAGES = [
  { name: "new full pipeline", route: "/#/pipeline/new", heading: "New full pipeline" },
  { name: "custom pipeline", route: "/#/tools/custom", heading: "Custom pipeline" },
  { name: "subtitle translation", route: "/#/tools/translate", heading: "Subtitle translation" },
  { name: "voice clone", route: "/#/voice-clone", heading: "High-emotion clone dubbing" },
];

test("retired target languages are absent from every production node picker", async ({
  page,
}) => {
  await seedOnboardedSettings(page);
  for (const code of RETIRED_CODES) {
    expect(TARGET_LANGUAGES.some((language) => language.code === code), code).toBe(false);
  }

  for (const item of PAGES) {
    await test.step(item.name, async () => {
      await page.goto(item.route);
      await expect(
        page.getByRole("heading", { level: 1, name: item.heading }),
      ).toBeVisible();
      if (item.name === "custom pipeline") {
        await page
          .locator("label.ym-checkbox")
          .filter({ hasText: "Subtitle translation" })
          .click();
      }

      const trigger = page.getByTestId("language-picker-trigger");
      await expect(trigger).toBeVisible();
      await trigger.click();
      const labels = await page.locator(".language-option__label").allTextContents();
      expect(labels).toHaveLength(TARGET_LANGUAGES.length);
      for (const retired of RETIRED_LABELS) {
        expect(labels, `${item.name}: ${retired}`).not.toContain(retired);
      }
      await trigger.click();
    });
  }
});

test("remembered preferences drop retired target languages", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.addInitScript((retired) => {
    localStorage.setItem(
      "yaomu.targetLanguages.pipeline",
      JSON.stringify([...retired, "en", "ja", "en"]),
    );
  }, RETIRED_CODES);

  await page.goto("/#/pipeline/new");
  await expect(page.locator(".language-chip")).toHaveCount(2);
  await expect(page.locator(".language-chip").filter({ hasText: "English" })).toBeVisible();
  await expect(page.locator(".language-chip").filter({ hasText: "日本語" })).toBeVisible();
});

test("keeps readable labels for historical retired language codes", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/");
  const names = await page.evaluate(async () => {
    const mod = await import("/src/domain/languages.ts");
    return {
      pt: mod.targetLanguageName("pt-br", "zh-CN"),
      zh: mod.displayLanguageName("zh-tw", "zh-CN"),
      uk: mod.artifactLanguageName("uk", "zh-CN"),
      hu: mod.targetLanguageName("hu", "en"),
    };
  });
  expect(names).toEqual({
    pt: "巴西葡萄牙语",
    zh: "繁体中文",
    uk: "乌克兰文",
    hu: "Magyar",
  });
});
