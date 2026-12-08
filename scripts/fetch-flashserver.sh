#!/usr/bin/env bash
# 下载 flashserver 网关二进制（aodianyun/flashcli releases）。
# 优先使用最新 release；若最新 release 不再提供目标单文件资产（例如上游改为
# flashserver-embed-*.tar.gz），回退到最近一个仍提供该资产的 release。
# 构建时记录解析出的 tag + SHA-256 到 flashserver-version.json，保证可追溯。
#
# 用法：bash scripts/fetch-flashserver.sh --target <linux-amd64|linux-arm64> [--out <dir>]
# 环境变量（仅测试用）：
#   FLASHCLI_API_BASE  覆盖 releases API 地址
#   FLASHCLI_DL_BASE   覆盖下载源前缀
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
target=""
out="$root/desktop/build/core"

while [ $# -gt 0 ]; do
  case "$1" in
    --target) target="${2:-}"; shift 2 ;;
    --out) out="${2:-}"; shift 2 ;;
    -h|--help)
      echo "usage: $0 --target <linux-amd64|linux-arm64> [--out <dir>]"
      exit 0
      ;;
    *) echo "[flashserver] unknown argument: $1" >&2; exit 2 ;;
  esac
done

case "$target" in
  linux-amd64) asset="flashserver-linux-amd64" ;;
  linux-arm64) asset="flashserver-linux-arm64" ;;
  win32-x64) asset="flashcli-desktop-setup-windows-amd64.exe" ;;
  *)
    echo "[flashserver] unsupported target: ${target:-<empty>}（支持 linux-amd64/linux-arm64/win32-x64）" >&2
    exit 2
    ;;
esac

api_base="${FLASHCLI_API_BASE:-https://api.github.com/repos/aodianyun/flashcli/releases?per_page=100}"
dl_base="${FLASHCLI_DL_BASE:-https://github.com/aodianyun/flashcli/releases/download}"

echo "[flashserver] query releases: $api_base"
release_json=$(curl -fsSL --retry 3 --connect-timeout 20 "$api_base" 2>/dev/null || true)
if [ -z "$release_json" ]; then
  echo "[flashserver] 无法访问 releases API（$api_base）" >&2
  exit 1
fi

# 解析：取第一个同时包含目标资产与 sha256sums 的 release（API 列表按新到旧）。
parsed=$(printf '%s' "$release_json" | python3 -c '
import json, sys
asset = sys.argv[1]
data = json.load(sys.stdin)
releases = data if isinstance(data, list) else [data]
first_tag = releases[0].get("tag_name", "") if releases else ""
tag = url = sums = ""
for d in releases:
    assets = {a.get("name"): a.get("browser_download_url") for a in d.get("assets", [])}
    if asset in assets and "sha256sums.txt" in assets:
        tag = d.get("tag_name", "")
        url = assets[asset]
        sums = assets["sha256sums.txt"]
        break
print(tag)
print(url or "")
print(sums or "")
print(first_tag)
' "$asset")

tag=$(printf '%s\n' "$parsed" | awk 'NR==1')
url=$(printf '%s\n' "$parsed" | awk 'NR==2')
sums_url=$(printf '%s\n' "$parsed" | awk 'NR==3')
latest_tag=$(printf '%s\n' "$parsed" | awk 'NR==4')

if [ -z "$tag" ] || [ -z "$url" ] || [ -z "$sums_url" ]; then
  echo "[flashserver] 未找到包含 $asset 与 sha256sums.txt 的 release" >&2
  exit 1
fi
echo "[flashserver] selected tag=$tag asset=$asset"
fallback=false
if [ -n "$latest_tag" ] && [ "$latest_tag" != "$tag" ]; then
  fallback=true
  echo "[flashserver] WARN: latest release $latest_tag 不再提供 ${asset}，回退到 $tag" >&2
fi

mkdir -p "$out"
cache_dir="$root/desktop/build/.cache/flashserver"
mkdir -p "$cache_dir"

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

sums_cache="$cache_dir/sha256sums.txt"
# 每次构建都重新拉最新 sha256sums.txt（很小）；否则旧缓存会让「最新版」停在缓存那次。
curl -fL --retry 3 --connect-timeout 20 "$sums_url" -o "$sums_cache"
expected=$(awk -v name="$asset" '
  {
    file = $2
    sub(/^\*/, "", file)
    if (file == name) { print $1; exit }
  }
' "$sums_cache")
if [ -z "$expected" ]; then
  echo "[flashserver] sha256sums.txt 未包含 $asset" >&2
  exit 1
fi

bin_cache="$cache_dir/$asset"
need_download=1
if [ -f "$bin_cache" ] && [ "$(hash_file "$bin_cache")" = "$expected" ]; then
  need_download=0
fi
if [ "$need_download" = "1" ]; then
  echo "[flashserver] download $url"
  curl -fL --retry 3 --connect-timeout 20 "$url" -o "$bin_cache"
fi
actual=$(hash_file "$bin_cache")
if [ "$actual" != "$expected" ]; then
  echo "[flashserver] SHA-256 mismatch for $asset: $actual != $expected" >&2
  exit 1
fi

dest="$out/$asset"
cp -f "$bin_cache" "$dest"
chmod +x "$dest" 2>/dev/null || true

cat >"$out/flashserver-version.json" <<EOF
{
  "tag": "$tag",
  "asset": "$asset",
  "sha256": "$expected",
  "source": "$url",
  "latest_tag": "$latest_tag",
  "fallback": $fallback
}
EOF

echo "[flashserver] ready: $dest ($tag, sha256=$expected)"
