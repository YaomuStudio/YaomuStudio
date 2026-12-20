// 语言清单：UI 语言、ASR 源语言、OCR 语言、译制目标语言。
// code 口径对齐 docs/business-parity.md §6；未决项（zh-tw/tl、方言→zh）不在此冻结。

import type { Language } from "./types";

/** 26 种 UI 语言（FR-SET-01/02）。语言包完成度由 i18n 运行时按实际资源计算，不在此硬编码。 */
export interface UiLanguage extends Language {
  rtl: boolean;
}

export const UI_LANGUAGES: UiLanguage[] = [
  { code: "zh-CN", name: "简体中文", nativeName: "简体中文", rtl: false },
  { code: "en", name: "English", nativeName: "English", rtl: false },
  { code: "zh-TW", name: "繁體中文", nativeName: "繁體中文", rtl: false },
  { code: "ja", name: "日本語", nativeName: "日本語", rtl: false },
  { code: "ko", name: "한국어", nativeName: "한국어", rtl: false },
  { code: "ru", name: "Русский", nativeName: "Русский", rtl: false },
  { code: "fr", name: "Français", nativeName: "Français", rtl: false },
  { code: "de", name: "Deutsch", nativeName: "Deutsch", rtl: false },
  { code: "es", name: "Español", nativeName: "Español", rtl: false },
  { code: "pt", name: "Português", nativeName: "Português", rtl: false },
  { code: "ar", name: "العربية", nativeName: "العربية", rtl: true },
  { code: "he", name: "עברית", nativeName: "עברית", rtl: true },
  { code: "fa", name: "فارسی", nativeName: "فارسی", rtl: true },
  { code: "it", name: "Italiano", nativeName: "Italiano", rtl: false },
  { code: "hi", name: "हिन्दी", nativeName: "हिन्दी", rtl: false },
  { code: "id", name: "Bahasa Indonesia", nativeName: "Bahasa Indonesia", rtl: false },
  { code: "th", name: "ไทย", nativeName: "ไทย", rtl: false },
  { code: "tr", name: "Türkçe", nativeName: "Türkçe", rtl: false },
  { code: "uk", name: "Українська", nativeName: "Українська", rtl: false },
  { code: "vi", name: "Tiếng Việt", nativeName: "Tiếng Việt", rtl: false },
  { code: "cs", name: "Čeština", nativeName: "Čeština", rtl: false },
  { code: "da", name: "Dansk", nativeName: "Dansk", rtl: false },
  { code: "fi", name: "Suomi", nativeName: "Suomi", rtl: false },
  { code: "ms", name: "Bahasa Melayu", nativeName: "Bahasa Melayu", rtl: false },
  { code: "no", name: "Norsk", nativeName: "Norsk", rtl: false },
  { code: "pl", name: "Polski", nativeName: "Polski", rtl: false },
];

/** ASR 源语言：31 种（ISO 639-1 + 中文方言）。方言提交统一映射 zh。 */
export interface AsrLanguage extends Language {
  /** 提交给后端的 code；方言映射为 zh。 */
  submitCode: string;
  dialect?: boolean;
}

