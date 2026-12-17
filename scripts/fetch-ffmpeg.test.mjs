import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const repoRoot = fileURLToPath(new URL("..", import.meta.url));
const scriptPath = path.join(repoRoot, "scripts", "fetch-ffmpeg.sh");
const scriptText = fs.readFileSync(scriptPath, "utf8");

const GOOD_PAYLOAD = "mock-ffmpeg-9.0.2-archive\n";
const GOOD_SHA = createHash("sha256").update(GOOD_PAYLOAD).digest("hex");

function writeExecutable(filePath, content) {
  fs.writeFileSync(filePath, content, { mode: 0o755 });
}

function setupFixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "yaomu-fetch-ffmpeg-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const binDir = path.join(root, "bin");
  const cacheDir = path.join(root, "cache");
  const outDir = path.join(root, "out");
  fs.mkdirSync(binDir, { recursive: true });
  fs.mkdirSync(cacheDir, { recursive: true });
  const goodArchive = path.join(root, "good.7z");
  fs.writeFileSync(goodArchive, GOOD_PAYLOAD);
  const curlLog = path.join(root, "curl.log");

  writeExecutable(
    path.join(binDir, "curl"),
    `#!/usr/bin/env bash
set -euo pipefail
dest=""
url=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then dest="$arg"; fi
  prev="$arg"
  url="$arg"
done
if [ -n "\${MOCK_CURL_LOG:-}" ]; then printf '%s\\n' "$url" >> "$MOCK_CURL_LOG"; fi
case "$url" in
  *fail*) exit 22 ;;
  *bad*) printf 'corrupted-payload' > "$dest"; exit 0 ;;
  *ok*) cp "$MOCK_GOOD_ARCHIVE" "$dest"; exit 0 ;;
  *) exit 7 ;;
esac
`,
  );

  writeExecutable(
    path.join(binDir, "tar"),
    `#!/usr/bin/env bash
set -euo pipefail
dest=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-C" ]; then dest="$arg"; fi
  prev="$arg"
done
[ -n "$dest" ]
mkdir -p "$dest/ffmpeg-9.0.2-full_build/bin"
printf 'ffmpeg' > "$dest/ffmpeg-9.0.2-full_build/bin/ffmpeg.exe"
printf 'ffprobe' > "$dest/ffmpeg-9.0.2-full_build/bin/ffprobe.exe"
printf 'GNU GENERAL PUBLIC LICENSE\\n' > "$dest/ffmpeg-9.0.2-full_build/LICENSE.txt"
`,
  );

  const archivePath = path.join(cacheDir, "ffmpeg-release-full.7z");
  const env = {
    ...process.env,
    PATH: `${binDir}:${process.env.PATH}`,
    MOCK_GOOD_ARCHIVE: goodArchive,
    MOCK_CURL_LOG: curlLog,
    TAR_BIN: path.join(binDir, "tar"),
    FFMPEG_CACHE_DIR: cacheDir,
    FFMPEG_ARCHIVE_SHA256: GOOD_SHA,
  };

  function run(overrides = {}) {
    return spawnSync("bash", [scriptPath, outDir], {
      env: { ...env, ...overrides },
      encoding: "utf8",
    });
  }

  return { root, cacheDir, outDir, goodArchive, curlLog, archivePath, run };
}

test("default Windows FFmpeg source prefers GyanD GitHub release with pinned 9.0.2 digest", () => {
  assert.match(
    scriptText,
    /https:\/\/github\.com\/GyanD\/codexffmpeg\/releases\/download\/\$\{version\}\/ffmpeg-\$\{version\}-full_build\.7z/,
  );
  assert.match(scriptText, /https:\/\/www\.gyan\.dev\/ffmpeg\/builds\/packages\/ffmpeg-\$\{version\}-full_build\.7z/);
  assert.match(scriptText, /f0e46253c70dfe902bac915dfb4224f0cf1b7c6eeab9da2ccc9a5581f9a71b13/);
});

