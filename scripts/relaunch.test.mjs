import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { brandDevElectron, ensureCachedBuild, viteEnvMetadata } from "./relaunch-support.mjs";
import { prepareDevBuilds } from "./relaunch.mjs";

function fixture(t) {
  const root = mkdtempSync(path.join(os.tmpdir(), "yaomu-relaunch-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const write = (relative, text) => {
    const file = path.join(root, relative);
    mkdirSync(path.dirname(file), { recursive: true });
    writeFileSync(file, text);
  };
  return { root, write };
}

test("unchanged builds are reused; source changes only rebuild the affected target", async (t) => {
  const { root, write } = fixture(t);
  const counts = { desktop: 0, ui: 0 };
  const run = (name) => ensureCachedBuild({
    root, name, inputs: [`${name}/src`], outputs: [`${name}/dist`],
    requiredOutputs: [`${name}/dist/main.js`],
    build: async () => { counts[name]++; write(`${name}/dist/main.js`, `output ${counts[name]}`); },
  });
  write("desktop/src/main.ts", "desktop source");
  write("ui/src/main.ts", "ui source");
  assert.deepEqual(await Promise.all([run("desktop"), run("ui")]), ["built", "built"]);
  assert.deepEqual(await Promise.all([run("desktop"), run("ui")]), ["cached", "cached"]);
  write("ui/src/main.ts", "new ui source");
  assert.deepEqual(await Promise.all([run("desktop"), run("ui")]), ["cached", "built"]);
  assert.deepEqual(counts, { desktop: 1, ui: 2 });
});

test("deleted/altered outputs, dependency changes, source additions/deletions and force rebuild invalidate cache", async (t) => {
  const { root, write } = fixture(t);
  let builds = 0;
  const run = (force = false, context = "node-22") => ensureCachedBuild({
    root, name: "ui", inputs: ["ui/src", "package-lock.json"], outputs: ["ui/dist"],
    requiredOutputs: ["ui/dist/index.html"], context, force,
    build: async () => { builds++; write("ui/dist/index.html", "built"); write("ui/dist/chunk.js", "chunk"); },
  });
  write("ui/src/main.ts", "source");
  write("package-lock.json", "lock 1");
  assert.equal(await run(), "built");
  assert.equal(await run(), "cached");
  rmSync(path.join(root, "ui/dist/chunk.js"));
  assert.equal(await run(), "built");
  write("ui/dist/index.html", "externally built output");
  assert.equal(await run(), "built");
  write("package-lock.json", "lock 2");
  assert.equal(await run(), "built");
  write("ui/src/new.ts", "new source");
  assert.equal(await run(), "built");
  rmSync(path.join(root, "ui/src/new.ts"));
  assert.equal(await run(), "built");
  assert.equal(await run(true), "built");
  assert.equal(await run(false, "node-24"), "built");
  assert.equal(builds, 8);
});

test("failed or interrupted builds do not leave a usable cache", async (t) => {
  const { root, write } = fixture(t);
  write("ui/src/main.ts", "source");
  const options = { root, name: "ui", inputs: ["ui/src"], outputs: ["ui/dist/index.html"] };
  await assert.rejects(ensureCachedBuild({ ...options, build: async () => { throw new Error("compiler failed"); } }), /compiler failed/);
  await assert.rejects(ensureCachedBuild({ ...options, build: async () => {} }), /required output/);
  await assert.rejects(ensureCachedBuild({
    ...options,
    build: async () => { write("ui/dist/index.html", "output"); write("ui/src/main.ts", "changed while building"); },
  }), /sources changed during the build/);
  assert.equal(await ensureCachedBuild({ ...options, build: async () => write("ui/dist/index.html", "correct output") }), "built");
  write(".design-build/dev-preview/ui.json", "corrupt json");
  assert.equal(await ensureCachedBuild({ ...options, build: async () => write("ui/dist/index.html", "correct output") }), "built");
});

test("Vite env-file changes invalidate UI cache without putting their contents in it", async (t) => {
  const { root, write } = fixture(t);
  write("ui/src/main.ts", "source");
  write("ui/.env.local", "fixture-secret-do-not-cache");
  const options = {
    root, name: "ui", inputs: ["ui/src"], outputs: ["ui/dist/index.html"],
    context: () => viteEnvMetadata(root),
    build: async () => write("ui/dist/index.html", "built"),
  };
  assert.equal(await ensureCachedBuild(options), "built");
  assert.equal(await ensureCachedBuild(options), "cached");
  write("ui/.env.local", "changed-fixture-secret");
  assert.equal(await ensureCachedBuild(options), "built");
  assert.ok(!readFileSync(path.join(root, ".design-build/dev-preview/ui.json"), "utf8").includes("fixture-secret"));
});

test("preview compilers run in parallel; an embedded Core resource change rebuilds Core only", async (t) => {
  const { root, write } = fixture(t);
  write("desktop/src/main.ts", "source");
  write("ui/src/main.ts", "source");
  write("app-server/internal/releasecatalog/catalog.json", "catalog 1");
  const pending = [];
  const run = (command, args) => new Promise((resolve) => {
    const name = command === "go" ? "core" : args.includes("desktop") ? "desktop" : "ui";
    pending.push({ name, complete: () => {
      if (name === "desktop") {
        write("desktop/dist/main.js", "compiled");
        write("desktop/dist/preload.js", "compiled");
      } else if (name === "ui") write("ui/dist/index.html", "compiled");
      else write(`app-server/bin/yaomu-core${process.platform === "win32" ? ".exe" : ""}`, "compiled Core");
      resolve();
    } });
  });
  const options = { repoRoot: root, devUrl: null, coreOverride: null, goVersion: "fixture-go", run };
  const first = prepareDevBuilds(options);
  assert.deepEqual(pending.map((build) => build.name), ["desktop", "ui", "core"], "all compilers must start before any completes");
  pending.splice(0).forEach((build) => build.complete());
  assert.deepEqual(await first, ["built", "built", "built"]);
  assert.deepEqual(await prepareDevBuilds(options), ["cached", "cached", "cached"]);
  assert.equal(pending.length, 0);
  write("app-server/internal/releasecatalog/catalog.json", "catalog 2");
  const changed = prepareDevBuilds(options);
  assert.deepEqual(pending.map((build) => build.name), ["core"]);
  pending.pop().complete();
  assert.deepEqual(await changed, ["cached", "cached", "built"]);
});

test("compiler failure waits for other builds to settle before relaunch can fail", async (t) => {
  const { root, write } = fixture(t);
  let finishUi;
  let settled = false;
  const run = (_command, args) => {
    if (args.includes("desktop")) return Promise.reject(new Error("desktop compiler failed"));
    return new Promise((resolve) => { finishUi = () => { write("ui/dist/index.html", "compiled"); resolve(); }; });
  };
  const preparation = prepareDevBuilds({ repoRoot: root, devUrl: null, coreOverride: "explicit Core", run });
  const rejection = assert.rejects(preparation, /desktop compiler failed/);
  void preparation.then(() => { settled = true; }, () => { settled = true; });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(settled, false);
  finishUi();
  await rejection;
  assert.equal(settled, true);
});

test("explicit Vite/Core overrides skip their builds", async (t) => {
  const { root, write } = fixture(t);
  const calls = [];
  const run = async (command, args) => {
    calls.push([command, args]);
    write("desktop/dist/main.js", "compiled");
    write("desktop/dist/preload.js", "compiled");
  };
  assert.deepEqual(await prepareDevBuilds({ repoRoot: root, devUrl: "http://localhost:5173", coreOverride: "explicit Core", run }), ["built"]);
  assert.deepEqual(calls, [["npm", ["run", "build", "-w", "desktop"]]]);
});

function brandFixture(t) {
  const files = fixture(t);
  const { root, write } = files;
  const info = "node_modules/electron/dist/Electron.app/Contents/Info.plist";
  const target = "node_modules/electron/dist/Electron.app/Contents/Resources/yaomustudio.icns";
  const properties = { CFBundleName: "Electron", CFBundleDisplayName: "Electron", CFBundleIdentifier: "com.github.Electron", CFBundleIconFile: "electron.icns" };
  write(info, JSON.stringify(properties));
  write("node_modules/electron/dist/Electron.app/Contents/Resources/electron.icns", "original Electron icon");
  write("desktop/resources/icon.icns", "official release icon");
  let signs = 0;
  let registrations = 0;
  let valid = false;
  const run = (command, args) => {
    if (command === "plutil") {
      if (args[0] === "-convert") return { status: 0, stdout: JSON.stringify(properties) };
      properties[args[1]] = args[3];
      write(info, JSON.stringify(properties));
      valid = false;
    } else if (command.endsWith("/lsregister")) {
      assert.equal(valid, true, "register only after signature verification");
      registrations++;
    } else if (args[0] === "--force") {
      signs++;
      valid = true;
    } else if (!valid) return { status: 1 };
    return { status: 0, stdout: "" };
  };
  return { ...files, properties, target, run, signs: () => signs, registrations: () => registrations, invalidate: () => { valid = false; } };
}

test("dev bundle uses the actual release icon, and an unchanged valid bundle is not re-signed", (t) => {
  const { root, properties, target, run, signs, registrations, write } = brandFixture(t);
  assert.equal(brandDevElectron({ root, platform: "darwin", run }), true);
  assert.equal(properties.CFBundleIconFile, "yaomustudio.icns");
  assert.equal(properties.CFBundleName, "YaomuStudio");
  assert.deepEqual(readFileSync(path.join(root, target)), readFileSync(path.join(root, "desktop/resources/icon.icns")));
  assert.equal(brandDevElectron({ root, platform: "darwin", run }), false);
  assert.equal(signs(), 1);
  assert.equal(registrations(), 1, "native icon cache must be refreshed exactly once");
  write("desktop/resources/icon.icns", "new release icon");
  assert.equal(brandDevElectron({ root, platform: "darwin", run }), true);
  assert.equal(readFileSync(path.join(root, target), "utf8"), "new release icon");
  assert.equal(signs(), 2);
  assert.equal(registrations(), 2);
});

test("invalid signatures are repaired even when names and icon already match", (t) => {
  const { root, run, signs, invalidate } = brandFixture(t);
  brandDevElectron({ root, platform: "darwin", run });
  invalidate();
  assert.equal(brandDevElectron({ root, platform: "darwin", run }), true);
  assert.equal(signs(), 2);
  assert.throws(() => brandDevElectron({ root, platform: "darwin", run: (command, args, options) => command === "codesign" ? { status: 1 } : run(command, args, options) }), /codesign failed/);
});

test("Windows and Linux do not mutate the macOS Electron bundle", (t) => {
  const { root } = fixture(t);
  const run = () => assert.fail("native branding command must not run");
  for (const platform of ["win32", "linux"]) assert.equal(brandDevElectron({ root, platform, run }), false);
});
