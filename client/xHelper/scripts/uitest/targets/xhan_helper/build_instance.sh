#!/bin/bash
# 构建 / 启动一个测试实例（一个 slug = 一个实例）。
#
#   scripts/uitest/targets/xhan_helper/build_instance.sh <slug> [--launch] [--bridge] [--force-backend] [--remote-server] [--reuse APP]
#
# 做的事（见 docs/design/mac-apps/browser-uitest-harness/design.md 第 4 节）：
#   1. 临时写 client/xHelper/Local.override.xcconfig（bundle id 后缀 .<slug>，gitignored），退出时还原
#   2. 共享 SwiftPM 缓存（首次从已有 DerivedData 复制）
#   3. xcodebuild（固定 DerivedData、不 clean、SKIP_BUNDLE_BACKEND）
#   4. 后端产物缺失/过期时才跑 bundle-backend.sh，然后重签 app
#   5. 写 .opencode/uitest/instances/<slug>.json
#   6. --launch：后台启动（不抢前台），恢复原前台 App
#
#   --remote-server  启动时加 --test-remote-server：连外部 dev 服务器，不起内嵌后端。
#   --reuse APP      复用已构建/已克隆的 app，跳过构建流程（协调器 slot 用）。
set -euo pipefail

SLUG=""
LAUNCH=0
BRIDGE=0
FORCE_BACKEND=0
REMOTE=0
REUSE=""
for arg in "$@"; do
  case "$arg" in
    --launch) LAUNCH=1 ;;
    --bridge) BRIDGE=1 ;;
    --force-backend) FORCE_BACKEND=1 ;;
    --remote-server) REMOTE=1 ;;
    --reuse) REUSE="__next__" ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    -*) echo "error: 未知参数 $arg" >&2; exit 2 ;;
    *)
      if [ "$REUSE" = "__next__" ]; then
        REUSE="$arg"
      else
        [ -z "$SLUG" ] || { echo "error: 只能给一个 slug" >&2; exit 2; }
        SLUG="$arg"
      fi
      ;;
  esac
done
[ -n "$SLUG" ] || { echo "usage: $0 <slug> [--launch] [--bridge] [--force-backend] [--remote-server] [--reuse APP]" >&2; exit 2; }
[ "$REUSE" != "__next__" ] || { echo "error: --reuse 需要 app 路径" >&2; exit 2; }
[[ "$SLUG" =~ ^[a-z0-9][a-z0-9-]{0,19}$ ]] || {
  echo "error: slug 只允许小写字母/数字/连字符，最长 20：$SLUG" >&2
  exit 2
}

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../../../../.." && pwd)"
CACHE="${XHAN_UITEST_CACHE:-$HOME/Library/Caches/xhanHelper-uitest}"
SPM="$CACHE/SourcePackages"
LOCKS="$SCRIPT_DIR/../../drivers/locks.py"
export XHAN_UITEST_LOCK_DIR="${XHAN_UITEST_LOCK_DIR:-$HOME/Library/Caches/xhanHelper-uitest/locks}"
mkdir -p "$CACHE"

# 协调器 slot：复用已构建/已克隆的 app，跳过整套构建链（不碰 override / DerivedData）。
if [ -n "$REUSE" ]; then
  APP="$REUSE"
else

# 全局构建锁（xcodebuild 串行；同一份 build database 不支持并发写）
if [ "${XHAN_BUILD_LOCKED:-0}" != "1" ]; then
  exec python3 "$LOCKS" run build -- env XHAN_BUILD_LOCKED=1 "$0" "$@"
fi

# 1. 实例 xcconfig（本机文件；整个文件由脚本管理）
#    必须还原：否则之后 Xcode 的 Debug 构建会一直沿用测试实例的 bundle id。
#    SIGKILL 不会触发 trap；override_state.py 把「非脚本管理的原文件」备份到固定路径，
#    下一次运行能自愈，不把残留当用户文件再备份一次（见 design.md §12）。
OVERRIDE="$ROOT/client/xHelper/Local.override.xcconfig"
OVERRIDE_BACKUP="$ROOT/.opencode/uitest/override-backup.xcconfig"
RESTORED=0
restore_override() {
  trap - EXIT INT TERM HUP
  [ "$RESTORED" = "1" ] && return
  RESTORED=1
  python3 "$SCRIPT_DIR/override_state.py" end --override "$OVERRIDE" --backup "$OVERRIDE_BACKUP" \
    || echo "warning: 还原 Local.override.xcconfig 失败：$OVERRIDE" >&2
}
trap restore_override EXIT
trap 'restore_override; exit 130' INT
trap 'restore_override; exit 143' TERM
trap 'restore_override; exit 129' HUP
python3 "$SCRIPT_DIR/override_state.py" begin \
  --override "$OVERRIDE" --backup "$OVERRIDE_BACKUP" --slug "$SLUG"

