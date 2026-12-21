// 项目卡片下载/预览条目构造：把角色、语言、真实类型与建议文件名收敛到单一纯逻辑。
// 未被 Core 或旧数据证实的信息不猜测：无 role/未知 role 只按真实类型与文件名展示。
import { getLocale, t } from "@/i18n";
import { artifactLanguageName } from "@/domain/languages";
import { projectTypeKeyFromMode } from "@/domain/projects";
import type { Asset, AssetRole, Task, WorkflowRun } from "@/domain/types";

export type DownloadGroup = "video" | "audio" | "subtitle";
/** 预览/下载共用的业务分类：原片、音频分离、字幕、配音、成片。 */
export type FileCategory = "original" | "separation" | "subtitle" | "dubbing" | "final";
export const FILE_CATEGORY_ORDER: readonly FileCategory[] = [
  "original",
  "separation",
  "subtitle",
  "dubbing",
  "final",
];
export const FILE_CATEGORY_LABEL_KEY: Record<FileCategory, string> = {
  original: "workbench.card.category.original",
  separation: "workbench.card.category.separation",
  subtitle: "workbench.card.category.subtitle",
  dubbing: "workbench.card.category.dubbing",
  final: "workbench.card.category.final",
};
/** 五类文件在列表、弹窗与详情中统一使用的语义图标。 */
export const FILE_CATEGORY_ICON: Record<FileCategory, string> = {
  original: "film",
  separation: "volume",
  subtitle: "subtitles",
  dubbing: "mic",
  final: "play-round",
};
export type CardSimpleType =
  | ""
  | "erase"
  | "separation"
  | "translate"
  | "clone"
  | "extract";

/** run_id → 04 提取方式（asr / ocr / asr_ocr），用于区分原文字幕来源。 */
export type ExtractModeByRun = Record<string, string>;

/** 素材命名上下文：提取方式、任务切片、句段序号。 */
export interface ArtifactNamingContext {
  extractModeByRunId?: ExtractModeByRun;
  /** asset_id → 生成该素材的任务；用于把配音切片标成“第 N 句”。 */
  assetTaskMap?: ReadonlyMap<string, Task>;
  /** segment_id → 所在 revision 的句段序号（1-based）。 */
  segmentIndexMap?: ReadonlyMap<string, number>;
}

export interface ProjectDownloadItem {
  asset: Asset;
  /** 下载菜单文案（原片 / 原始音频 / 导入字幕 · 文件名…）。 */
  label: string;
  /** 建议保存文件名；同一列表内大小写不敏感唯一。 */
  filename: string;
  /** 预览 tab 文案；与下载条目共用同一资产身份。 */
  previewLabel: string;
  /** 实际扩展名（含点）；用于弹窗右侧展示。 */
  extension: string;
  group: DownloadGroup;
  /** 预览/下载弹窗的一级业务分类。 */
  category: FileCategory;
}

interface DownloadMeta {
  label: string;
  stem: string;
  previewLabel: string;
  prefix: "_" | "-";
}

const ROLE_ORDER: AssetRole[] = [
  "original",
  "voice",
  "ambience",
  "clean_video",
  "source_subtitle",
  "translated_subtitle",
  "dub_audio",
  "full_dub_audio",
  "translated_video",
  "final_video",
];

const KNOWN_ROLES = new Set<string>(ROLE_ORDER);

const DOWNLOADABLE_TYPES = new Set<Asset["type"]>([
  "video",
  "audio",
  "audio_track",
  "subtitle",
]);

const ALL_GROUPS: DownloadGroup[] = ["video", "audio", "subtitle"];

function isKnownRole(role: AssetRole | undefined): role is AssetRole {
  return role !== undefined && KNOWN_ROLES.has(role);
}

