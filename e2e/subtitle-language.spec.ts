import { expect, test } from "@playwright/test";
import { seedOnboardedSettings } from "./support";

function srt(text: string): string {
  return `1\n00:00:00,000 --> 00:00:02,000\n${text}\n`;
}

test("subtitle language detection prefers content script over filename tokens", async ({
  page,
}) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/");

  const result = await page.evaluate(
    async ({ chinese, thai, latin, spanish, french }) => {
      const mod = await import("/src/domain/subtitleLanguage.ts");
      const file = (name: string, body: string) => new File([body], name, { type: "text/plain" });
      return {
        chinese: await mod.detectFileLanguage(file("wsy泰语cs_原文字幕.srt", chinese)),
        thai: await mod.detectFileLanguage(file("wsy泰语cs_译文字幕.srt", thai)),
        nameCode: await mod.detectFileLanguage(file("movie.cs.srt", latin)),
        latinFallback: await mod.detectFileLanguage(file("subtitles.srt", latin)),
        spanish: await mod.detectFileLanguage(file("subtitles.srt", spanish)),
        french: await mod.detectFileLanguage(file("subtitles.srt", french)),
      };
    },
    {
      chinese: srt("你好，这是原文字幕。"),
      thai: srt("สวัสดี นี่คือคำบรรยาย"),
      latin: srt("Hello world"),
      spanish: srt("Quieres a los Song. Me entregaste a otros."),
      french: srt("Bonjour, le monde est avec vous."),
    },
  );

  // 文件名里的 cs / 泰语 一律不参与识别，只按字幕全文内容的脚本判断。
  expect(result.chinese).toBe("zh-CN");
  expect(result.thai).toBe("th");
  // 纯拉丁内容按英文兜底；文件名里的 cs 不再覆盖内容。
  expect(result.nameCode).toBe("en");
  expect(result.latinFallback).toBe("en");
  // 拉丁字幕用功能词区分西语/法语，不再一律判成英文。
  expect(result.spanish).toBe("es");
  expect(result.french).toBe("fr");
});

test("voice clone detects Chinese subtitles despite a cs token in the file name", async ({
  page,
}) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/voice-clone");

  await page.locator('input[accept=".srt"]:not([multiple])').setInputFiles({
    name: "wsy泰语cs_原文字幕.srt",
    mimeType: "text/plain",
    buffer: Buffer.from(srt("你好，这是原文字幕。")),
  });

  await expect(page.getByText("Detected language: 简体中文")).toBeVisible();

  // 译文字幕同样按内容识别：泰语内容 + 文件名里的 cs 不能变成捷克语。
  await page.locator('input[accept=".srt"][multiple]').setInputFiles({
    name: "wsy泰语cs_译文字幕.srt",
    mimeType: "text/plain",
    buffer: Buffer.from(srt("สวัสดี นี่คือคำบรรยาย")),
  });
  await expect(page.locator(".language-chip").filter({ hasText: "ไทย" })).toBeVisible();
  await expect(page.getByText("Czech")).toHaveCount(0);
  await expect(page.getByText("Čeština")).toHaveCount(0);
});

test("voice clone starts with no target language and detects Spanish subtitles", async ({
  page,
}) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/voice-clone");

  // 默认不预选任何目标语言，避免上次的英文偏好把新字幕带错。
  await expect(page.locator(".language-chip")).toHaveCount(0);

  await page.locator('input[accept=".srt"]:not([multiple])').setInputFiles({
    name: "spanish-source.srt",
    mimeType: "text/plain",
    buffer: Buffer.from(srt("Quieres a los Song. Me entregaste a otros.")),
  });
  await expect(page.getByText("Detected language: Español")).toBeVisible();

  await page.locator('input[accept=".srt"][multiple]').setInputFiles({
    name: "spanish-translated.srt",
    mimeType: "text/plain",
    buffer: Buffer.from(srt("You want the Song family. You gave me to others.")),
  });
  // 英文是译文的正确识别结果；西班牙语原文不应再被带成英文目标。
  await expect(page.locator(".language-chip").filter({ hasText: "English" })).toBeVisible();
});
