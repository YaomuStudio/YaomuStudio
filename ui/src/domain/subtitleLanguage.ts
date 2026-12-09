/**
 * 字幕语种识别只看文件内容，不看文件名/标题。
 *
 * 识别基于整份字幕的字符脚本统计：中文/日文/韩文/泰文/阿拉伯文等脚本
 * 各自计数后取占比最高者；拉丁脚本再用常见功能词做一次轻量语言判定。
 * 无法区分时保留英文兜底，文件名里的 `cs`、`泰语` 等字样不参与判断，
 * 避免“wsy泰语cs_原文字幕.srt”这类素材名把中文字幕误判成泰语或捷克语。
 */

interface ScriptSignal {
  code?: string;
  hasLatin: boolean;
}

/** 拉丁语种功能词；用于区分西/法/德/葡等纯拉丁字幕，不追求完整语言识别。 */
const LATIN_STOPWORDS: Record<string, readonly string[]> = {
  en: ["the", "and", "to", "of", "a", "in", "is", "you", "that", "it", "for", "on", "with", "as", "this", "be", "are", "i", "your", "we", "they", "not", "have", "was", "from"],
  es: ["el", "la", "los", "las", "un", "una", "de", "del", "y", "que", "en", "por", "para", "con", "se", "su", "al", "lo", "como", "mas", "pero", "me", "te", "nos", "les", "mi", "mis", "tu", "tus", "es", "son", "fue", "era", "esta", "este", "estos", "estas", "quiero", "quieres", "tienes", "digo"],
  fr: ["le", "la", "les", "un", "une", "des", "de", "du", "et", "que", "qui", "en", "pour", "avec", "se", "sur", "pas", "je", "tu", "il", "elle", "nous", "vous", "ils", "elles", "ce", "cette", "est", "sont", "mais", "dans", "au", "aux", "plus"],
  de: ["der", "die", "das", "den", "dem", "des", "ein", "eine", "einen", "und", "zu", "von", "mit", "sich", "auf", "nicht", "ist", "sind", "ich", "du", "er", "sie", "es", "wir", "ihr", "aber", "auch", "wie", "was", "fur", "uber"],
  it: ["il", "lo", "la", "i", "gli", "le", "un", "una", "di", "del", "e", "che", "in", "per", "con", "si", "su", "non", "sono", "io", "tu", "lui", "lei", "noi", "voi", "come", "ma", "piu", "questo", "questa"],
  pt: ["o", "a", "os", "as", "um", "uma", "de", "do", "da", "e", "que", "em", "para", "com", "se", "nao", "voce", "eu", "ele", "ela", "nos", "como", "mas", "mais", "este", "esta", "sou", "esta", "foi"],
  nl: ["de", "het", "een", "en", "van", "in", "is", "dat", "op", "te", "voor", "met", "niet", "ik", "je", "hij", "zij", "wij", "jullie", "maar", "ook", "als", "wat", "dit", "deze"],
  pl: ["i", "w", "z", "na", "do", "to", "jest", "sie", "nie", "ze", "co", "jak", "dla", "od", "po", "przez", "ale", "tak", "ten", "ta", "te", "moj", "twoj"],
  cs: ["a", "v", "se", "na", "je", "to", "ze", "do", "pro", "s", "z", "o", "jak", "co", "ale", "tak", "ten", "ta", "te", "jsem", "jsi", "jsou"],
  da: ["og", "i", "at", "det", "en", "et", "er", "som", "til", "af", "pa", "med", "for", "ikke", "jeg", "du", "han", "hun", "vi", "de", "men", "ogsa"],
  no: ["og", "i", "at", "det", "en", "et", "er", "som", "til", "av", "pa", "med", "for", "ikke", "jeg", "du", "han", "hun", "vi", "de", "men", "ogsa"],
  sv: ["och", "i", "att", "det", "en", "ett", "ar", "som", "till", "av", "pa", "med", "for", "inte", "jag", "du", "han", "hon", "vi", "de", "men", "ocksa"],
  fi: ["ja", "on", "ei", "se", "etta", "oli", "ovat", "minä", "sina", "han", "me", "te", "he", "mutta", "kun", "niin", "kuin", "myos"],
  tr: ["ve", "bir", "bu", "da", "de", "icin", "ile", "ama", "ne", "ben", "sen", "o", "biz", "siz", "onlar", "var", "yok", "gibi", "daha"],
  vi: ["va", "la", "cua", "trong", "co", "khong", "duoc", "cho", "voi", "mot", "nhung", "toi", "ban", "anh", "chi", "chung", "nhu", "nay", "do"],
};

const LATIN_STOPWORD_INDEX = Object.fromEntries(
  Object.entries(LATIN_STOPWORDS).map(([code, words]) => [code, new Set(words)]),
) as Record<string, Set<string>>;

function detectLatinLanguage(text: string): string | undefined {
  const words = text
    .toLowerCase()
    .normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "")
    .match(/[a-z]+/g);
  if (!words || words.length === 0) return undefined;
  const scores = new Map<string, number>();
  for (const word of words) {
    for (const [code, stopwords] of Object.entries(LATIN_STOPWORD_INDEX)) {
      if (stopwords.has(word)) scores.set(code, (scores.get(code) ?? 0) + 1);
    }
  }
  let best = "";
  let bestScore = 0;
  let secondScore = 0;
  for (const [code, score] of scores) {
    if (score > bestScore) {
      secondScore = bestScore;
      best = code;
      bestScore = score;
    } else if (score > secondScore) {
      secondScore = score;
    }
  }
  // 短字幕里单个功能词可能同时命中多个语种；并列时交给英文兜底。
  return bestScore > secondScore ? best : undefined;
}