export const ASR_LANGUAGES: AsrLanguage[] = [
  { code: "zh", name: "简体中文", nativeName: "简体中文", submitCode: "zh" },
  { code: "zh-tw", name: "繁体中文", nativeName: "繁體中文", submitCode: "zh-tw" },
  { code: "en", name: "英语", nativeName: "English", submitCode: "en" },
  { code: "ja", name: "日语", nativeName: "日本語", submitCode: "ja" },
  { code: "de", name: "德语", nativeName: "Deutsch", submitCode: "de" },
  { code: "ko", name: "韩语", nativeName: "한국어", submitCode: "ko" },
  { code: "ru", name: "俄语", nativeName: "Русский", submitCode: "ru" },
  { code: "fr", name: "法语", nativeName: "Français", submitCode: "fr" },
  { code: "pt", name: "葡萄牙语", nativeName: "Português", submitCode: "pt" },
  { code: "ar", name: "阿拉伯语", nativeName: "العربية", submitCode: "ar" },
  { code: "it", name: "意大利语", nativeName: "Italiano", submitCode: "it" },
  { code: "es", name: "西班牙语", nativeName: "Español", submitCode: "es" },
  { code: "hi", name: "印地语", nativeName: "हिन्दी", submitCode: "hi" },
  { code: "id", name: "印尼语", nativeName: "Bahasa Indonesia", submitCode: "id" },
  { code: "th", name: "泰语", nativeName: "ไทย", submitCode: "th" },
  { code: "tr", name: "土耳其语", nativeName: "Türkçe", submitCode: "tr" },
  { code: "uk", name: "乌克兰语", nativeName: "Українська", submitCode: "uk" },
  { code: "vi", name: "越南语", nativeName: "Tiếng Việt", submitCode: "vi" },
  { code: "cs", name: "捷克语", nativeName: "Čeština", submitCode: "cs" },
  { code: "da", name: "丹麦语", nativeName: "Dansk", submitCode: "da" },
  { code: "tl", name: "菲律宾语", nativeName: "Filipino", submitCode: "tl" },
  { code: "fi", name: "芬兰语", nativeName: "Suomi", submitCode: "fi" },
  { code: "is", name: "冰岛语", nativeName: "Íslenska", submitCode: "is" },
  { code: "ms", name: "马来语", nativeName: "Bahasa Melayu", submitCode: "ms" },
  { code: "no", name: "挪威语", nativeName: "Norsk", submitCode: "no" },
  { code: "pl", name: "波兰语", nativeName: "Polski", submitCode: "pl" },
  { code: "sv", name: "瑞典语", nativeName: "Svenska", submitCode: "sv" },
  // 中文方言：统一按 zh 提交（FR-TOOL-04）
  { code: "zh-yue", name: "粤语", nativeName: "粤语", submitCode: "zh", dialect: true },
  { code: "zh-minnan", name: "闽南语", nativeName: "闽南语", submitCode: "zh", dialect: true },
  { code: "zh-wu", name: "吴语", nativeName: "吴语", submitCode: "zh", dialect: true },
  { code: "zh-sichuan", name: "四川话", nativeName: "四川话", submitCode: "zh", dialect: true },
];

/** OCR 源语言：仅简中/繁中/英/日（FR-TOOL-04）。 */
export const OCR_LANGUAGES: Language[] = [
  { code: "chinese", name: "简体中文", nativeName: "简体中文" },
  { code: "chinese_traditional", name: "繁體中文", nativeName: "繁體中文" },
  { code: "english", name: "英语", nativeName: "English" },
  { code: "japanese", name: "日语", nativeName: "日本語" },
];

/**
 * 译制/配音目标语言（多选）。清单与传参 code 对齐网页端（mls）支持语言接口：
 * ISO 639-1 小写；粤语 chinese-粤语。
 * 名称固定中文 + 本地化名，与 UI 界面语言（UI_LANGUAGES）是两套口径，勿混用。
 */
export interface TargetLanguage extends Language {
  /** 首屏常用语言（其余折叠进“更多语言”）。 */
  popular?: boolean;
}

export const TARGET_LANGUAGES: TargetLanguage[] = [
  { code: "en", name: "英语", nativeName: "English", popular: true },
  { code: "es", name: "西班牙语", nativeName: "Español", popular: true },
  { code: "fr", name: "法语", nativeName: "Français", popular: true },
  { code: "de", name: "德语", nativeName: "Deutsch", popular: true },
  { code: "it", name: "意大利语", nativeName: "Italiano", popular: true },
  { code: "ru", name: "俄语", nativeName: "Русский", popular: true },
  { code: "chinese-粤语", name: "粤语", nativeName: "粤语", popular: true },
  // 桌面端兼容：简体中文目标码沿用现有翻译/核心链路；mls 目标表未单列。
  { code: "zh-CN", name: "简体中文", nativeName: "简体中文", popular: true },
  { code: "ja", name: "日语", nativeName: "日本語", popular: true },
  { code: "ko", name: "韩语", nativeName: "한국어", popular: true },
  { code: "ar", name: "阿拉伯语", nativeName: "العربية" },
  { code: "hi", name: "印地语", nativeName: "हिन्दी" },
  { code: "th", name: "泰语", nativeName: "ไทย" },
  { code: "vi", name: "越南语", nativeName: "Tiếng Việt" },
  { code: "id", name: "印尼语", nativeName: "Bahasa Indonesia" },
  { code: "ms", name: "马来语", nativeName: "Bahasa Melayu" },
  { code: "pl", name: "波兰语", nativeName: "Polski" },
  { code: "nl", name: "荷兰语", nativeName: "Nederlands" },
  { code: "tr", name: "土耳其语", nativeName: "Türkçe" },
  { code: "sv", name: "瑞典语", nativeName: "Svenska" },
  { code: "da", name: "丹麦语", nativeName: "Dansk" },
  { code: "fi", name: "芬兰语", nativeName: "Suomi" },
  { code: "no", name: "挪威语", nativeName: "Norsk" },
  { code: "el", name: "希腊语", nativeName: "Ελληνικά" },
  { code: "he", name: "希伯来语", nativeName: "עברית" },
  { code: "sw", name: "斯瓦希里语", nativeName: "Kiswahili" },
  { code: "kk", name: "哈萨克语", nativeName: "Қазақша" },
  { code: "uz", name: "乌兹别克语", nativeName: "Oʻzbekcha" },
];

