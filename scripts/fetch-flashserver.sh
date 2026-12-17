#!/usr/bin/env bash
# 下载最新 flashserver 网关二进制（aodianyun/flashcli releases/latest）。
# 构建时解析「最新」release，并记录解析出的 tag + SHA-256 到 flashserver-version.json，
# 保证「带上最新版」的同时可追溯。
#
# 2026-12-08 起上游把 Linux 资源改为 flashserver-embed-<target>.tar.gz
# （payload/flashserver + setup/CLI）；脚本优先使用旧版单文件
# flashserver-linux-amd64，缺失时自动回退到 embed 包并保留完整安装目录。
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

asset=""
embed_asset=""
embed_dir=""
case "$target" in
  linux-amd64)
    asset="flashserver-linux-amd64"
    embed_asset="flashserver-embed-linux-amd64.tar.gz"
    embed_dir="flashserver-embed-linux-amd64"
    ;;
  linux-arm64)
    asset="flashserver-linux-arm64"
    embed_asset="flashserver-embed-linux-arm64.tar.gz"
    embed_dir="flashserver-embed-linux-arm64"
    ;;
  win32-x64)
    asset="flashcli-desktop-setup-windows-amd64.exe"
    ;;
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

# 解析：按新到旧取第一个同时提供（旧单文件 或 embed 包）与 sha256sums 的 release。
# 最新 release 已改用 embed 包（Linux）时优先用 embed；都缺才回退更旧 release 并告警。
parsed=$(printf '%s' "$release_json" | python3 -c '
import json, sys
legacy, embed = sys.argv[1], sys.argv[2]
data = json.load(sys.stdin)
releases = data if isinstance(data, list) else [data]
first_tag = releases[0].get("tag_name", "") if releases else ""
tag = url = embed_url = sums = available = ""
for d in releases:
    assets = {a.get("name"): a.get("browser_download_url") for a in d.get("assets", [])}
    if "sha256sums.txt" not in assets:
        continue
    if legacy in assets:
        tag = d.get("tag_name", ""); url = assets[legacy]; sums = assets["sha256sums.txt"]; break
    if embed and embed in assets:
        tag = d.get("tag_name", ""); embed_url = assets[embed]; sums = assets["sha256sums.txt"]; break
    if not available:
        available = ",".join(sorted(assets))
print(tag)
print(url or "")
print(embed_url or "")
print(sums or "")
print(first_tag)
print(available)
' "$asset" "$embed_asset")

tag=$(printf '%s\n' "$parsed" | awk 'NR==1')
url=$(printf '%s\n' "$parsed" | awk 'NR==2')
embed_url=$(printf '%s\n' "$parsed" | awk 'NR==3')
sums_url=$(printf '%s\n' "$parsed" | awk 'NR==4')
latest_tag=$(printf '%s\n' "$parsed" | awk 'NR==5')
available=$(printf '%s\n' "$parsed" | awk 'NR==6')

if [ -z "$tag" ] || [ -z "$sums_url" ]; then
  echo "[flashserver] 未找到提供目标资产与 sha256sums.txt 的 release（asset=$asset embed=${embed_asset:-}）" >&2
  exit 1
fi
fallback=false
if [ -n "$latest_tag" ] && [ "$latest_tag" != "$tag" ]; then
  fallback=true
  echo "[flashserver] WARN: latest release $latest_tag 不提供目标资产，回退到 $tag" >&2
fi
echo "[flashserver] selected tag=$tag (latest=$latest_tag fallback=$fallback)"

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

# 旧版单文件优先；上游已切换 embed 包时自动回退。
if [ -n "$url" ]; then
  expected=$(awk -v name="$asset" '{ n=$2; sub(/^\*/, "", n); if (n == name) print $1 }' "$sums_cache")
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
  "layout": "binary",
  "latest_tag": "$latest_tag",
  "fallback": $fallback
}
EOF

  echo "[flashserver] ready: $dest ($tag, sha256=$expected)"
  exit 0
fi

if [ -z "$embed_url" ]; then
  echo "[flashserver] latest release 缺少 $asset 和 ${embed_asset:-embed 包}（tag=$tag）" >&2
  echo "[flashserver] 可用资产: $available" >&2
  exit 1
fi

embed_expected=$(awk -v name="$embed_asset" '{ n=$2; sub(/^\*/, "", n); if (n == name) print $1 }' "$sums_cache")
if [ -z "$embed_expected" ]; then
  echo "[flashserver] sha256sums.txt 未包含 $embed_asset" >&2
  exit 1
fi
embed_cache="$cache_dir/$embed_asset"
need_download=1
if [ -f "$embed_cache" ] && [ "$(hash_file "$embed_cache")" = "$embed_expected" ]; then
  need_download=0
fi
if [ "$need_download" = "1" ]; then
  echo "[flashserver] download $embed_url"
  curl -fL --retry 3 --connect-timeout 20 "$embed_url" -o "$embed_cache"
fi
actual=$(hash_file "$embed_cache")
if [ "$actual" != "$embed_expected" ]; then
  echo "[flashserver] SHA-256 mismatch for $embed_asset: $actual != $embed_expected" >&2
  exit 1
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/yaomu-flashserver.XXXXXX")
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT
tar -xzf "$embed_cache" -C "$tmp"
if [ ! -x "$tmp/$embed_dir/payload/flashserver" ]; then
  echo "[flashserver] embed 包缺少 payload/flashserver: $embed_asset" >&2
  exit 1
fi

# 完整保留上游安装目录（setup/CLI/UI），同时满足旧资源名。
rm -rf "$out/$embed_dir"
cp -a "$tmp/$embed_dir" "$out/$embed_dir"
dest="$out/$asset"
cp -f "$tmp/$embed_dir/payload/flashserver" "$dest"
chmod +x "$dest" 2>/dev/null || true
binary_sha=$(hash_file "$dest")

cat >"$out/flashserver-version.json" <<EOF
{
  "tag": "$tag",
  "asset": "$embed_asset",
  "sha256": "$embed_expected",
  "source": "$embed_url",
  "layout": "embed",
  "binary": "payload/flashserver",
  "binary_sha256": "$binary_sha",
  "bundle_dir": "$embed_dir",
  "latest_tag": "$latest_tag",
  "fallback": $fallback
}
EOF

echo "[flashserver] ready: $dest ($tag, embed sha256=$embed_expected)"