# 2. SwiftPM 共享缓存
if [ ! -d "$SPM/checkouts" ]; then
  SRC=""
  for d in "$HOME"/Library/Developer/Xcode/DerivedData/xHelper-*/SourcePackages; do
    if [ -d "$d/checkouts" ]; then SRC="$d"; break; fi
  done
  [ -n "$SRC" ] || {
    echo "error: 找不到可复用的 SourcePackages；先用 Xcode 构建一次，或手工准备 $SPM" >&2
    exit 3
  }
  echo "==> 首次复制 SwiftPM 缓存：$SRC → $SPM"
  cp -R "$SRC" "$SPM"
fi

# DerivedData 固定在本 worktree 的 .opencode 下：删 worktree / uitest-clean 就能一起带走，
# 不再在 ~/Library/Developer/Xcode/DerivedData 里按每个 worktree 堆一份。
XCODE=(xcodebuild -project "$ROOT/client/xHelper/xHelper.xcodeproj" -scheme xHelperMac
  -configuration Debug -destination 'platform=macOS,arch=arm64'
  -derivedDataPath "$ROOT/.opencode/uitest/DerivedData"
  -disableAutomaticPackageResolution -clonedSourcePackagesDirPath "$SPM")
# 小内存机器限制并发编译任务，避免 Swift 编译 swapout 尖峰（XHAN_UITEST_XCODE_JOBS 可覆盖）。
JOBS=$(python3 "$SCRIPT_DIR/build_settings.py" jobs)

# 3. 构建
START=$(date +%s)
"${XCODE[@]}" -jobs "$JOBS" -quiet SKIP_BUNDLE_BACKEND=1 build
echo "==> 构建完成：$(( $(date +%s) - START ))s"

# -showBuildSettings 是第二次 xcodebuild 启动（约 4s）。产物路径只跟工程路径和
# project.pbxproj 有关，缓存下来；路径不在了（清过 DerivedData / 改过产物名）再回查。
SETTINGS_CACHE="$CACHE/settings"
if CACHED_SETTINGS=$(python3 "$SCRIPT_DIR/build_settings.py" get \
  --root "$ROOT" --cache "$SETTINGS_CACHE"); then
  APP_DIR=$(printf '%s\n' "$CACHED_SETTINGS" | sed -n '1p')
  APP_NAME=$(printf '%s\n' "$CACHED_SETTINGS" | sed -n '2p')
else
  SETTINGS=$("${XCODE[@]}" -showBuildSettings 2>/dev/null)
  APP_DIR=$(printf '%s\n' "$SETTINGS" | sed -n 's/^ *TARGET_BUILD_DIR = //p' | head -1)
  APP_NAME=$(printf '%s\n' "$SETTINGS" | sed -n 's/^ *WRAPPER_NAME = //p' | head -1)
  [ -n "$APP_DIR" ] && [ -n "$APP_NAME" ] \
    || { echo "error: 读不到 TARGET_BUILD_DIR / WRAPPER_NAME" >&2; exit 4; }
  # 缓存只省时间，写不进去不能挡构建。
  python3 "$SCRIPT_DIR/build_settings.py" put --root "$ROOT" --cache "$SETTINGS_CACHE" \
    --app-dir "$APP_DIR" --app-name "$APP_NAME" \
    || echo "warning: 写 build settings 缓存失败（不影响构建）" >&2
