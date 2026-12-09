#!/usr/bin/env node
/**
 * 一键重拉开发态桌面客户端：停掉本仓 electron → 构建 desktop/ui → electron .
 * 不启 Vite；UI 改动需再跑本命令（或改用 VITE_DEV_SERVER_URL 热重载流程）。
 * 不碰打包态 YaomuStudio.app。
 *
 * 用法：npm run relaunch
 */
import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const electronBin = path.join(root, "node_modules", ".bin", "electron");
const electronApp = path.join(
  root,
  "node_modules",
  "electron",
  "dist",
  "Electron.app",
);

function sleep(ms) {
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

function killDevElectron() {
  if (process.platform === "win32") {
    const escaped = root.replace(/'/g, "''");
    spawnSync(
      "powershell.exe",
      [
        "-NoProfile",
        "-Command",
        [
          "Get-CimInstance Win32_Process |",
          "Where-Object {",
          "  $_.Name -match '^(electron|Electron)\\.exe$' -and",
          `  $_.CommandLine -like '*${escaped}*'`,
          "} |",
          "ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }",
        ].join(" "),
      ],
      { stdio: "ignore" },
    );
    return;
  }
  spawnSync("pkill", ["-f", electronBin], { stdio: "ignore" });
  spawnSync("pkill", ["-f", electronApp], { stdio: "ignore" });
}

function brandDevElectron() {
  if (process.platform !== "darwin") return;
  const appDir = path.join(root, "node_modules", "electron", "dist", "Electron.app");
  const info = path.join(appDir, "Contents", "Info.plist");
  if (!existsSync(appDir) || !existsSync(info)) return;
  console.log("[relaunch] branding dev Electron bundle…");
  spawnSync("plutil", ["-replace", "CFBundleName", "-string", "YaomuStudio", info], { stdio: "ignore" });
  spawnSync("plutil", ["-replace", "CFBundleDisplayName", "-string", "YaomuStudio", info], { stdio: "ignore" });
  spawnSync("plutil", ["-replace", "CFBundleIdentifier", "-string", "com.aodianyun.yaomustudio.dev", info], { stdio: "ignore" });
  // Info.plist 修改会使 Electron 自带签名失效，开发态用 ad-hoc 签名恢复可启动性。
  spawnSync("codesign", ["--force", "--deep", "--sign", "-", appDir], { stdio: "ignore" });
}

function runNpm(args) {
  const result = spawnSync("npm", args, {
    cwd: root,
    stdio: "inherit",
    shell: process.platform === "win32",
    env: process.env,
  });
  if (result.error) {
    console.error(result.error);
    process.exit(1);
  }
  if (result.status) process.exit(result.status);
}

// 开发态宿主媒体工具：host-runtime.ts 只在打包态注入 FFMPEG_BIN，
// 开发态不注入会让 Core 的 ffmpeg 能力判定为 NEEDS_SETUP（擦除/克隆页显示 ffmpeg 没好）。
// 这里 best-effort 指向开发构建的随包 ffmpeg，显式设置优先不覆盖。
const devCoreDir = path.join(root, "desktop", "build", "core-x64");
const devFfmpeg = path.join(devCoreDir, "ffmpeg.exe");
const devFfprobe = path.join(devCoreDir, "ffprobe.exe");
if (!process.env.FFMPEG_BIN && existsSync(devFfmpeg)) {
  process.env.FFMPEG_BIN = devFfmpeg;
  console.log(`[relaunch] FFMPEG_BIN=${devFfmpeg}`);
}
if (!process.env.FFPROBE_BIN && existsSync(devFfprobe)) {
  process.env.FFPROBE_BIN = devFfprobe;
  console.log(`[relaunch] FFPROBE_BIN=${devFfprobe}`);
}

console.log("[relaunch] stopping workspace Electron…");
killDevElectron();
sleep(1000);

console.log("[relaunch] building desktop…");
runNpm(["run", "build", "-w", "desktop"]);

console.log("[relaunch] building ui…");
runNpm(["run", "build:ui"]);

brandDevElectron();
console.log("[relaunch] starting electron…");
runNpm(["run", "dev", "-w", "desktop"]);
