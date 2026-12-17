#!/usr/bin/env bash
# 下载并解压固定版本的 Windows FFmpeg/ffprobe（Gyan 9.0.2 full build，GPLv3）。
# 优先从 GyanD/codexffmpeg GitHub release 9.0.2 资产下载（与 gyan.dev 发布包 SHA-256 一致），
# 失败时回退 gyan.dev；下载带超时/低速中止，校验通过后原子写入缓存。
# 用法：bash scripts/fetch-ffmpeg.sh [out_dir]
# 环境变量：
#   FFMPEG_ARCHIVE_ZIP  使用本地 7z（离线构建）
#   FFMPEG_RUNTIME_OUT  输出目录（默认 desktop/build/core）
#   FFMPEG_ARCHIVE_URL / FFMPEG_ARCHIVE_FALLBACK_URL / FFMPEG_ARCHIVE_SHA256  覆盖内置来源/校验值（仅测试用）
#   FFMPEG_CACHE_DIR  覆盖缓存目录（仅测试用）
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
version="9.0.2"
default_primary_url="https://github.com/GyanD/codexffmpeg/releases/download/${version}/ffmpeg-${version}-full_build.7z"
default_fallback_url="https://www.gyan.dev/ffmpeg/builds/packages/ffmpeg-${version}-full_build.7z"
sha256="${FFMPEG_ARCHIVE_SHA256:-f0e46253c70dfe902bac915dfb4224f0cf1b7c6eeab9da2ccc9a5581f9a71b13}"
out="${1:-${FFMPEG_RUNTIME_OUT:-$root/desktop/build/core}}"
cache_dir="${FFMPEG_CACHE_DIR:-$root/desktop/build/.cache/ffmpeg}"
archive="${FFMPEG_ARCHIVE_ZIP:-$cache_dir/ffmpeg-release-full.7z}"
archive_dir="$(dirname "$archive")"
extract_dir="$archive_dir/extract"

if [ -n "${FFMPEG_ARCHIVE_FALLBACK_URL:-}" ]; then
  candidates=("${FFMPEG_ARCHIVE_URL:-$default_primary_url}" "$FFMPEG_ARCHIVE_FALLBACK_URL")
elif [ -n "${FFMPEG_ARCHIVE_URL:-}" ]; then
  candidates=("$FFMPEG_ARCHIVE_URL")
else
  candidates=("$default_primary_url" "$default_fallback_url")
fi

hash_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    python3 - "$1" <<'PY'
import hashlib, sys
h = hashlib.sha256()
with open(sys.argv[1], "rb") as f:
    for chunk in iter(lambda: f.read(1024 * 1024), b""):
        h.update(chunk)
print(h.hexdigest())
PY
  fi
}

download_archive() {
  curl -fL \
    --retry 2 --retry-delay 2 --retry-connrefused \
    --connect-timeout 20 \
    --speed-limit 16384 --speed-time 60 \
    --max-time 600 \
    -o "$2" "$1"
}

mkdir -p "$cache_dir" "$archive_dir" "$out"

tmp_archive=""
cleanup() {
  if [ -n "$tmp_archive" ]; then
    rm -f "$tmp_archive"
  fi
}
trap cleanup EXIT

actual=""
source_url=""
if [ -f "$archive" ]; then
  actual=$(hash_file "$archive")
  if [ "$actual" = "$sha256" ]; then
    source_url="cache:$archive"
    echo "[ffmpeg] use cached $archive (sha256=$actual)"
  elif [ -n "${FFMPEG_ARCHIVE_ZIP:-}" ]; then
    echo "[ffmpeg] SHA-256 mismatch for local archive $archive: $actual != $sha256" >&2
    exit 1
  else
    echo "[ffmpeg] WARN: cached archive checksum mismatch, re-downloading: $archive" >&2
    rm -f "$archive"
    actual=""
  fi
fi

if [ -z "$actual" ]; then
  for url in "${candidates[@]}"; do
    echo "[ffmpeg] download $url"
    tmp_archive="${archive}.part.$$"
    rm -f "$tmp_archive"
    if ! download_archive "$url" "$tmp_archive"; then
      echo "[ffmpeg] WARN: download failed: $url" >&2
      rm -f "$tmp_archive"
      tmp_archive=""
      continue
    fi
    candidate_sha=$(hash_file "$tmp_archive")
    if [ "$candidate_sha" != "$sha256" ]; then
      echo "[ffmpeg] WARN: SHA-256 mismatch from $url: $candidate_sha != $sha256" >&2
      rm -f "$tmp_archive"
      tmp_archive=""
      continue
    fi
    mv -f "$tmp_archive" "$archive"
    tmp_archive=""
    actual="$candidate_sha"
    source_url="$url"
    break
  done
  if [ -z "$actual" ]; then
    echo "[ffmpeg] 无法下载或校验固定的 FFmpeg ${version} 归档（sha256=$sha256）" >&2
    exit 1
  fi
fi

rm -rf "$extract_dir"
mkdir -p "$extract_dir"

case "$(uname -s)" in
  MINGW* | MSYS* | CYGWIN*)
    tar_bin="${TAR_BIN:-/c/Windows/System32/tar.exe}"
    ;;
  *)
    tar_bin="${TAR_BIN:-tar}"
    ;;
esac
if [ ! -x "$tar_bin" ] && ! command -v "$tar_bin" >/dev/null 2>&1; then
  echo "[ffmpeg] 找不到可用的 tar（需要支持 7z；Windows 使用 System32\\tar.exe）" >&2
  exit 1
fi

echo "[ffmpeg] extract -> $extract_dir"
"$tar_bin" -xf "$archive" -C "$extract_dir"

find_tool() {
  find "$extract_dir" -type f -name "$1" -print -quit
}
ffmpeg_src=$(find_tool "ffmpeg.exe")
ffprobe_src=$(find_tool "ffprobe.exe")
if [ -z "$ffmpeg_src" ] || [ -z "$ffprobe_src" ]; then
  ffmpeg_src=$(find_tool "ffmpeg")
  ffprobe_src=$(find_tool "ffprobe")
fi
if [ -z "$ffmpeg_src" ] || [ -z "$ffprobe_src" ]; then
  echo "[ffmpeg] 解压后未找到 ffmpeg/ffprobe" >&2
  exit 1
fi

cp -f "$ffmpeg_src" "$out/ffmpeg.exe"
cp -f "$ffprobe_src" "$out/ffprobe.exe"
chmod +x "$out/ffmpeg.exe" "$out/ffprobe.exe" 2>/dev/null || true

# 保留许可/来源信息，便于分发时展示 GPLv3 义务。
license_src=$(find "$extract_dir" -maxdepth 4 -type f \( -iname 'LICENSE.txt' -o -iname 'LICENSE' \) -print -quit)
if [ -n "$license_src" ]; then
  cp -f "$license_src" "$out/FFMPEG-LICENSE.txt"
fi

cat >"$out/FFMPEG-NOTICE.txt" <<EOF
FFmpeg ${version} full build (Gyan builds, GPLv3)
Source: ${source_url}
SHA-256: ${sha256}
License: GPLv3 (build configured with --enable-gpl --enable-version3)
FFmpeg is a separate executable; see FFmpeg source and FFMPEG-LICENSE.txt.
EOF

echo "[ffmpeg] ready: $out/ffmpeg.exe, $out/ffprobe.exe"