fi
APP="$APP_DIR/$APP_NAME"
[ -x "$APP/Contents/MacOS/xhanHelper" ] || { echo "error: 找不到构建产物：$APP" >&2; exit 4; }
# 与 targets/xhan_helper/config.py 的 APP_NAME/BUNDLE_ID_PREFIX 保持一致（shell 侧无法 import）。
EXPECTED_ID="xhanx.cn.xHelperMac.dev.$SLUG"
GOT_ID=$(plutil -extract CFBundleIdentifier raw "$APP/Contents/Info.plist" 2>/dev/null || true)
[ "$GOT_ID" = "$EXPECTED_ID" ] || {
  echo "error: 产物 bundle id 是 ${GOT_ID}，期望 ${EXPECTED_ID}（xcconfig 未生效或产物陈旧）" >&2
  exit 6
}
BIN="$APP/Contents/Resources/xhan-helper"

# 4. 后端：缺失或过期才重打（bundle-backend.sh 自己的 stamp 也可能跳过）；
#    远程测试模式不起内嵌后端，跳过打包省时间。
STALE=1
if [ "$REMOTE" = "1" ]; then
  STALE=0
elif [ -f "$BIN" ] && [ "$FORCE_BACKEND" != "1" ]; then
  CHANGED=$(find "$ROOT/server" "$ROOT/front-end" \
    \( -type d \( -name node_modules -o -name dist -o -name logs -o -name data \) -prune \) -o \
    -type f -newer "$BIN" -print -quit 2>/dev/null || true)
  if [ -z "$CHANGED" ]; then STALE=0; fi
fi
if [ "$STALE" = "1" ]; then
  [ -d "$ROOT/front-end/node_modules" ] || {
    echo "error: 后端产物缺失/过期，但没有 $ROOT/front-end/node_modules" >&2
    echo "       先：ln -s <主工作区>/front-end/node_modules $ROOT/front-end/node_modules" >&2
    echo "       或：cd $ROOT/front-end && npm ci" >&2
    exit 5
  }
  IDENTITY=$(security find-identity -v -p codesigning | awk -F'"' '/Apple Development/ {print $2; exit}')
  STAMP_DIR="$CACHE/stamps/$(basename "$ROOT")"
  START=$(date +%s)
  SRCROOT="$ROOT/client/xHelper" CONFIGURATION=Debug \
    TARGET_BUILD_DIR="$(dirname "$APP")" \
    UNLOCALIZED_RESOURCES_FOLDER_PATH="$(basename "$APP")/Contents/Resources" \
    EXPANDED_CODE_SIGN_IDENTITY="$IDENTITY" \
    DERIVED_FILE_DIR="$STAMP_DIR" \
    FORCE_BUNDLE_BACKEND=1 \
    "$ROOT/client/xHelper/scripts/bundle-backend.sh"
  codesign --force --sign "${IDENTITY:--}" "$APP"
  echo "==> 后端打包 + 重签：$(( $(date +%s) - START ))s"
fi

fi  # REUSE

[ -d "$APP" ] || { echo "error: app 不存在：$APP" >&2; exit 4; }
APP="$(cd "$APP" && pwd)"
[ -x "$APP/Contents/MacOS/xhanHelper" ] || { echo "error: 找不到可执行文件：$APP" >&2; exit 4; }
# 与 targets/xhan_helper/config.py 的 APP_NAME/BUNDLE_ID_PREFIX 保持一致（shell 侧无法 import）。
EXPECTED_ID="xhanx.cn.xHelperMac.dev.$SLUG"
GOT_ID=$(plutil -extract CFBundleIdentifier raw "$APP/Contents/Info.plist" 2>/dev/null || true)
[ "$GOT_ID" = "$EXPECTED_ID" ] || {
  echo "error: 产物 bundle id 是 ${GOT_ID}，期望 ${EXPECTED_ID}（克隆后没有改 bundle id？）" >&2
  exit 6
}

# 5. 实例清单
python3 - "$ROOT" "$SLUG" "$APP" "$CACHE" "$BRIDGE" "$REMOTE" <<'PY'
import json, os, subprocess, sys, time
from pathlib import Path

root, slug, app, cache, bridge, remote = sys.argv[1:7]
def fnv(s):
    h = 2166136261
    for b in s.encode():
        h ^= b
        h = (h * 16777619) & 0xFFFFFFFF
    return h
commit = subprocess.run(["git", "-C", root, "rev-parse", "--short", "HEAD"],
                        capture_output=True, text=True).stdout.strip()
