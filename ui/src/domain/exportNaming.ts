// 导出命名规则（与 Core exportBaseName / validateExportNamingTemplate 同口径）。
// UI 预览与 Core 落盘必须使用同一份清洗、保留名、长度和重名后缀规则。
import type { ExportFormat } from "./types";

export const DEFAULT_EXPORT_NAMING = "{project}_{language}";
export const MAX_EXPORT_NAMING_TEMPLATE_RUNES = 200;

const EXPORT_BASE_MAX_RUNES = 120;
// 预留扩展名与重名后缀空间，避免 UTF-8 文件名超过常见文件系统 255 字节上限。
const EXPORT_BASE_MAX_BYTES = 240;

const INVALID_FILE_CHARS = /[\\/:*?"<>|\u0000-\u001f\u007f]/g;
const EDGE_PUNCTUATION = /^[ .]+|[ .]+$/g;
const WINDOWS_RESERVED_NAMES = new Set([
  "CON",
  "PRN",
  "AUX",
  "NUL",
  "COM1",
  "COM2",
  "COM3",
  "COM4",
  "COM5",
  "COM6",
  "COM7",
  "COM8",
  "COM9",
  "LPT1",
  "LPT2",
  "LPT3",
  "LPT4",
  "LPT5",
  "LPT6",
  "LPT7",
  "LPT8",
  "LPT9",
]);

function runeCount(value: string): number {
  return [...value].length;
}

function utf8BytesOfCodePoint(codePoint: number): number {
  if (codePoint <= 0x7f) return 1;
  if (codePoint <= 0x7ff) return 2;
  if (codePoint <= 0xffff) return 3;
  return 4;
}

function clampExportBase(value: string, maxRunes: number, maxBytes: number): string {
  let out = "";
  let runes = 0;
  let bytes = 0;
  for (const char of value) {
    if (runes >= maxRunes) break;
    const codePoint = char.codePointAt(0) ?? 0;
    const size = utf8BytesOfCodePoint(codePoint);
    if (bytes + size > maxBytes) break;
    out += char;
    runes += 1;
    bytes += size;
  }
  return out;
}

function isWindowsReservedName(base: string): boolean {
  const dot = base.indexOf(".");
  const head = (dot >= 0 ? base.slice(0, dot) : base).trim().toUpperCase();
  return WINDOWS_RESERVED_NAMES.has(head);
}

export function validateExportNamingTemplate(template: string): boolean {
  if (!template.trim()) return false;
  if (runeCount(template) > MAX_EXPORT_NAMING_TEMPLATE_RUNES) return false;
  if (/[\u0000-\u001f\u007f]/.test(template)) return false;
  const rest = template.replaceAll("{project}", "").replaceAll("{language}", "");
  return !/[{}]/.test(rest);
}

export function exportBaseName(projectName: string, language: string, template: string): string {
  let base = template
    .replaceAll("{project}", projectName)
    .replaceAll("{language}", language)
    .replace(INVALID_FILE_CHARS, "_")
    .replace(EDGE_PUNCTUATION, "");
  if (!base) base = "export";
  base = clampExportBase(base, EXPORT_BASE_MAX_RUNES, EXPORT_BASE_MAX_BYTES).replace(
    EDGE_PUNCTUATION,
    "",
  );
  if (!base) base = "export";
  if (isWindowsReservedName(base)) {
    base = `_${clampExportBase(
      base,
      EXPORT_BASE_MAX_RUNES - 1,
      EXPORT_BASE_MAX_BYTES - 1,
    )}`.replace(EDGE_PUNCTUATION, "");
    if (!base || base === "_") base = "_export";
  }
  return base;
}

export function exportNamingExtension(format: ExportFormat): string {
  switch (format) {
    case "mp4_h264":
      return ".mp4";
    case "wav":
      return ".wav";
    case "mp3":
      return ".mp3";
    case "srt":
      return ".srt";
    case "ass":
      return ".ass";
  }
}

export function exportNamingPreview(
  projectName: string,
  language: string,
  template: string,
  extension: string,
): string {
  const base = exportBaseName(projectName, language, template);
  const ext = extension.startsWith(".") ? extension : extension ? `.${extension}` : "";
  if (!ext) return base;
  if (base.toLowerCase().endsWith(ext.toLowerCase())) {
    return `${base.slice(0, -ext.length)}${ext}`;
  }
  return `${base}${ext}`;
}