/**
 * 已下架目标语言：不得出现在目标语言选择器、最近使用记录或识别候选中，
 * 仅保留展示名与别名解析，保证历史 Run / 产物的语种名称不退化。
 */
const LEGACY_TARGET_LANGUAGES: TargetLanguage[] = [
  { code: "pt-br", name: "巴西葡萄牙语", nativeName: "Português (Brasil)" },
  { code: "es-mx", name: "墨西哥西班牙语", nativeName: "Español (México)" },
  { code: "zh-tw", name: "普通话（台湾）", nativeName: "普通话（台湾）" },
  { code: "uk", name: "乌克兰语", nativeName: "Українська" },
  { code: "cs", name: "捷克语", nativeName: "Čeština" },
  { code: "hu", name: "匈牙利语", nativeName: "Magyar" },
];

/**
 * 目标语言显示名：中文界面显示中文名，其他界面显示本地名。
 * locale 由调用方从 i18n 传入，避免 domain → i18n 的循环依赖。
 */
export const targetLanguageLabel = (
  language: Pick<Language, "name" | "nativeName">,
  locale: string,
): string => {
  if (locale.toLowerCase().startsWith("zh")) return language.name;
  return language.nativeName || language.name;
};

// 运行里常见的语言简写/变体 → 目标语言表里的规范 code，避免回退成裸码 "zh"。
const TARGET_LANGUAGE_ALIASES: Record<string, string> = {
  zh: "zh-CN",
  "zh-hans": "zh-CN",
  "zh-hans-cn": "zh-CN",
  "zh-sg": "zh-CN",
  "zh-cn": "zh-CN",
  "zh-hant": "zh-tw",
  "zh-hk": "zh-tw",
  "zh-mo": "zh-tw",
  "zh-tw": "zh-tw",
  pt: "pt-br",
  "pt-pt": "pt-br",
};

// 旧 OCR/工具曾把语言显示名直接写进 language 字段（如 "chinese"、"english"）：
// 这里把常见英文名/本地名回映到目标语言表 code，避免界面显示裸英文。
const TARGET_LANGUAGE_NAME_ALIASES: Record<string, string> = {
  chinese: "zh-CN",
  "chinese simplified": "zh-CN",
  "simplified chinese": "zh-CN",
  "chinese traditional": "zh-tw",
  "traditional chinese": "zh-tw",
  chinese_traditional: "zh-tw",
  english: "en",
  japanese: "ja",
  korean: "ko",
  russian: "ru",
  french: "fr",
  german: "de",
  spanish: "es",
  portuguese: "pt-br",
  arabic: "ar",
  hebrew: "he",
  persian: "fa",
  hindi: "hi",
  indonesian: "id",
  thai: "th",
  turkish: "tr",
  ukrainian: "uk",
  vietnamese: "vi",
  czech: "cs",
  danish: "da",
  finnish: "fi",
  malay: "ms",
  norwegian: "no",
  polish: "pl",
  dutch: "nl",
  swedish: "sv",
  hungarian: "hu",
  greek: "el",
  swahili: "sw",
  kazakh: "kk",
  uzbek: "uz",
  cantonese: "chinese-粤语",
};

function findTargetLanguage(code: string): TargetLanguage | undefined {
  const lower = code.toLowerCase();
  return (
    TARGET_LANGUAGES.find((l) => l.code.toLowerCase() === lower) ??
    LEGACY_TARGET_LANGUAGES.find((l) => l.code.toLowerCase() === lower)
  );
}

function resolveTargetLanguage(code: string): TargetLanguage | undefined {
  const raw = (code ?? "").trim();
  if (!raw) return undefined;
  const lower = raw.toLowerCase();
  const direct = findTargetLanguage(raw);
  if (direct) return direct;
  const alias = TARGET_LANGUAGE_ALIASES[lower] ?? TARGET_LANGUAGE_NAME_ALIASES[lower];
  if (alias) return findTargetLanguage(alias);
  // 再按本地名与中文名精确匹配，覆盖“繁體中文”等显示名。
  const byLocalName =
    TARGET_LANGUAGES.find(
      (l) => l.name.toLowerCase() === lower || (l.nativeName ?? "").toLowerCase() === lower,
    ) ??
    LEGACY_TARGET_LANGUAGES.find(
      (l) => l.name.toLowerCase() === lower || (l.nativeName ?? "").toLowerCase() === lower,
    );
  if (byLocalName) return byLocalName;
  try {
    const display = new Intl.DisplayNames(["en"], { type: "language" });
    const byEnglishName = [...TARGET_LANGUAGES, ...LEGACY_TARGET_LANGUAGES].find(
      (l) => (display.of(l.code) ?? "").toLowerCase() === lower,
    );
    if (byEnglishName) return byEnglishName;
  } catch {
    // 旧运行时无 Intl.DisplayNames：只保留上面的显式别名与本地名匹配。
  }
  return undefined;
}

