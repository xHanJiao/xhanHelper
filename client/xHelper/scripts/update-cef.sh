#!/bin/bash
# CEF 升级一条龙（见 docs/design/mac-apps/browser-chromium-migration.md 10.1 / 10.4）
#
# 用法：
#   scripts/update-cef.sh                          # 升到 index 里最新的 stable
#   scripts/update-cef.sh 159.0.3                  # 指定版本（+hash+chromium- 段自动补全）
#   scripts/update-cef.sh 159.0.3+g1a2b3c4+chromium-159.0.8200.1   # 已经写全就直接用
#
# 它做四件事：回写 CEF_VERSION / CEF_VERSION_AT / CEF_CODECS_SHA256，跑 fetch-cef.sh 备好新版本产物，告诉你下一步。
# 不碰 .app（framework 由 ⌘B 的 Bundle CEF 增量重装）—— 手动装进正在跑的 app 只会让它下次启动崩。
#
# 新版本必须有对应的 codec 发布；查不到 release 或拿不到 sha256 时，在改任何版本文件之前退出。
#
# 升级后必做（少一步就等于没验）：
#   1. ⌘B 构建（重装 framework + 5 个 Helper）
#   2. scripts/cef-regression.sh
#   3. 人眼两项：谷歌登录输假邮箱、百度三站无验证码
set -euo pipefail

export PATH="/opt/homebrew/bin:/usr/local/bin:$PATH"

SRCROOT="$(cd "$(dirname "$0")/.." && pwd)"
CACHE_ROOT="${CEF_CACHE_DIR:-$HOME/Library/Caches/xhanHelper-cef}"
INDEX_URL="https://cef-builds.spotifycdn.com/index.json"
INDEX_CACHE="${CEF_INDEX_CACHE:-$CACHE_ROOT/index.json}"

log() { echo "[cef] $*"; }

# 从 GitHub API 取 codec 包的 sha256（release asset 的 digest 字段）。
# 这个函数失败时调用方还没改任何版本文件，直接退出是安全的。
manual_upgrade_hint() {
  echo "       手动升级：把 CEF_VERSION 改成目标版本、CEF_CODECS_SHA256 写成该包的 64 位 sha256，" >&2
  echo "       然后直接跑 scripts/fetch-cef.sh（它只读这两个文件下载并校验，不再查 GitHub API）" >&2
}

fetch_codec_sha() {
  local version="$1" tag asset_name api_json sha
  tag="engine-${version%%+*}-codecs"
  asset_name="cef_binary_${version}_macosarm64_minimal.tar.bz2"
  # 这行必须走 stderr：函数返回值是纯 SHA，stdout 被调用方用 $(...) 捕获
  echo "[cef] 查 codec release：$tag" >&2
  if ! api_json="$(curl -fsSL --retry 2 --retry-delay 2 -m 20 \
      -H 'Accept: application/vnd.github+json' \
      "https://api.github.com/repos/wink-browser/wink/releases/tags/$tag")"; then
    echo "error: [cef] 查不到 codec release $tag" >&2
    echo "       新版本可能还没有 codec 构建；403 则是 GitHub API 限流，稍后再试" >&2
    echo "       到 https://github.com/wink-browser/wink/releases 确认，或指定一个有 codec 包的版本" >&2
    manual_upgrade_hint
    exit 1
  fi
  if ! sha="$(printf '%s' "$api_json" | python3 -c '
import json, sys
want = sys.argv[1]
for a in json.load(sys.stdin).get("assets", []):
    if a.get("name") == want:
        d = a.get("digest") or ""
        print(d[7:] if d.startswith("sha256:") else d)
        break
' "$asset_name")"; then
    echo "error: [cef] 解析 GitHub release 失败（${tag}）" >&2
    exit 1
  fi
  if ! [[ "$sha" =~ ^[0-9a-f]{64}$ ]]; then
    echo "error: [cef] GitHub API 没给 $asset_name 的 sha256 digest" >&2
    manual_upgrade_hint
    exit 1
  fi
  printf '%s\n' "$sha"
}

CURRENT="$(tr -d '[:space:]' < "$SRCROOT/CEF_VERSION")"
CURRENT_AT=""
if [ -f "$SRCROOT/CEF_VERSION_AT" ]; then
  CURRENT_AT="$(tr -d '[:space:]' < "$SRCROOT/CEF_VERSION_AT")"
fi
CURRENT_SHA=""
if [ -f "$SRCROOT/CEF_CODECS_SHA256" ]; then
  CURRENT_SHA="$(tr -d '[:space:]' < "$SRCROOT/CEF_CODECS_SHA256")"
fi
# 手滑写坏时按缺失处理，让同版本路径能重新从 API 拉一次；否则 fetch-cef.sh 会一直让你"先跑 update"
if ! [[ "$CURRENT_SHA" =~ ^[0-9a-f]{64}$ ]]; then
  if [ -n "$CURRENT_SHA" ]; then
    echo "[cef] CEF_CODECS_SHA256 不是 64 位 sha256，按缺失处理" >&2
  fi
  CURRENT_SHA=""
fi
ARG="${1:-}"

# ── 版本解析：版本号能自己补全就不拉 index；新版本的 codec SHA 仍要联网查（见 fetch_codec_sha）
if [[ "$ARG" == *"+chromium-"* ]]; then
  NEW="$ARG"