/** 规范文件名：去掉路径分隔符、Windows 非法字符与控制字符，并清理结尾点/空格。 */
export function fileSafe(name: string): string {
  return name
    .replace(/[\\/:*?"<>|\u0000-\u001f\u007f]/g, "_")
    .replace(/[. ]+$/g, "")
    .trimStart();
}

/** 与 desktop/src/ipc/asset-content.ts 的 MAX_NAME 对齐，避免主进程截断丢掉后缀/扩展名。 */
const MAX_FILENAME_UNITS = 120;
/** 常见文件系统单个文件名 255 字节（UTF-8），中文等多字节名称需同时满足。 */
const MAX_FILENAME_BYTES = 255;
const utf8Encoder = new TextEncoder();

function utf8Bytes(text: string): number {
  return utf8Encoder.encode(text).length;
}

/** 按 UTF-16 长度与 UTF-8 字节双上限裁剪，只保留完整码点。 */
function clampName(text: string, maxUnits: number, maxBytes: number): string {
  if (maxUnits <= 0 || maxBytes <= 0) return "";
  let units = 0;
  let bytes = 0;
  let out = "";
  for (const char of text) {
    const nextUnits = units + char.length;
    const nextBytes = bytes + utf8Bytes(char);
    if (nextUnits > maxUnits || nextBytes > maxBytes) break;
    out += char;
    units = nextUnits;
    bytes = nextBytes;
  }
  return out;
}

/**
 * 组装建议名：扩展名与唯一化后缀优先保留，项目名前缀/stem 只按剩余预算裁剪。
 * 同时满足主进程 basename 后 120 长度上限与文件系统 255 字节上限。
 */
function composeFilename(leading: string, extension: string, suffix: string): string {
  const tail = `${suffix}${extension}`;
  const tailUnits = tail.length;
  const tailBytes = utf8Bytes(tail);
  if (tailUnits <= MAX_FILENAME_UNITS && tailBytes <= MAX_FILENAME_BYTES) {
    const body = clampName(
      leading,
      MAX_FILENAME_UNITS - tailUnits,
      MAX_FILENAME_BYTES - tailBytes,
    ).trimEnd();
    return `${body}${tail}`;
  }
  // 极端情况下扩展名本身超限：先保留唯一后缀，再用剩余预算保留扩展名。
  const safeSuffix = clampName(suffix, MAX_FILENAME_UNITS, MAX_FILENAME_BYTES);
  return `${safeSuffix}${clampName(
    extension,
    MAX_FILENAME_UNITS - safeSuffix.length,
    MAX_FILENAME_BYTES - utf8Bytes(safeSuffix),
  )}`;
}

function splitExtension(name: string): { stem: string; ext: string } {
  const index = name.lastIndexOf(".");
  if (index > 0) return { stem: name.slice(0, index), ext: name.slice(index) };
  return { stem: name, ext: "" };
}

function safeStemOf(name: string): string {
  const safe = fileSafe(name);
  return splitExtension(safe).stem || safe || t("workbench.card.dl.typeFile");
}

function assetExtension(asset: Asset, role: AssetRole | undefined): string {
  const actual = splitExtension(fileSafe(asset.name)).ext;
  if (actual) return actual;
  if (asset.type === "subtitle" || role?.endsWith("_subtitle")) return ".srt";
  if (
    asset.type === "audio" ||
    asset.type === "audio_track" ||
    role === "voice" ||
    role === "ambience" ||
    role === "dub_audio" ||
    role === "full_dub_audio"
  ) {
    return ".wav";
  }
  return ".mp4";
}

function typeLabel(type: Asset["type"]): string {
  if (type === "video") return t("workbench.card.dl.typeVideo");
  if (type === "audio" || type === "audio_track") return t("workbench.card.dl.typeAudio");
  if (type === "subtitle") return t("workbench.card.dl.typeSubtitle");
  return t("workbench.card.dl.typeFile");
}

/** 无可信 role 的资产：只展示真实类型 + 原文件名，不推测人声/环境/语种。 */
function unknownMeta(asset: Asset): DownloadMeta {
  // 04 OCR/擦除定位 JSON 即使没有 role 也不当普通文件：按内容给出明确名称。
  if (asset.type === "other" && /_positions\.json$/i.test(asset.name)) {
    return subtitleAuxMeta(asset);
  }
  const label = `${typeLabel(asset.type)} · ${asset.name}`;
  return {
    label,
    stem: `${typeLabel(asset.type)}_${safeStemOf(asset.name)}`,
    previewLabel: label,
    prefix: "_",
  };
}

/** 字幕角色但真实类型不是字幕：多为 04 OCR/擦除定位的附属 JSON，不冒充字幕。 */
function subtitleAuxMeta(asset: Asset): DownloadMeta {
  const isErase = /^srt_positions\.json$/i.test(asset.name);
  const base = isErase
    ? t("workbench.card.dl.erasePositions")
    : t("workbench.card.dl.subtitlePositions");
  const label = `${base} · ${asset.name}`;
  return {
    label,
    stem: `${base}_${safeStemOf(asset.name)}`,
    previewLabel: label,
    prefix: "_",
  };
}

/**
 * 导入字幕的角色以用户文件名里的「原文字幕 / 译文字幕」为准：
 * 历史导入可能把中文原稿放进译文轨（例如测试项目 source=en,target=zh），
 * 仅凭轨道会把「test_原文字幕.srt」标成译文字幕，和用户的文件语义冲突。
 * 生成产物（有 run_id）仍以下游轨道角色为准，不做文件名推断。
 */
function effectiveSubtitleRole(asset: Asset, role: AssetRole): AssetRole {
  if (asset.runId || asset.type !== "subtitle") return role;
  if (role !== "source_subtitle" && role !== "translated_subtitle") return role;
  if (/原文字幕|原文字母|原文/.test(asset.name)) return "source_subtitle";
  if (/译文字幕|译文/.test(asset.name)) return "translated_subtitle";
  return role;
}

function sourceSubtitleLabel(asset: Asset, extractModeByRunId?: ExtractModeByRun): string {
  const mode = asset.runId ? extractModeByRunId?.[asset.runId] ?? "" : "";
  switch (mode) {
    case "ocr":
      return t("workbench.card.dl.ocrSourceSubtitle");
    case "asr":
      return t("workbench.card.dl.asrSourceSubtitle");
    case "asr_ocr":
      return t("workbench.card.dl.correctedSourceSubtitle");
    default:
      return t("workbench.card.dl.originalSub");
  }
}

function versionGroupKey(
  asset: Asset,
  extractModeByRunId?: ExtractModeByRun,
): string | null {
  const storedRole = asset.role;
  if (!isKnownRole(storedRole)) {
    if (asset.type === "other" && /_positions\.json$/i.test(asset.name)) {
      return `positions|${asset.name}`;
    }
    return null;
  }
  const role = effectiveSubtitleRole(asset, storedRole);
  switch (role) {
    case "original":
      // 原片/原始音频是不同文件，不互相覆盖；同类型多份时才按最新版本收敛。
      return `original|${asset.type}`;
    case "source_subtitle":
      // 导入字幕可能是同语言的不同文件，只有 Core 生成的产物才按版本组收敛。
      if (!asset.runId) return null;
      return `source_subtitle|${asset.language ?? ""}|${sourceSubtitleLabel(asset, extractModeByRunId)}`;
    case "translated_subtitle":
      if (!asset.runId) return null;
      return `translated_subtitle|${asset.language ?? ""}`;
    case "clean_video":
      return "clean_video";
    case "translated_video":
      return `translated_video|${asset.language ?? ""}`;
    case "final_video":
      return `final_video|${asset.language ?? ""}`;
    case "voice":
      return "voice";
    case "ambience":
      return "ambience";
    case "full_dub_audio":
      return `full_dub_audio|${asset.language ?? ""}`;
    default:
      return null;
  }
}

function versionFor(
  asset: Asset,
  assets: readonly Asset[],
  context: ArtifactNamingContext,
): { version: number; total: number } {
  const key = versionGroupKey(asset, context.extractModeByRunId);
  if (!key) return { version: 0, total: 0 };
  const list = assets
    .filter((item) => versionGroupKey(item, context.extractModeByRunId) === key)
    .sort((a, b) => {
      const byTime = Date.parse(a.importedAt) - Date.parse(b.importedAt);
      return byTime !== 0 ? byTime : a.id.localeCompare(b.id);
    });
  if (list.length <= 1) return { version: 0, total: list.length };
  return { version: list.findIndex((item) => item.id === asset.id) + 1, total: list.length };
}

/**
 * 跨 Run 重跑可能生成内容完全相同的非字幕产物（如分离音轨）；按
 * role/lang/type/sha256 只保留最新一份，避免预览/详情出现重复版本。
 * 字幕版本全部保留，供用户按时间区分来源。
 */
export function dedupeIdenticalGeneratedAssets(assets: readonly Asset[]): Asset[] {
  const newest = new Map<string, Asset>();
  const dedupeKey = (asset: Asset): string | null => {
    if (!asset.runId || !asset.sha256) return null;
    if (asset.type === "subtitle" || asset.role?.endsWith("_subtitle")) return null;
    return `${asset.role ?? ""}|${asset.language ?? ""}|${asset.type}|${asset.sha256}`;
  };
  for (const asset of assets) {
    const key = dedupeKey(asset);
    if (!key) continue;
    const current = newest.get(key);
    if (
      !current ||
      asset.importedAt > current.importedAt ||
      (asset.importedAt === current.importedAt && asset.id > current.id)
    ) {
      newest.set(key, asset);
    }
  }
  return assets.filter((asset) => {
    const key = dedupeKey(asset);
    return key === null || newest.get(key)?.id === asset.id;
  });
}

/** 同一角色/语种只保留最新产物；配音切片等无版本组的文件全部保留。 */
function latestVersionAssets(
  assets: readonly Asset[],
  extractModeByRunId?: ExtractModeByRun,
): Asset[] {
  const latest = new Map<string, Asset>();
  const standalone: Asset[] = [];
  for (const asset of assets) {
    const key = versionGroupKey(asset, extractModeByRunId);
    if (!key) {
      standalone.push(asset);
      continue;
    }
    const current = latest.get(key);
    if (!current || Date.parse(asset.importedAt) > Date.parse(current.importedAt)) {
      latest.set(key, asset);
    }
  }
  return [...standalone, ...latest.values()];
}

function dubAudioSliceLabel(
  asset: Asset,
  assets: readonly Asset[],
  context: ArtifactNamingContext,
): string {
  const lang = asset.language ? artifactLanguageName(asset.language, getLocale()) : "";
  const task = context.assetTaskMap?.get(asset.id);
  const segmentId = task?.segmentId;
  const segmentIndex = segmentId ? context.segmentIndexMap?.get(segmentId) : undefined;
  if (segmentIndex) {
    const index = String(segmentIndex).padStart(2, "0");
    return lang
      ? t("workbench.card.dl.langDubSlice", { language: lang, index })
      : t("workbench.card.dl.dubSlice", { index });
  }
  const peers = assets
    .filter(
      (item) =>
        item.role === "dub_audio" &&
        item.language === asset.language &&
        item.runId === asset.runId,
    )
    .sort((a, b) => {
      const byTime = Date.parse(a.importedAt) - Date.parse(b.importedAt);
      return byTime !== 0 ? byTime : a.id.localeCompare(b.id);
    });
  const index = String(peers.findIndex((item) => item.id === asset.id) + 1).padStart(2, "0");
  return lang
    ? t("workbench.card.dl.langDubSliceNoSegment", { language: lang, index })
    : t("workbench.card.dl.dubSlice", { index });
}

function pad2(value: number): string {
  return String(value).padStart(2, "0");
}

/** 原文字幕多版本用生成时间区分，不再输出“版本 1/版本 2”这种无法辨认的来源占位。 */
function artifactTimeLabel(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

function artifactTimeStem(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return `${date.getFullYear()}${pad2(date.getMonth() + 1)}${pad2(date.getDate())}-${pad2(date.getHours())}${pad2(date.getMinutes())}`;
}

function namedMetaFor(
  asset: Asset,
  assets: readonly Asset[],
  context: ArtifactNamingContext,
): DownloadMeta {
  const base = metaFor(asset, context.extractModeByRunId);
  const storedRole = asset.role;
  if (!isKnownRole(storedRole)) {
    const version = versionFor(asset, assets, context);
    if (version.total > 1 && version.version > 0) {
      const suffix = t("workbench.card.version", { version: version.version });
      return {
        ...base,
        label: `${base.label} · ${suffix}`,
        previewLabel: `${base.previewLabel} · ${suffix}`,
      };
    }
    return base;
  }
  const role = effectiveSubtitleRole(asset, storedRole);
  if (role === "dub_audio") {
    const baseLabel = dubAudioSliceLabel(asset, assets, context);
    const peers = assets
      .filter(
        (item) =>
          item.role === "dub_audio" &&
          dubAudioSliceLabel(item, assets, context) === baseLabel,
      )
      .sort((a, b) => {
        const byTime = Date.parse(a.importedAt) - Date.parse(b.importedAt);
        return byTime !== 0 ? byTime : a.id.localeCompare(b.id);
      });
    const version = peers.length > 1
      ? t("workbench.card.version", {
          version: peers.findIndex((item) => item.id === asset.id) + 1,
        })
      : "";
    const label = version ? `${baseLabel} · ${version}` : baseLabel;
    return { ...base, label, previewLabel: label };
  }
  const version = versionFor(asset, assets, context);
  if (version.total > 1 && version.version > 0) {
    if (role === "source_subtitle") {
      const stamp = artifactTimeLabel(asset.importedAt);
      const stemStamp = artifactTimeStem(asset.importedAt);
      if (stamp && stemStamp) {
        return {
          ...base,
          label: `${base.label} · ${stamp}`,
          previewLabel: `${base.previewLabel} · ${stamp}`,
          stem: `${base.stem}_${stemStamp}`,
        };
      }
    }
    const suffix = t("workbench.card.version", { version: version.version });
    return {
      ...base,
      label: `${base.label} · ${suffix}`,
      previewLabel: `${base.previewLabel} · ${suffix}`,
    };
  }
  return base;
}

function metaFor(asset: Asset, extractModeByRunId?: ExtractModeByRun): DownloadMeta {
  const storedRole = asset.role;
  if (!isKnownRole(storedRole)) return unknownMeta(asset);
  const role = effectiveSubtitleRole(asset, storedRole);
  if (
    (role === "source_subtitle" || role === "translated_subtitle") &&
    asset.type !== "subtitle"
  ) {
    return subtitleAuxMeta(asset);
  }
  const lang = asset.language ? artifactLanguageName(asset.language, getLocale()) : "";
  switch (role) {
    case "original":
      if (asset.type === "video") {
        return {
          label: t("workbench.card.dl.original"),
          stem: t("workbench.card.dl.original"),
          previewLabel: t("workbench.card.dl.original"),
          prefix: "_",
        };
      }
      if (asset.type === "audio" || asset.type === "audio_track") {
        return {
          label: t("workbench.card.dl.originalAudio"),
          stem: t("workbench.card.dl.originalAudio"),
          previewLabel: t("workbench.card.dl.originalAudio"),
          prefix: "_",
        };
      }
      return unknownMeta(asset);
    case "voice":
      return {
        label: t("workbench.card.dl.voice"),
        stem: t("workbench.card.dl.voice"),
        previewLabel: t("workbench.card.pv.voice"),
        prefix: "-",
      };
    case "ambience":
      return {
        label: t("workbench.card.dl.ambience"),
        stem: t("workbench.card.dl.ambience"),
        previewLabel: t("workbench.card.pv.ambience"),
        prefix: "-",
      };
    case "clean_video":
      return {
        label: t("workbench.card.dl.clean"),
        stem: t("workbench.card.dl.clean"),
        previewLabel: t("workbench.card.dl.clean"),
        prefix: "_",
      };
    case "source_subtitle":
      // 未分类的导入 SRT（无语言、无 Run）保留原文件名，避免把用户文件猜成某个语种；
      // 导入建轨后 Core 会补写语言与原文/译文角色，走下面的标准命名。
      if (!lang && !asset.runId) {
        const label = `${t("workbench.card.dl.importedSub")} · ${asset.name}`;
        return {
          label,
          stem: `${t("workbench.card.dl.importedSub")}_${safeStemOf(asset.name)}`,
          previewLabel: label,
          prefix: "_",
        };
      }
      // 原文字幕按 04 提取方式命名：画面 OCR / 音频 ASR / ASR 校正 OCR。
      const label = sourceSubtitleLabel(asset, extractModeByRunId);
      return { label, stem: label, previewLabel: label, prefix: "_" };
    case "translated_subtitle": {
      const label = lang
        ? t("workbench.card.dl.langSubtitle", { language: lang })
        : t("workbench.card.dl.translatedSub");
      return { label, stem: label, previewLabel: label, prefix: "_" };
    }
    case "dub_audio":
      if (lang) {
        return {
          label: t("workbench.card.dl.langDubAudio", { language: lang }),
          stem: t("workbench.card.dl.langDub", { language: lang }),
          previewLabel: t("workbench.card.dl.langDub", { language: lang }),
          prefix: "_",
        };
      }
      return {
        label: t("workbench.card.dl.dubAudioPlain"),
        stem: t("workbench.card.dl.dubAudioPlain"),
        previewLabel: t("workbench.card.dl.dubAudioPlain"),
        prefix: "_",
      };
    case "full_dub_audio":
      if (lang) {
        return {
          label: t("workbench.card.dl.langFullDub", { language: lang }),
          stem: t("workbench.card.dl.langFullDub", { language: lang }),
          previewLabel: t("workbench.card.dl.langFullDub", { language: lang }),
          prefix: "_",
        };
      }
      return {
        label: t("workbench.card.dl.fullDub"),
        stem: t("workbench.card.dl.fullDub"),
        previewLabel: t("workbench.card.dl.fullDub"),
        prefix: "_",
      };
    case "translated_video": {
      const label = lang
        ? t("workbench.card.dl.langVideo", { language: lang })
        : t("workbench.card.dl.translatedVideo");
      return { label, stem: label, previewLabel: label, prefix: "_" };
    }
    case "final_video": {
      const label = lang
        ? t("workbench.card.dl.langFinal", { language: lang })
        : t("workbench.card.dl.final");
      return { label, stem: label, previewLabel: label, prefix: "_" };
    }
    default:
      return unknownMeta(asset);
  }
}

/**
 * 素材详情页展示名：已知角色统一走产物命名（语种 + 内容类型），
 * 未知角色只回显原文件名，避免凭空推测业务语义。
 */
export function artifactDisplayName(
  asset: Asset,
  assets: readonly Asset[] = [asset],
  context: ArtifactNamingContext = {},
): string {
  return namedMetaFor(asset, assets, context).label;
}

function roleVisible(simpleType: CardSimpleType, role: AssetRole): boolean {
  switch (simpleType) {
    case "erase":
      return ["original", "clean_video", "source_subtitle"].includes(role);
    case "separation":
      return ["original", "voice", "ambience"].includes(role);
    case "translate":
      return ["source_subtitle", "translated_subtitle"].includes(role);
    case "clone":
      return ["voice", "source_subtitle", "translated_subtitle", "dub_audio", "full_dub_audio"].includes(
        role,
      );
    case "extract":
      return ["original", "source_subtitle"].includes(role);
    default:
      return true;
  }
}

function roleGroup(asset: Asset, role: AssetRole | undefined): DownloadGroup {
  if (role === "voice" || role === "ambience" || role === "dub_audio" || role === "full_dub_audio") {
    return "audio";
  }
  if (role === "source_subtitle" || role === "translated_subtitle") return "subtitle";
  if (asset.type === "audio" || asset.type === "audio_track") return "audio";
  if (asset.type === "subtitle") return "subtitle";
  return "video";
}

export function fileCategoryOf(asset: Asset): FileCategory {
  const role = isKnownRole(asset.role) ? effectiveSubtitleRole(asset, asset.role) : asset.role;
  switch (role) {
    case "original":
      return "original";
    case "voice":
    case "ambience":
      return "separation";
    case "source_subtitle":
    case "translated_subtitle":
      return "subtitle";
    case "dub_audio":
    case "full_dub_audio":
      return "dubbing";
    case "clean_video":
    case "translated_video":
    case "final_video":
      return "final";
    default:
      break;
  }
  if (asset.type === "subtitle") return "subtitle";
  if (asset.type === "audio" || asset.type === "audio_track") return "dubbing";
  if (asset.type === "other") return "subtitle";
  return "final";
}

function roleRank(role: AssetRole | undefined): number {
  if (!isKnownRole(role)) return ROLE_ORDER.length;
  return ROLE_ORDER.indexOf(role);
}

function compareItems(a: { asset: Asset }, b: { asset: Asset }): number {
  const byRole = roleRank(a.asset.role) - roleRank(b.asset.role);
  if (byRole !== 0) return byRole;
  if (a.asset.name !== b.asset.name) return a.asset.name < b.asset.name ? -1 : 1;
  if (a.asset.id === b.asset.id) return 0;
  return a.asset.id < b.asset.id ? -1 : 1;
}

/** 保留扩展名与唯一后缀，在长度/字节预算内重建建议名；比较大小写不敏感。 */
function uniqueFilename(leading: string, extension: string, used: Set<string>): string {
  let index = 1;
  let filename = composeFilename(leading, extension, "");
  while (used.has(filename.toLowerCase())) {
    index += 1;
    filename = composeFilename(leading, extension, ` (${index})`);
  }
  used.add(filename.toLowerCase());
  return filename;
}

export interface BuildDownloadItemsOptions extends ArtifactNamingContext {
  projectName: string;
  assets: readonly Asset[];
  simpleType?: CardSimpleType;
  /**
   * 可见分组；默认全部。已知 role 的可见性另由 simpleType 决定。
   * `original` 与无/未知 role 的文件级条目不受分组过滤；
   * 翻译/克隆不提供原件时由 role 可见性排除。
   */
  allowedGroups?: readonly DownloadGroup[];
  /** run_id → 04 提取方式；用于把原文字幕标成画面/音频/校正来源。 */
  extractModeByRunId?: ExtractModeByRun;
  /** 每个版本组只保留最新产物；配音切片等独立文件不受影响。 */
  latestVersionsOnly?: boolean;
}

export function buildProjectDownloadItems(
  options: BuildDownloadItemsOptions,
): ProjectDownloadItem[] {
  const base =
    fileSafe(options.projectName) || t("workbench.card.dl.projectFallback");
  const simpleType = options.simpleType ?? "";
  const allowedGroups = options.allowedGroups ?? ALL_GROUPS;
  const visibleAssets = options.assets
    .filter((asset) => asset.status === "ready" && DOWNLOADABLE_TYPES.has(asset.type))
    .filter((asset) => {
      const role = asset.role;
      // 无/未知 role 保留为文件级条目，不能因其他资产有 role 而整体丢失。
      if (!isKnownRole(role)) return true;
      return roleVisible(simpleType, role);
    });
  const candidates = (options.latestVersionsOnly
    ? latestVersionAssets(visibleAssets, options.extractModeByRunId)
    : visibleAssets
  )
    .map((asset) => {
      const meta = namedMetaFor(asset, options.assets, options);
      const extension = assetExtension(asset, asset.role);
      return {
        asset,
        label: meta.label,
        previewLabel: meta.previewLabel,
        extension,
        group: roleGroup(asset, asset.role),
        category: fileCategoryOf(asset),
        leading: `${base}${meta.prefix}${meta.stem}`,
      };
    })
    // 原件与无/未知 role 的文件级条目不因能力分组丢项；已知其他角色仍按分组过滤。
    .filter(
      (item) =>
        !isKnownRole(item.asset.role) ||
        item.asset.role === "original" ||
        allowedGroups.includes(item.group),
    )
    .sort(compareItems);

  const used = new Set<string>();
  return candidates.map(({ leading, ...item }) => ({
    ...item,
    filename: uniqueFilename(leading, item.extension, used),
  }));
}

export interface DownloadCategorySection {
  category: FileCategory;
  labelKey: string;
  items: ProjectDownloadItem[];
}

/**
 * 按固定的五类业务分组，空分类不返回；预览与下载共用同一分组口径。
 * includeCategories 用于只含“配音切片文件夹”等附加条目的空壳分类占位。
 */
export function groupDownloadItemsByCategory(
  items: readonly ProjectDownloadItem[],
  includeCategories: readonly FileCategory[] = [],
): DownloadCategorySection[] {
  const present = new Set<FileCategory>([
    ...items.map((item) => item.category),
    ...includeCategories,
  ]);
  return FILE_CATEGORY_ORDER.filter((category) => present.has(category)).map((category) => ({
    category,
    labelKey: FILE_CATEGORY_LABEL_KEY[category],
    items: items.filter((item) => item.category === category),
  }));
}

export interface ProjectCardDownloadInput {
  projectName: string;
  assets: readonly Asset[];
  runs: readonly WorkflowRun[];
  /** 无 Run 时用于推断项目类型的摘要字段。 */
  modeType?: string;
  extractModeByRunId?: ExtractModeByRun;
}

function cardRunTypeKey(run: WorkflowRun | undefined, modeType?: string): string {
  if (!run) return projectTypeKeyFromMode(modeType) ?? "project";
  const fromMode = projectTypeKeyFromMode(run.modeType);
  if (fromMode) return fromMode;
  const nodes = new Set(run.nodes.map((node) => node.key));
  if (nodes.has("06_translate") && nodes.has("07_clone") && nodes.has("08_mix")) {
    return "pipeline";
  }
  const types: string[] = [];
  if (nodes.has("03_separate")) types.push("separation");
  if (nodes.has("04_extract")) types.push("extract");
  if (nodes.has("05_erase")) types.push("erase");
  if (nodes.has("06_translate")) types.push("translate");
  if (nodes.has("07_clone")) types.push("clone");
  if (nodes.has("08_mix")) types.push("mix");
  if (types.length === 0) return "project";
  if (types.length > 1) return "custom";
  return types[0] === "mix" ? "custom" : types[0];
}

/**
 * 项目卡片下载菜单的权威构造：人工校正页的下载下拉复用同一入口，
 * 保证两处条目数量、分组与文件名一致，并只暴露每组最新版本。
 */
export function buildProjectCardDownloadItems(
  input: ProjectCardDownloadInput,
): ProjectDownloadItem[] {
  const primaryRun = [...input.runs].sort((a, b) =>
    b.updatedAt.localeCompare(a.updatedAt),
  )[0];
  const typeKey = cardRunTypeKey(primaryRun, input.modeType);
  const simpleType = (
    ["erase", "separation", "translate", "clone", "extract"].includes(typeKey)
      ? typeKey
      : ""
  ) as CardSimpleType;
  const keys = new Set<string>();
  for (const run of input.runs) {
    for (const node of run.nodes) {
      if (node.status !== "skipped") keys.add(node.key);
    }
  }
  const hasCap = (key: string) => keys.has(key);
  const hasAnyCap = keys.size > 0;
  const capTranslate = hasCap("06_translate");
  const capClone = hasCap("07_clone");
  const capErase = hasCap("05_erase") || Boolean(primaryRun?.modeType?.includes("erase"));
  const capSep = hasCap("03_separate");
  const capMix = hasCap("08_mix");
  const capIsFullPipeline = capTranslate && capClone && capMix;
  const pureTranslate = capTranslate && !capErase && !capSep && !capMix && !capClone;
  const pureClone = capClone && !capErase && !capSep && !capTranslate && !capMix;
  const allowVideoDownload = !pureTranslate && !pureClone;
  const allowAudioDownload = !hasAnyCap || capSep || capClone || capIsFullPipeline;
  const allowedGroups: DownloadGroup[] = ["subtitle"];
  if (allowVideoDownload) allowedGroups.push("video");
  if (allowAudioDownload) allowedGroups.push("audio");
  return buildProjectDownloadItems({
    projectName: input.projectName,
    assets: input.assets,
    simpleType,
    allowedGroups: hasAnyCap ? allowedGroups : ALL_GROUPS,
    extractModeByRunId: input.extractModeByRunId,
    latestVersionsOnly: true,
  });
}
