import { createHash } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  lstatSync,
  mkdirSync,
  readFileSync,
  readdirSync,
  renameSync,
  statSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { spawnSync } from "node:child_process";

const CACHE_VERSION = 1;
const IGNORED_DIRECTORIES = new Set([".git", "node_modules", "bin", "testdata"]);

/** Hash source/output contents, including file names so additions and deletions invalidate a build. */
function fingerprint(root, paths, context = "") {
  const hash = createHash("sha256").update(JSON.stringify(context));
  const visit = (relative) => {
    const file = path.join(root, relative);
    hash.update(JSON.stringify(relative));
    if (!existsSync(file)) {
      hash.update("missing");
      return;
    }
    const stat = lstatSync(file);
    if (stat.isSymbolicLink()) {
      // Compiler inputs reached through links can change outside the watched tree.
      throw new Error(`Preview build inputs must be regular files: ${relative}`);
    }
    if (stat.isDirectory()) {
      for (const entry of readdirSync(file).sort()) {
        if (IGNORED_DIRECTORIES.has(entry) || entry === ".DS_Store") continue;
        if (/^\.env(?:\.|$)/.test(entry)) continue;
        visit(path.join(relative, entry));
      }
    } else {
      hash.update(readFileSync(file));
    }
  };
  for (const relative of [...paths].sort()) visit(relative);
  return hash.digest("hex");
}

/** Vite loads these files itself; watch their metadata without reading credentials. */
export function viteEnvMetadata(root) {
  const directory = path.join(root, "ui");
  if (!existsSync(directory)) return [];
  return readdirSync(directory)
    .filter((name) => /^\.env(?:\.|$)/.test(name))
    .sort()
    .map((name) => {
      const stat = statSync(path.join(directory, name), { bigint: true });
      return [name, String(stat.size), String(stat.mtimeNs), String(stat.ctimeNs)];
    });
}

/** A cache hit requires both current inputs and the complete, unchanged build output. */
export async function ensureCachedBuild({
  root,
  name,
  inputs,
  outputs,
  requiredOutputs = outputs,
  context = "",
  force = false,
  build,
}) {
  const cacheFile = path.join(root, ".design-build", "dev-preview", `${name}.json`);
  const inputHash = () => fingerprint(root, inputs, typeof context === "function" ? context() : context);
  const before = inputHash();
  const hasOutputs = () => requiredOutputs.every((file) => existsSync(path.join(root, file)));
  let previous;
  try {
    previous = JSON.parse(readFileSync(cacheFile, "utf8"));
  } catch {
    // Missing/corrupt cache means rebuild, never trust an older binary by existence alone.
  }
  if (
    !force &&
    previous?.version === CACHE_VERSION &&
    previous.input === before &&
    hasOutputs() &&
    previous.output === fingerprint(root, outputs)
  ) {
    return "cached";
  }

  await build();
  if (!hasOutputs()) throw new Error(`${name} build did not produce its required output`);
  if (inputHash() !== before) {
    throw new Error(`${name} sources changed during the build; run relaunch again`);
  }
  mkdirSync(path.dirname(cacheFile), { recursive: true });
  const temporary = `${cacheFile}.${process.pid}.tmp`;
  writeFileSync(
    temporary,
    `${JSON.stringify({ version: CACHE_VERSION, input: before, output: fingerprint(root, outputs) })}\n`,
  );
  renameSync(temporary, cacheFile);
  return "built";
}

function checkedCommand(run, command, args) {
  const result = run(command, args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
  if (result.error || result.status !== 0) {
    throw new Error(`${command} failed (${result.status ?? "could not start"})`, {
      cause: result.error,
    });
  }
  return result.stdout;
}

/** Match the packaged macOS icon before Electron opens, and only re-sign when needed. */
export function brandDevElectron({ root, platform = process.platform, run = spawnSync }) {
  if (platform !== "darwin") return false;
  const appDir = path.join(root, "node_modules", "electron", "dist", "Electron.app");
  const info = path.join(appDir, "Contents", "Info.plist");
  if (!existsSync(info)) return false;
  const sourceIcon = path.join(root, "desktop", "resources", "icon.icns");
  const sourceIconBytes = readFileSync(sourceIcon);
  const iconName = "yaomustudio.icns";
  const targetIcon = path.join(appDir, "Contents", "Resources", iconName);
  const properties = JSON.parse(checkedCommand(run, "plutil", ["-convert", "json", "-o", "-", info]));
  const desired = {
    CFBundleName: "YaomuStudio",
    CFBundleDisplayName: "YaomuStudio",
    CFBundleIdentifier: "com.aodianyun.yaomustudio.dev",
    CFBundleIconFile: iconName,
  };
  let changed = false;
  for (const [key, value] of Object.entries(desired)) {
    if (properties[key] === value) continue;
    checkedCommand(run, "plutil", ["-replace", key, "-string", value, info]);
    changed = true;
  }
  if (!existsSync(targetIcon) || !sourceIconBytes.equals(readFileSync(targetIcon))) {
    copyFileSync(sourceIcon, targetIcon);
    changed = true;
  }
  const verifyArgs = ["--verify", "--deep", "--strict", appDir];
  // The app seal covers Info.plist and the icon. Recursively verifying the entire
  // Electron framework on every unchanged launch can take several seconds.
  if (!changed && run("codesign", ["--verify", "--strict", appDir], { stdio: "ignore" }).status === 0) return false;

  // Native bundle edits invalidate its signature. A previous failed signing attempt
  // is also repaired here; matching names/icon alone are not proof of a runnable app.
  checkedCommand(run, "codesign", ["--force", "--deep", "--sign", "-", appDir]);
  checkedCommand(run, "codesign", verifyArgs);
  // IconServices can retain the default Electron icon even after the plist/resource
  // changes. Refresh only this bundle's registration; leave other apps and Dock alone.
  const now = new Date();
  utimesSync(appDir, now, now);
  checkedCommand(run,
    "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister",
    ["-f", appDir],
  );
  return true;
}
