#!/usr/bin/env bash
# 下载最新 flashserver 网关二进制（aodianyun/flashcli releases/latest）。
# 构建时解析「最新」release，并记录解析出的 tag + SHA-256 到 flashserver-version.json，
# 保证「带上最新版」的同时可追溯。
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

api_base="${FLASHCLI_API_BASE:-https://api.github.com/repos/aodianyun/flashcli/releases/latest}"
dl_base="${FLASHCLI_DL_BASE:-https://github.com/aodianyun/flashcli/releases/download}"

echo "[flashserver] query latest release: $api_base"
release_json=$(curl -fsSL --retry 3 --connect-timeout 20 "$api_base" 2>/dev/null || true)
if [ -z "$release_json" ]; then
  echo "[flashserver] 无法访问 releases API（$api_base）" >&2
  exit 1
fi

# 解析 latest：tag_name + 目标资产 URL + sha256sums 资产 URL。
parsed=$(printf '%s' "$release_json" | python3 -c '
import json, sys
asset = sys.argv[1]
d = json.load(sys.stdin)
tag = d["tag_name"]
url = sums = ""
for a in d["assets"]:
    if a["name"] == asset:
        url = a["browser_download_url"]
    elif a["name"] == "sha256sums.txt":
        sums = a["browser_download_url"]
print(tag)
print(url or "")
print(sums or "")
' "$asset")

tag=$(printf '%s\n' "$parsed" | awk 'NR==1')
url=$(printf '%s\n' "$parsed" | awk 'NR==2')
sums_url=$(printf '%s\n' "$parsed" | awk 'NR==3')

if [ -z "$tag" ] || [ -z "$url" ] || [ -z "$sums_url" ]; then
  echo "[flashserver] latest release 缺少 $asset 或 sha256sums.txt（tag=$tag url=$url sums=$sums_url）" >&2
  exit 1
fi
echo "[flashserver] latest tag=$tag asset=$asset"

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
expected=$(awk -v name="$asset" '$2 == name { print $1 }' "$sums_cache")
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
  "source": "$url"
}
EOF

echo "[flashserver] ready: $dest ($tag, sha256=$expected)"