meta = {
    "slug": slug,
    "worktree": root,
    "commit": commit,
    "app": app,
    "bundle_id": f"xhanx.cn.xHelperMac.dev.{slug}",
    "data_root": os.path.expanduser(f"~/Library/Application Support/xhanHelper-dev-{slug}"),
    "backend_log": os.path.expanduser(f"~/Library/Logs/xhanHelper-dev-{slug}/backend.log"),
    "port": 18924 + fnv(slug) % 50,
    "cdp_port": 19024 + fnv(slug) % 50,
    "bridge": bridge == "1",
    "remote_server": remote == "1",
    "built_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
}
out = Path(root) / ".opencode/uitest/instances" / f"{slug}.json"
out.parent.mkdir(parents=True, exist_ok=True)
out.write_text(json.dumps(meta, ensure_ascii=False, indent=2) + "\n")
print(f"==> 实例清单：{out}")
print(f"    {meta['bundle_id']}  port={meta['port']}  cdp={meta['cdp_port']}")
PY

# 6. 启动（open 会抢一次前台，随后恢复）
if [ "$LAUNCH" = "1" ]; then
  # 同一 slug 只允许一个实例：先停掉旧的（连同它的后端子进程），避免双开抢端口/DB。
  # 按 slug 杀而不是按 app 路径：工程改过之后 DerivedData 会换目录，旧实例的 app 路径
  # 和新构建不一致，按路径匹配会漏掉它（它还共享同一个数据根，退出时会删新实例的桥清单）。
  OLD_PIDS=$(pgrep -f -- "--test-instance $SLUG" || true)
  for p in $OLD_PIDS; do
    # 旧实例可能来自另一个 DerivedData：它的后端子进程路径不等于当前 $APP，按路径过滤
    # 会漏掉，留下孤儿后端占端口/DB。这里直接收它所有子进程（测试实例的子进程只有
    # 自带后端和 CEF helper）。
    for c in $(pgrep -P "$p" || true); do
      kill "$c" 2>/dev/null || true
    done
    kill "$p" 2>/dev/null || true
  done
  if [ -n "$OLD_PIDS" ]; then echo "==> 停掉同 slug 旧实例：$OLD_PIDS"; sleep 2; fi
  # 父进程已死的后端会占着端口/DB：只清孤儿（ppid=1），不碰正在运行的普通 dev app。
  for bp in $(pgrep -f "$APP/Contents/Resources/xhan-helper" || true); do
    ppid=$(ps -o ppid= -p "$bp" 2>/dev/null | tr -d ' ')
    [ "$ppid" = "1" ] && kill "$bp" 2>/dev/null || true
  done

  FRONT_BID=$(lsappinfo info -only bundleID "$(lsappinfo front)" 2>/dev/null | awk -F'"' '/bundleID=/{print $2; exit}')
  ARGS=(--test-instance "$SLUG")
  if [ "$REMOTE" = "1" ]; then ARGS+=(--test-remote-server); fi
  BRIDGE_FILE="$HOME/Library/Application Support/xhanHelper-dev-$SLUG/test-bridge.json"
  if [ "$BRIDGE" = "1" ]; then
    ARGS+=(--test-bridge --test-cdp)
    # 上一轮被 SIGKILL 时清单会残留；先删掉，后面只认这轮新写的。
    rm -f "$BRIDGE_FILE"
  fi
  open -n -a "$APP" --args "${ARGS[@]}"
  sleep 4
  # 新实例窗口创建后还会再 activate 一次：多试几轮，直到前台回到原 App。
  for _ in 1 2 3 4; do
    if [ -n "${FRONT_BID:-}" ]; then open -b "$FRONT_BID" 2>/dev/null || true; fi
    sleep 1
    CUR_BID=$(lsappinfo info -only bundleID "$(lsappinfo front)" 2>/dev/null | awk -F'"' '/bundleID=/{print $2; exit}')
    if [ "$CUR_BID" = "${FRONT_BID:-}" ]; then break; fi
  done
  # 重签后的首次启动可能 >8s 才出现进程；等它出现再抓 pid
  PID=""
  for _ in $(seq 1 20); do
    PID=$(pgrep -n -f "$APP/Contents/MacOS/xhanHelper --test-instance $SLUG" || true)
    if [ -n "$PID" ]; then break; fi
    sleep 1
  done
  # 后台 `open -n` 可能先只起进程、不建窗（SwiftUI Window 场景延后创建）：
  # 再按 bundle id 激活一次，等窗口真的出现，然后把前台还给原 App。
  if [ -n "${PID:-}" ]; then
    open -b "$EXPECTED_ID" 2>/dev/null || true
    for _ in $(seq 1 20); do
      # 不能带 --app：同名 dev/prod App 同时跑时，agent-desktop 按名字可能只返回
      # 其中一个进程的窗口，测试实例的主窗会被漏掉。全量清单再按 pid 收窄。
      if agent-desktop list-windows 2>/dev/null \
        | jq -e --argjson pid "$PID" '.data[] | select(.pid==$pid and .bounds.width > 500)' >/dev/null; then
        break
      fi
      sleep 0.5
    done
    for _ in 1 2 3; do
      if [ -n "${FRONT_BID:-}" ]; then open -b "$FRONT_BID" 2>/dev/null || true; fi
      sleep 1
      CUR_BID=$(lsappinfo info -only bundleID "$(lsappinfo front)" 2>/dev/null | awk -F'"' '/bundleID=/{print $2; exit}')
      if [ "$CUR_BID" = "${FRONT_BID:-}" ]; then break; fi
    done
  fi
  BPID=""
  PORT=""
  if [ "$REMOTE" != "1" ]; then
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      # 只认这个 App 实例的直接子进程，避免同路径旧实例/用户 ⌘B 起的普通 dev app 串味
      if [ -n "${PID:-}" ]; then
        BPID=$(pgrep -n -P "$PID" -f "$APP/Contents/Resources/xhan-helper" || true)
      fi
      if [ -n "$BPID" ]; then
        PORT=$(lsof -nP -a -p "$BPID" -iTCP -sTCP:LISTEN 2>/dev/null \
          | sed -n 's/.*127\.0\.0\.1:\([0-9][0-9]*\).*/\1/p' | head -1)
        if [ -n "$PORT" ]; then break; fi
      fi
      sleep 1
    done
  fi
  echo "==> 已启动：pid=${PID:-?} backend=${BPID:-?} port=${PORT:-?}"
  if [ -n "${PID:-}" ]; then
    # 全量清单再按 pid 收窄：同名 dev/prod 也在跑时，--app 可能只返回另一个进程。
    agent-desktop list-windows 2>/dev/null \
      | jq -c --argjson pid "$PID" '.data[] | select(.pid==$pid) | {id,bounds}' || true
  fi
  # 测试桥端口由内核分配：等清单文件出现，且必须属于这轮 PID（最长 15s）
  if [ "$BRIDGE" = "1" ]; then
    for _ in $(seq 1 15); do
      if [ -f "$BRIDGE_FILE" ] && [ "$(jq -r '.pid // 0' "$BRIDGE_FILE" 2>/dev/null)" = "${PID:-0}" ]; then
        break
      fi
      sleep 1
    done
    [ -f "$BRIDGE_FILE" ] || echo "warning: 测试桥清单未出现：$BRIDGE_FILE" >&2
  fi
  # 端口可能因上一个实例未退净而顺延，回填实际值；没开 --bridge 时不带旧清单
  BACKFILL_BRIDGE=""
  if [ "$BRIDGE" = "1" ]; then BACKFILL_BRIDGE="$BRIDGE_FILE"; fi
  python3 - "$ROOT" "$SLUG" "${PID:-}" "${BPID:-}" "${PORT:-}" "$BACKFILL_BRIDGE" "${FRONT_BID:-}" <<'PY'
import json, sys
from pathlib import Path
root, slug, pid, bpid, port, bridge_file, front_bid = sys.argv[1:8]
p = Path(root) / ".opencode/uitest/instances" / f"{slug}.json"
meta = json.loads(p.read_text())
if pid: meta["pid"] = int(pid)
if bpid: meta["backend_pid"] = int(bpid)
if port: meta["port"] = int(port)
if front_bid: meta["front_bundle"] = front_bid
if bridge_file and Path(bridge_file).is_file():
    try:
        meta["bridge_info"] = bridge_file
        meta["bridge_port"] = json.loads(Path(bridge_file).read_text())["port"]
    except Exception as exc:
        print(f"warning: 测试桥清单读取失败，跳过回填：{exc}", file=sys.stderr)
p.write_text(json.dumps(meta, ensure_ascii=False, indent=2) + "\n")
PY
fi
