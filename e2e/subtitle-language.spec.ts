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

test("detects every target language from subtitle content", async ({ page }) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/");

  const samples: Record<string, string> = {
    en: "The quick brown fox jumps over the lazy dog and then it is gone.",
    es: "Quieres a los Song. Me entregaste a otros. Pero no sé qué hacer con esto.",
    fr: "Bonjour, le monde est avec vous. Je ne sais pas quoi faire mais nous sommes ici.",
    de: "Der Mann und die Frau sind nicht hier, aber wir haben das gesehen.",
    it: "Ciao, il mondo è con voi. Non so cosa fare ma siamo qui.",
    "pt-br": "Olá, o mundo está com você. Não sei o que fazer, mas estamos aqui.",
    nl: "Hallo, de wereld is met jullie. Ik weet niet wat we moeten doen maar we zijn hier.",
    pl: "Cześć, świat jest z tobą. Nie wiem, co robić, ale jesteśmy tutaj.",
    cs: "Ahoj, svět je s tebou. Nevím, co dělat, ale jsme tady.",
    da: "Hej, verden er med dig. Jeg ved ikke, hvad vi skal gøre, men vi er her.",
    no: "Hei, verden er med deg. Jeg vet ikke hva vi skal gjøre, men vi er her.",
    sv: "Hej, världen är med dig. Jag vet inte vad vi ska göra, men vi är här.",
    fi: "Hei, maailma on kanssasi. En tiedä mitä meidän pitäisi tehdä, mutta me olemme täällä.",
    tr: "Merhaba, dünya sizinle. Ne yapacağımızı bilmiyorum ama biz buradayız.",
    vi: "Xin chào, thế giới đang ở với bạn. Tôi không biết phải làm gì nhưng chúng tôi đang ở đây.",
    id: "Halo, dunia bersamamu. Saya tidak tahu apa yang harus kita lakukan tetapi kita ada di sini.",
    ms: "Helo, dunia bersama awak. Saya tidak tahu apa yang perlu kita lakukan tetapi kita ada di sini.",
    hu: "Szia, a világ veled van. Nem tudom, mit kellene tennünk, de itt vagyunk.",
    sw: "Habari, dunia iko nawe. Sijui nini cha kufanya lakini tuko hapa.",
    uz: "Salom, dunyo siz bilan. Nima qilishni bilmayman, lekin biz shu yerdamiz.",
    kk: "Сәлем, әлем сенімен. Мен не істеу керектігін білмеймін, бірақ біз осындамыз. Қалай?",
    ru: "Привет, мир с тобой. Я не знаю, что делать, но мы здесь.",
    uk: "Привіт, світ з тобою. Я не знаю, що робити, але ми тут.",
    "zh-CN": "你好，这是简体中文字幕。我们今天去哪里？",
    "zh-tw": "你好，這是繁體中文字幕。我們今天去哪裡？",
    "chinese-粤语": "唔該，佢哋喺度做咩？我哋而家去邊度？",
    ja: "こんにちは、これは日本語の字幕です。今日はどこに行きますか？",
    ko: "안녕하세요, 이것은 한국어 자막입니다. 오늘 어디에 갈까요?",
    ar: "مرحبا، هذه ترجمة عربية. أين نذهب اليوم؟",
    hi: "नमस्ते, यह हिंदी उपशीर्षक है। आज हम कहाँ जाएँ?",
    th: "สวัสดี นี่คือคำบรรยายภาษาไทย วันนี้เราจะไปที่ไหน",
    el: "Γεια σου, αυτό είναι ελληνικός υπότιτλος. Πού πάμε σήμερα;",
    he: "שלום, זו כתובית בעברית. לאן נלך היום?",
  };

  const detected = await page.evaluate(async (entries) => {
    const mod = await import("/src/domain/subtitleLanguage.ts");
    const result: Record<string, string | undefined> = {};
    for (const [code, body] of Object.entries(entries)) {
      result[code] = await mod.detectFileLanguage(
        new File([body], `sample-${code}.srt`, { type: "text/plain" }),
      );
    }
    return result;
  }, Object.fromEntries(Object.entries(samples).map(([code, text]) => [code, srt(text)])));

  expect(detected).toEqual(
    Object.fromEntries(Object.keys(samples).map((code) => [code, code])),
  );
});

test("uses the selected target-language region when content is ambiguous", async ({
  page,
}) => {
  await seedOnboardedSettings(page);
  await page.goto("/#/");

  const result = await page.evaluate(async () => {
    const mod = await import("/src/domain/subtitleLanguage.ts");
    const file = (body: string) => new File([body], "spanish.srt", { type: "text/plain" });
    const spanish = "Quieres a los Song. Me entregaste a otros. Pero no sé qué hacer.";
    return {
      generic: await mod.detectFileLanguage(file(spanish)),
      mexico: await mod.detectFileLanguage(file(spanish), { candidates: ["es-mx"] }),
    };
  });

  expect(result.generic).toBe("es");
  // 内容无法区分西班牙/墨西哥西语时，按调用方候选集适配区划码。
  expect(result.mexico).toBe("es-mx");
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
