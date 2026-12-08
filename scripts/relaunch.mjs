#!/usr/bin/env node
/**
 * 一键重拉开发态桌面客户端：停掉本仓 electron → 增量构建 desktop/ui/Core → electron .
 * 不启 Vite；UI 改动需再跑本命令（或改用 VITE_DEV_SERVER_URL 热重载流程）。
 * 不碰打包态 YaomuStudio.app。
 *
 * 用法：npm run relaunch；npm run relaunch -- --rebuild 强制重建。
 */
import { spawn, spawnSync } from "node:child_process";
import { existsSync, mkdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { brandDevElectron, ensureCachedBuild, viteEnvMetadata } from "./relaunch-support.mjs";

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
    const result = spawnSync(
      "powershell.exe",
      [
        "-NoProfile",
        "-Command",
        [
          "$targets = @(Get-CimInstance Win32_Process |",
          "Where-Object {",
          "  $_.Name -match '^(electron|Electron)\\.exe$' -and",
          `  $_.CommandLine -like '*${escaped}*'`,
          "});",
          "$targets | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue };",
          "Write-Output $targets.Count",
        ].join(" "),
      ],
      { encoding: "utf8", stdio: ["ignore", "pipe", "ignore"] },
    );
    return Number(result.stdout?.trim()) > 0;
  }
  // Match the repository path literally, including regex metacharacters.
  const pattern = (file) => file.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const launcher = spawnSync("pkill", ["-f", pattern(electronBin)], { stdio: "ignore" });
  const app = spawnSync("pkill", ["-f", pattern(electronApp)], { stdio: "ignore" });
  return launcher.status === 0 || app.status === 0;
}

function runCommand(command, args, cwd = root) {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, {
      cwd,
      stdio: "inherit",
      shell: process.platform === "win32" && command === "npm",
      env: process.env,
    });
    child.once("error", reject);
    child.once("exit", (code, signal) => {
      if (code === 0) resolve();
      else reject(new Error(`${command} failed (${code ?? signal})`));
    });
  });
}

export async function prepareDevBuilds({
  repoRoot = root,
  force = false,
  devUrl = process.env.VITE_DEV_SERVER_URL,
  coreOverride = process.env.YAOMU_CORE_BIN,
  run = runCommand,
  goVersion,
} = {}) {
  const sharedInputs = ["package.json", "package-lock.json", "scripts/relaunch.mjs", "scripts/relaunch-support.mjs"];
  const nodeContext = [process.platform, process.arch, process.version, process.env.NODE_ENV ?? ""];
  const targets = [{
    name: "desktop",
    inputs: ["desktop/src", "desktop/tsconfig.json", "desktop/package.json"],
    outputs: ["desktop/dist"],
    requiredOutputs: ["desktop/dist/main.js", "desktop/dist/preload.js"],
    context: nodeContext,
    build: () => run("npm", ["run", "build", "-w", "desktop"], repoRoot),
  }];
  if (!devUrl) {
    targets.push({
      name: "ui",
      inputs: ["ui/src", "ui/public", "ui/index.html", "ui/vite.config.ts", "ui/csp-policy.mjs", "ui/tsconfig.json", "ui/package.json"],
      outputs: ["ui/dist"],
      requiredOutputs: ["ui/dist/index.html"],
      context: () => [nodeContext, viteEnvMetadata(repoRoot)],
      build: () => run("npm", ["run", "build:ui"], repoRoot),
    });
  }
  if (!coreOverride) {
    const version = goVersion ?? spawnSync("go", ["version"], { encoding: "utf8" }).stdout?.trim();
    const executable = `yaomu-core${process.platform === "win32" ? ".exe" : ""}`;
    const coreOutput = path.join("app-server", "bin", executable);
    targets.push({
      name: "core",
      inputs: ["app-server/go.mod", "app-server/go.sum", "app-server/cmd", "app-server/internal"],
      outputs: [coreOutput],
      context: [process.platform, process.arch, version, process.env.GOFLAGS ?? "", process.env.CGO_ENABLED ?? ""],
      build: () => {
        mkdirSync(path.join(repoRoot, "app-server", "bin"), { recursive: true });
        return run("go", ["build", "-o", path.join(repoRoot, coreOutput), "./cmd/server"], path.join(repoRoot, "app-server"));
      },
    });
  }
  // Independent compiler outputs/cache files; wait for all of them even when one fails.
  const results = await Promise.allSettled(targets.map(async (target) => {
    const started = performance.now();
    const result = await ensureCachedBuild({
      root: repoRoot, ...target, inputs: [...sharedInputs, ...target.inputs], force,
      build: async () => {
        console.log(`[relaunch] building ${target.name}…`);
        await target.build();
      },
    });
    console.log(`[relaunch] ${target.name}: ${result === "cached" ? "unchanged, reused" : "built"} (${((performance.now() - started) / 1000).toFixed(2)}s)`);
    return result;
  }));
  const failed = results.find((result) => result.status === "rejected");
  if (failed) throw failed.reason;
  return results.map((result) => result.value);
}

function applyDevMediaTools() {
  // Use host-platform tools; a Windows .exe must never be injected on macOS/Linux.
  const suffix = process.platform === "win32" ? ".exe" : "";
  const directories = [
    path.join(root, "desktop", "build", `core-${process.arch}`),
    path.join(root, "desktop", "build", "core"),
  ];
  for (const [key, binary] of [["FFMPEG_BIN", "ffmpeg"], ["FFPROBE_BIN", "ffprobe"]]) {
    if (process.env[key]) continue;
    const candidate = directories.map((directory) => path.join(directory, `${binary}${suffix}`)).find(existsSync);
    if (candidate) process.env[key] = candidate;
  }
}

async function main() {
  const args = process.argv.slice(2);
  if (args.includes("--help")) {
    console.log("Usage: npm run relaunch [-- --rebuild]\nUnchanged builds are reused. --rebuild forces all local preview builds.");
    return;
  }
  if (args.some((arg) => arg !== "--rebuild")) throw new Error("Unknown option. Use npm run relaunch -- --help");
  const started = performance.now();
  console.log("[relaunch] stopping workspace Electron…");
  if (killDevElectron()) sleep(1000);
  await prepareDevBuilds({ force: args.includes("--rebuild") });
  if (brandDevElectron({ root })) console.log("[relaunch] updated dev bundle icon and signature");
  applyDevMediaTools();
  console.log(`[relaunch] starting electron… (prepared in ${((performance.now() - started) / 1000).toFixed(2)}s)`);
  await runCommand("npm", ["run", "dev", "-w", "desktop"]);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((error) => {
    console.error(`[relaunch] ${error.message}`);
    process.exitCode = 1;
  });
}
