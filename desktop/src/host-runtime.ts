/**
 * 打包态的宿主运行时投影。
 *
 * 只读取应用自有 resources/core 下的随包文件；不探测仓库、不下载、不修改 PATH。
 * Windows 只把随包 ffmpeg/ffprobe 注入 Core，供就绪判断和元数据解析，不启动 WSL。
 * 非 Windows 额外注入随包 Runner；Linux 再 best-effort 探测宿主 FlashCLI/mlstools。
 */
import fs from "node:fs";
import path from "node:path";

export type HostRuntimeReason =
  | "not-packaged"
  | "windows-media"
  | "runner-invalid"
  | "python-missing"
  | "ffmpeg-missing"
  | "ffprobe-missing"
  | "ok";

export interface HostRuntimeInput {
  platform: NodeJS.Platform;
  packaged: boolean;
  coreDir: string;
  runnerValidated: boolean;
  env?: NodeJS.ProcessEnv;
}

export interface HostRuntimeResult {
  env: NodeJS.ProcessEnv;
  reason: HostRuntimeReason;
}

function isExecutable(file: string): boolean {
  try {
    if (!fs.statSync(file).isFile()) return false;
    fs.accessSync(file, fs.constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function isExecutableInside(file: string, rootDir: string): boolean {
  try {
    const realRoot = fs.realpathSync(rootDir);
    const realFile = fs.realpathSync(file);
    if (realFile !== realRoot && !realFile.startsWith(realRoot + path.sep)) return false;
    return isExecutable(realFile);
  } catch {
    return false;
  }
}

function isFileInside(file: string, rootDir: string): boolean {
  try {
    const realRoot = fs.realpathSync(rootDir);
    const realFile = fs.realpathSync(file);
    if (realFile !== realRoot && !realFile.startsWith(realRoot + path.sep)) return false;
    return fs.statSync(realFile).isFile();
  } catch {
    return false;
  }
}

function existingEnv(env: NodeJS.ProcessEnv, key: string): string | undefined {
  const value = env[key]?.trim();
  return value ? value : undefined;
}

function findOnPath(env: NodeJS.ProcessEnv, name: string): string | null {
  const pathValue = env.PATH ?? env.Path ?? "";
  for (const entry of pathValue.split(path.delimiter)) {
    if (!entry || !path.isAbsolute(entry)) continue;
    const candidate = path.join(entry, name);
    if (isExecutable(candidate)) return candidate;
  }
  return null;
}

function resolveTool(env: NodeJS.ProcessEnv, envKey: string, name: string): string | null {
  const explicit = existingEnv(env, envKey);
  if (explicit) {
    return path.isAbsolute(explicit) && isExecutable(explicit) ? explicit : null;
  }
  return findOnPath(env, name);
}

/**
 * 返回应注入 Core 的宿主运行时环境。显式 process.env 覆盖优先：
 * 已设置的键不被随包值覆盖。
 */
export function resolveHostRuntimeEnv(input: HostRuntimeInput): HostRuntimeResult {
  const env = input.env ?? process.env;
  if (!input.packaged) return { env: {}, reason: "not-packaged" };
  if (input.platform === "win32") return resolveWindowsBundledMedia(input.coreDir, env);
  if (!input.runnerValidated) return { env: {}, reason: "runner-invalid" };

  const launcher = path.join(input.coreDir, "yaomu-runner");
  const python = path.join(input.coreDir, "python", "bin", "python3");
  const ffmpeg = path.join(input.coreDir, "ffmpeg");
  const ffprobe = path.join(input.coreDir, "ffprobe");

  if (!isExecutableInside(launcher, input.coreDir)) {
    return { env: {}, reason: "runner-invalid" };
  }
  if (!isExecutableInside(python, input.coreDir)) {
    return { env: {}, reason: "python-missing" };
  }
  if (!isExecutableInside(ffmpeg, input.coreDir)) {
    return { env: {}, reason: "ffmpeg-missing" };
  }
  if (!isExecutableInside(ffprobe, input.coreDir)) {
    return { env: {}, reason: "ffprobe-missing" };
  }

  const injected: NodeJS.ProcessEnv = {};
  if (!existingEnv(env, "YAOMU_RUNNER_BIN")) injected.YAOMU_RUNNER_BIN = launcher;
  if (!existingEnv(env, "FFMPEG_BIN")) injected.FFMPEG_BIN = ffmpeg;
  if (!existingEnv(env, "FFPROBE_BIN")) injected.FFPROBE_BIN = ffprobe;
  // POSIX 宿主 Runner 的整轨克隆仍调用随包 voice-clone.py；不注入时 Runner 会
  // 回退到 Windows 开发路径 /mnt/d/... 并立即失败。Windows 走 WSL argv 注入。
  const voiceClone = path.join(input.coreDir, "voice-clone.py");
  if (!existingEnv(env, "YAOMU_VOICE_CLONE_SCRIPT") && isFileInside(voiceClone, input.coreDir)) {
    injected.YAOMU_VOICE_CLONE_SCRIPT = voiceClone;
  }

  // Linux 模型执行 best-effort：显式路径优先，其次随包 mlstools，最后 PATH；
  // 不下载、不猜参数。随包 mlstools 位于 resources/core/mlstools/mlstools，
  // 由 build-core.sh 在显式传入 MLSTOOLS_LINUX 时暂存。
  // mlstools 内部按名字 spawn ffmpeg/ffprobe（也支持 FFMPEG_PATH/FFPROBE_PATH），
  // 因此把随包 core 目录前置到 PATH，并补齐两个路径变量，避免依赖系统安装。
  if (input.platform === "linux") {
    if (!existingEnv(env, "FFMPEG_PATH")) injected.FFMPEG_PATH = ffmpeg;
    if (!existingEnv(env, "FFPROBE_PATH")) injected.FFPROBE_PATH = ffprobe;
    const currentPath = existingEnv(env, "PATH");
    injected.PATH = currentPath ? `${input.coreDir}${path.delimiter}${currentPath}` : input.coreDir;

    const flashcli = resolveTool(env, "FLASHCLI_BIN", "flashcli");
    if (flashcli) {
      if (!existingEnv(env, "FLASHCLI_BIN")) injected.FLASHCLI_BIN = flashcli;
      if (!existingEnv(env, "YAOMU_CAPABILITY_EXECUTOR")) {
        injected.YAOMU_CAPABILITY_EXECUTOR = "flashcli";
      }
    }
    const bundledMlstools = path.join(input.coreDir, "mlstools", "mlstools");
    const mlstools = existingEnv(env, "MLSTOOLS_BIN")
      ? resolveTool(env, "MLSTOOLS_BIN", "mlstools")
      : isExecutableInside(bundledMlstools, input.coreDir)
        ? bundledMlstools
        : findOnPath(env, "mlstools");
    if (mlstools && !existingEnv(env, "MLSTOOLS_BIN")) injected.MLSTOOLS_BIN = mlstools;
  }

  return { env: injected, reason: "ok" };
}

/** Windows 随包媒体工具：只注入 Core 用于就绪与元数据，不注入 Runner、不启动 WSL。 */
function resolveWindowsBundledMedia(
  coreDir: string,
  env: NodeJS.ProcessEnv,
): HostRuntimeResult {
  const ffmpeg = path.join(coreDir, "ffmpeg.exe");
  const ffprobe = path.join(coreDir, "ffprobe.exe");
  if (!isExecutableInside(ffmpeg, coreDir)) return { env: {}, reason: "ffmpeg-missing" };
  if (!isExecutableInside(ffprobe, coreDir)) return { env: {}, reason: "ffprobe-missing" };
  const injected: NodeJS.ProcessEnv = {};
  if (!existingEnv(env, "FFMPEG_BIN")) injected.FFMPEG_BIN = ffmpeg;
  if (!existingEnv(env, "FFPROBE_BIN")) injected.FFPROBE_BIN = ffprobe;
  return { env: injected, reason: "windows-media" };
}