/**
 * 产物文件名里的语种名：中文界面用「中文 / 英文 / 法文…」而不是语言选择器里的
 * 「简体中文 / 英语」，避免把泛化的 zh 写成“简体中文”造成歧义。
 * 其他界面语言仍沿用本地化语言名。
 */
const ARTIFACT_LANGUAGE_NAMES_ZH: Record<string, string> = {
  "zh-CN": "中文",
  "zh-tw": "繁体中文",
  en: "英文",
  ja: "日文",
  ko: "韩文",
  fr: "法文",
  de: "德文",
  es: "西班牙文",
  "es-mx": "墨西哥西班牙文",
  "pt-br": "葡萄牙文",
  it: "意大利文",
  ru: "俄文",
  ar: "阿拉伯文",
  hi: "印地文",
  th: "泰文",
  vi: "越南文",
  id: "印尼文",
  tr: "土耳其文",
  uk: "乌克兰文",
  pl: "波兰文",
  nl: "荷兰文",
  sv: "瑞典文",
  da: "丹麦文",
  fi: "芬兰文",
  no: "挪威文",
  cs: "捷克文",
  he: "希伯来文",
  fa: "波斯文",
  ms: "马来文",
  el: "希腊文",
  hu: "匈牙利文",
  sw: "斯瓦希里文",
  kk: "哈萨克文",
  uz: "乌兹别克文",
  "chinese-粤语": "粤语",
};

const ARTIFACT_LANGUAGE_NAMES_ZH_TW: Record<string, string> = {
  ...ARTIFACT_LANGUAGE_NAMES_ZH,
  "zh-CN": "中文",
  "zh-tw": "繁體中文",
  ko: "韓文",
  it: "義大利文",
  uk: "烏克蘭文",
  pl: "波蘭文",
  nl: "荷蘭文",
  sv: "瑞典文",
  da: "丹麥文",
  fi: "芬蘭文",
  no: "挪威文",
  cs: "捷克文",
  he: "希伯來文",
  ms: "馬來文",
  el: "希臘文",
  hu: "匈牙利文",
  sw: "斯瓦希里文",
  kk: "哈薩克文",
  uz: "烏茲別克文",
};

export const artifactLanguageName = (code: string, locale: string): string => {
  const lower = (locale || "").toLowerCase();
  const matched = resolveTargetLanguage(code);
  if (matched && lower.startsWith("zh")) {
    const table = lower.startsWith("zh-tw") || lower.startsWith("zh-hant")
      ? ARTIFACT_LANGUAGE_NAMES_ZH_TW
      : ARTIFACT_LANGUAGE_NAMES_ZH;
    return table[matched.code] ?? targetLanguageLabel(matched, locale);
  }
  return targetLanguageName(code, locale);
};

/**
 * code → 显示名（目标语言口径）。
 * 先按目标语言表（含 zh→zh-CN 等别名）解析，保证中文界面显示中文全称而不是裸码；
 * 未识别的 code 用 Intl.DisplayNames 按界面语言生成全称，最后才退回原 code。
 */
export const targetLanguageName = (code: string, locale: string): string => {
  const matched = resolveTargetLanguage(code);
  if (matched) return targetLanguageLabel(matched, locale);
  const raw = (code ?? "").trim();
  if (!raw) return raw;
  try {
    const display = new Intl.DisplayNames([locale || "en"], { type: "language" });
    const name = display.of(raw);
    if (name && name.toLowerCase() !== raw.toLowerCase()) return name;
  } catch {
    // 旧运行时无 Intl.DisplayNames：退回原 code。
  }
  return raw;
};

/**
 * 项目卡/结果名称里的语种名：中文界面显示「中文 / 繁体中文」，
 * 与语言选择器里的「简体中文」区分；其他界面语言沿用本地化名。
 */
export const displayLanguageName = (code: string, locale: string): string => {
  const lower = (locale || "").toLowerCase();
  const matched = resolveTargetLanguage(code);
  if (matched && lower.startsWith("zh")) {
    if (matched.code === "zh-CN") return "中文";
    if (matched.code === "zh-tw") {
      return lower.startsWith("zh-tw") || lower.startsWith("zh-hant") ? "繁體中文" : "繁体中文";
    }
  }
  return targetLanguageName(code, locale);
};