else
  if [ -f "$INDEX_CACHE" ] && [ -n "$(find "$INDEX_CACHE" -mmin -1440 2>/dev/null)" ]; then
    log "用 24h 内的 index 缓存"
  else
    mkdir -p "$(dirname "$INDEX_CACHE")"
    log "拉 index.json"
    curl -fsSL --retry 2 -m 20 -o "$INDEX_CACHE.part.$$" "$INDEX_URL"
    mv -f "$INDEX_CACHE.part.$$" "$INDEX_CACHE"
  fi
  NEW="$(python3 - "$INDEX_CACHE" "$ARG" <<'PY'
import json, sys
path, want = sys.argv[1], sys.argv[2]
vs = [v for v in json.load(open(path))["macosarm64"]["versions"] if v.get("channel") == "stable"]
if want:
    hit = [v for v in vs if v["cef_version"] == want
           or v["cef_version"].startswith(want + ".")
           or v["cef_version"].startswith(want + "+")]
    if not hit:
        sys.exit("index 里没有匹配 %r 的 stable 版本（写全 x.y.z+gHASH+chromium-A.B.C.D 可跳过匹配）" % want)
    # 同前缀多命中取最新的
    print(max(hit, key=lambda v: tuple(int(n) for n in v["chromium_version"].split(".")))["cef_version"])
else:
    print(max(vs, key=lambda v: tuple(int(n) for n in v["chromium_version"].split(".")))["cef_version"])
PY
)"
fi

[ -n "$NEW" ] || { echo "error: [cef] 解析不出目标版本" >&2; exit 1; }

# 升级前先确认目标版本有 codec 发布，并拿到 SHA。这一步在改任何版本文件之前：
# 查不到就退出，仓库仍停在旧版本，不会留下"版本新、SHA 旧"的脏状态。
if [ "$NEW" != "$CURRENT" ] || [ -z "$CURRENT_SHA" ]; then
  NEW_SHA="$(fetch_codec_sha "$NEW")"
else
  NEW_SHA="$CURRENT_SHA"
fi

if [ "$NEW" = "$CURRENT" ]; then
  # 同一个版本不重写日期，否则"pin 于哪天"会被跑脚本这个动作污染
  if [ "$NEW_SHA" != "$CURRENT_SHA" ]; then
    printf '%s\n' "$NEW_SHA" > "$SRCROOT/CEF_CODECS_SHA256.tmp" && mv -f "$SRCROOT/CEF_CODECS_SHA256.tmp" "$SRCROOT/CEF_CODECS_SHA256"
    log "补齐 CEF_CODECS_SHA256"
  fi
  log "已经是 ${NEW}，只补齐缓存（不改版本文件）"
  "$SRCROOT/scripts/fetch-cef.sh"
  exit 0
fi

log "CEF_VERSION: ${CURRENT} → ${NEW}（codecs，sha256 ${NEW_SHA:0:12}…）"

# 降级要明说（多半是打错版本号或想回滚，别以为在升级）
NEW_CHROMIUM="${NEW#*+chromium-}"
CURRENT_CHROMIUM="${CURRENT#*+chromium-}"
if python3 -c 'import sys
a = [int(x) for x in sys.argv[1].split(".")]
b = [int(x) for x in sys.argv[2].split(".")]
sys.exit(0 if a < b else 1)' "$NEW_CHROMIUM" "$CURRENT_CHROMIUM" 2>/dev/null; then
  log "注意：这是降级（${CURRENT_CHROMIUM} → ${NEW_CHROMIUM}）"
fi

# 先落三个文件（fetch-cef.sh 按它们决定目录名和校验），失败再一起回滚：留下"版本新、SHA 旧"
# 的脏状态会让下一次构建莫名失败，而且没人知道是这次升级没跑完导致的
printf '%s\n' "$NEW_SHA" > "$SRCROOT/CEF_CODECS_SHA256.tmp" && mv -f "$SRCROOT/CEF_CODECS_SHA256.tmp" "$SRCROOT/CEF_CODECS_SHA256"
printf '%s\n' "$NEW" > "$SRCROOT/CEF_VERSION.tmp" && mv -f "$SRCROOT/CEF_VERSION.tmp" "$SRCROOT/CEF_VERSION"
date +%Y-%m-%d > "$SRCROOT/CEF_VERSION_AT.tmp" && mv -f "$SRCROOT/CEF_VERSION_AT.tmp" "$SRCROOT/CEF_VERSION_AT"

# 下载 / 编 wrapper / 编 Helper / 造 5 个 Helper.app / 切 current 软链，全在这里
if ! "$SRCROOT/scripts/fetch-cef.sh"; then
  printf '%s\n' "$CURRENT" > "$SRCROOT/CEF_VERSION"
  [ -n "$CURRENT_AT" ] && printf '%s\n' "$CURRENT_AT" > "$SRCROOT/CEF_VERSION_AT"
  if [ -n "$CURRENT_SHA" ]; then
    printf '%s\n' "$CURRENT_SHA" > "$SRCROOT/CEF_CODECS_SHA256"
  else
    rm -f "$SRCROOT/CEF_CODECS_SHA256"
  fi
  echo "error: [cef] fetch-cef.sh 失败，三个版本文件已回滚到 ${CURRENT}（半截缓存重跑本脚本会续传）" >&2
  exit 1
fi

log "产物就绪。接下来："
log "  1) ⌘B 构建（Bundle CEF 会按版本号重装 framework + Helper）"
log "  2) scripts/cef-regression.sh"
log "  3) 人眼：谷歌登录假邮箱、百度三站无验证码"
log "  4) scripts/check-cef-version.sh --strict 确认戳已更新"