test("downloads with checksum validation and falls back when primary fails", (t) => {
  const f = setupFixture(t);
  const result = f.run({
    FFMPEG_ARCHIVE_URL: "https://mirror.example/fail-primary",
    FFMPEG_ARCHIVE_FALLBACK_URL: "https://mirror.example/ok-fallback",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /download failed: https:\/\/mirror\.example\/fail-primary/);
  assert.equal(fs.readFileSync(path.join(f.outDir, "ffmpeg.exe"), "utf8"), "ffmpeg");
  assert.equal(fs.readFileSync(path.join(f.outDir, "ffprobe.exe"), "utf8"), "ffprobe");
  assert.equal(fs.readFileSync(f.archivePath, "utf8"), GOOD_PAYLOAD);
  const notice = fs.readFileSync(path.join(f.outDir, "FFMPEG-NOTICE.txt"), "utf8");
  assert.match(notice, /Source: https:\/\/mirror\.example\/ok-fallback/);
  assert.match(notice, new RegExp(GOOD_SHA));
  assert.deepEqual(
    fs.readdirSync(f.cacheDir).filter((name) => name.includes(".part.")),
    [],
  );
});

test("rejects a checksum mismatch from one source and falls back to the next", (t) => {
  const f = setupFixture(t);
  const result = f.run({
    FFMPEG_ARCHIVE_URL: "https://mirror.example/bad-checksum",
    FFMPEG_ARCHIVE_FALLBACK_URL: "https://mirror.example/ok-fallback",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /SHA-256 mismatch from https:\/\/mirror\.example\/bad-checksum/);
  const notice = fs.readFileSync(path.join(f.outDir, "FFMPEG-NOTICE.txt"), "utf8");
  assert.match(notice, /Source: https:\/\/mirror\.example\/ok-fallback/);
});

test("reuses a verified cached archive without downloading", (t) => {
  const f = setupFixture(t);
  fs.writeFileSync(f.archivePath, GOOD_PAYLOAD);
  const result = f.run({
    FFMPEG_ARCHIVE_URL: "https://mirror.example/fail-primary",
    FFMPEG_ARCHIVE_FALLBACK_URL: "https://mirror.example/fail-fallback",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(fs.existsSync(f.curlLog), false);
  const notice = fs.readFileSync(path.join(f.outDir, "FFMPEG-NOTICE.txt"), "utf8");
  assert.match(notice, new RegExp(`Source: cache:${f.archivePath.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`));
});

test("replaces a corrupted cached archive instead of failing permanently", (t) => {
  const f = setupFixture(t);
  fs.writeFileSync(f.archivePath, "corrupted-cache");
  const result = f.run({
    FFMPEG_ARCHIVE_URL: "https://mirror.example/ok-primary",
    FFMPEG_ARCHIVE_FALLBACK_URL: "https://mirror.example/fail-fallback",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /cached archive checksum mismatch, re-downloading/);
  assert.equal(fs.readFileSync(f.archivePath, "utf8"), GOOD_PAYLOAD);
});

test("fails after all sources fail and leaves no partial archive", (t) => {
  const f = setupFixture(t);
  const result = f.run({
    FFMPEG_ARCHIVE_URL: "https://mirror.example/fail-primary",
    FFMPEG_ARCHIVE_FALLBACK_URL: "https://mirror.example/fail-fallback",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /无法下载或校验固定的 FFmpeg 9\.0\.2 归档/);
  assert.equal(fs.existsSync(f.archivePath), false);
  assert.equal(fs.existsSync(path.join(f.outDir, "ffmpeg.exe")), false);
  assert.deepEqual(
    fs.readdirSync(f.cacheDir).filter((name) => name.includes(".part.")),
    [],
  );
});

test("fails fast when an explicit local archive has the wrong checksum and keeps it intact", (t) => {
  const f = setupFixture(t);
  const localArchive = path.join(f.root, "local.7z");
  fs.writeFileSync(localArchive, "local-corrupt");
  const result = f.run({
    FFMPEG_ARCHIVE_ZIP: localArchive,
    FFMPEG_ARCHIVE_URL: "https://mirror.example/ok-primary",
    FFMPEG_ARCHIVE_FALLBACK_URL: "https://mirror.example/ok-fallback",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /SHA-256 mismatch for local archive/);
  assert.equal(fs.readFileSync(localArchive, "utf8"), "local-corrupt");
});