const SCRIPTS = {
  kana: { pattern: /[\u3040-\u30ff]/gu, code: "ja" },
  hangul: { pattern: /[\uac00-\ud7af]/gu, code: "ko" },
  arabic: { pattern: /[\u0600-\u06ff]/gu, code: "ar" },
  hebrew: { pattern: /[\u0590-\u05ff]/gu, code: "he" },
  devanagari: { pattern: /[\u0900-\u097f]/gu, code: "hi" },
  thai: { pattern: /[\u0e00-\u0e7f]/gu, code: "th" },
  cyrillic: { pattern: /[\u0400-\u04ff]/gu, code: "ru" },
  han: { pattern: /[\u4e00-\u9fff]/gu, code: "zh-CN" },
  latin: { pattern: /[A-Za-z\u00c0-\u024f]/gu, code: "en" },
} as const;

function detectScriptLanguage(text: string): ScriptSignal {
  const counts: Record<keyof typeof SCRIPTS, number> = {
    kana: 0,
    hangul: 0,
    arabic: 0,
    hebrew: 0,
    devanagari: 0,
    thai: 0,
    cyrillic: 0,
    han: 0,
    latin: 0,
  };
  for (const key of Object.keys(SCRIPTS) as (keyof typeof SCRIPTS)[]) {
    counts[key] = [...text.matchAll(SCRIPTS[key].pattern)].length;
  }
  let winner: keyof typeof SCRIPTS | undefined;
  for (const key of Object.keys(SCRIPTS) as (keyof typeof SCRIPTS)[]) {
    if (counts[key] === 0) continue;
    if (!winner || counts[key] > counts[winner]) winner = key;
  }
  if (winner && winner !== "latin") return { code: SCRIPTS[winner].code, hasLatin: false };
  return { code: detectLatinLanguage(text), hasLatin: counts.latin > 0 };
}

/** 去掉时间轴与标签，避免把 `-->` 等符号计入判断；不截断内容。 */
function stripSubtitleSyntax(text: string): string {
  return text
    .replace(/\d{2}:\d{2}:\d{2}[,.]\d{3}\s*-->\s*\d{2}:\d{2}:\d{2}[,.]\d{3}/g, " ")
    .replace(/<[^>]*>/g, " ");
}

/** 按 BOM / NUL 特征判定编码后解码；Windows 导出的 UTF-16 字幕不再被读成乱码。 */
function decodeSubtitleBytes(buffer: ArrayBuffer): string {
  const bytes = new Uint8Array(buffer);
  const hasUtf16leBom = bytes.length >= 2 && bytes[0] === 0xff && bytes[1] === 0xfe;
  const hasUtf16beBom = bytes.length >= 2 && bytes[0] === 0xfe && bytes[1] === 0xff;
  if (hasUtf16leBom) {
    return new TextDecoder("utf-16le").decode(buffer);
  }
  if (hasUtf16beBom) {
    const swapped = new Uint8Array(buffer.slice(2));
    for (let i = 0; i + 1 < swapped.length; i += 2) {
      const t = swapped[i];
      swapped[i] = swapped[i + 1];
      swapped[i + 1] = t;
    }
    return new TextDecoder("utf-16le").decode(swapped);
  }
  if (bytes.length >= 4 && bytes.length % 2 === 0) {
    let nul = 0;
    let nulOdd = 0;
    let nulEven = 0;
    for (let i = 0; i < bytes.length; i += 1) {
      if (bytes[i] !== 0) continue;
      nul += 1;
      if (i % 2 === 0) nulEven += 1;
      else nulOdd += 1;
    }
    if (nul > bytes.length / 8) {
      const littleEndian = nulOdd >= nulEven;
      const units = new Uint8Array(buffer.slice());
      if (!littleEndian) {
        for (let i = 0; i + 1 < units.length; i += 2) {
          const t = units[i];
          units[i] = units[i + 1];
          units[i + 1] = t;
        }
      }
      return new TextDecoder("utf-16le").decode(units);
    }
  }
  return new TextDecoder("utf-8").decode(buffer);
}

async function readSubtitleContent(file: File): Promise<string> {
  try {
    return stripSubtitleSyntax(decodeSubtitleBytes(await file.arrayBuffer()));
  } catch {
    return "";
  }
}

/** 仅按整份字幕内容做脚本级判断；无法区分拉丁语种时返回 undefined。 */
export async function detectSubtitleLanguage(file: File): Promise<string | undefined> {
  const content = await readSubtitleContent(file);
  return content ? detectScriptLanguage(content).code : undefined;
}

/**
 * 文件语言识别只使用内容：
 * 1. 全量统计字符脚本，取占比最高的非拉丁脚本；
 * 2. 纯拉丁内容按英文兜底。
 * 文件名不参与识别。
 */
export async function detectFileLanguage(file: File): Promise<string | undefined> {
  const content = await readSubtitleContent(file);
  if (!content) return undefined;
  const script = detectScriptLanguage(content);
  if (script.code) return script.code;
  return script.hasLatin ? "en" : undefined;
}
