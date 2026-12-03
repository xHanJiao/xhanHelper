#!/bin/bash
# 一条命令跑 UI 用例：构建/启动测试实例（带 bridge + CDP）→ pytest → CEF/Playwright → 离线 HTML。
#
#   scripts/uitest/run_uitest.sh [--ship] [--dev-server] [--keep] [slug] [-- pytest 参数]
#
#   --ship        验收门：先跑 server ci / ci-frontend / swift test，再跑 UI 套件 +
#                 真实旅程（连 `make dev` 的 dev 服务器 + 独立测试用户）
#   --dev-server  不走全门，只把 UI 套件/旅程连到 `make dev`（调试用，可配 --keep）
#   --keep        保留实例（等价 XHAN_KEEP_INSTANCE=1）
#   --            后面的参数原样传给 pytest（如 -k native_05；配 --ship 时不是完整门）
#
# 依赖：python3 + pytest、node + 全局 playwright、agent-desktop、peekaboo。
# 结果落在 .opencode/html/uitest-p0b/<时间戳>/（不进 git）。
set -euo pipefail

usage() {
  cat <<'EOF'
用法：scripts/uitest/run_uitest.sh [--ship] [--dev-server] [--keep] [slug] [-- pytest 参数]
  --ship        验收门：先跑 server ci / ci-frontend / swift test，再跑 UI 套件 + 真实旅程
  --dev-server  只把 UI 套件/旅程连到 make dev（调试用，可配 --keep）
  --keep        保留实例（等价 XHAN_KEEP_INSTANCE=1）
  --            后面的参数原样传给 pytest（如 -k native_05；配 --ship 时不是完整门）
EOF
}

SHIP=0
DEV_SERVER=0
KEEP=0
SLUG=""
PYTEST_ARGS=()
ORIG_ARGS=("$@")
while [ $# -gt 0 ]; do
  case "$1" in
    --ship) SHIP=1; shift ;;
    --dev-server) DEV_SERVER=1; shift ;;
    --keep) KEEP=1; shift ;;
    -h|--help) usage; exit 0 ;;
    --) shift; PYTEST_ARGS=("$@"); break ;;
    -*) echo "error: 未知参数 $1" >&2; exit 2 ;;
    *)
      [ -z "$SLUG" ] || { echo "error: 只能给一个 slug" >&2; exit 2; }
      SLUG="$1"; shift ;;
  esac
done
SLUG="${SLUG:-uitest-probe}"
if [ "$KEEP" = "1" ]; then export XHAN_KEEP_INSTANCE=1; fi
REMOTE=0
if [ "$SHIP" = "1" ] || [ "$DEV_SERVER" = "1" ]; then REMOTE=1; fi
SERVER="${XHAN_UITEST_DEV_SERVER:-http://localhost:8080}"

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# 一个实例同时只跑一套用例（跨 worktree 生效）
if [ "${XHAN_INSTANCE_LOCKED:-0}" != "1" ]; then
  # bash 3.2 + `set -u` 下空数组展开会报 unbound，必须分两条写，别合并。
  if [ ${#ORIG_ARGS[@]} -gt 0 ]; then
    exec python3 "$SCRIPT_DIR/locks.py" run "instance:$SLUG" -- \
      env XHAN_INSTANCE_LOCKED=1 "$0" "${ORIG_ARGS[@]}"
  fi
  exec python3 "$SCRIPT_DIR/locks.py" run "instance:$SLUG" -- \
    env XHAN_INSTANCE_LOCKED=1 "$0"
fi
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
OUT_ROOT="$ROOT/.opencode/html/uitest-p0b"
STAMP=$(date +%Y%m%d-%H%M%S)
OUT="$OUT_ROOT/$STAMP"

python3 -c "import pytest" 2>/dev/null || {
  echo "error: 缺 pytest；先 python3 -m pip install --user pytest" >&2
  exit 2
}
command -v node >/dev/null || { echo "error: 缺 node" >&2; exit 2; }
if [ "$SHIP" = "1" ]; then
  for tool in agent-desktop peekaboo; do
    command -v "$tool" >/dev/null || { echo "error: 缺 ${tool}；先按 README 安装" >&2; exit 2; }
  done
  [ -d "$ROOT/front-end/node_modules" ] || {
    echo "error: 缺 front-end/node_modules；先 symlink 或 cd front-end && npm ci" >&2
    exit 2
  }
fi

# 锁屏时 SwiftUI 窗口/ AX 都起不来，别让 pytest 白等 90s。
python3 - <<'PY' || exit 3
import plistlib
import subprocess
import sys

try:
    data = subprocess.check_output(["ioreg", "-n", "Root", "-d1", "-a"])
    users = plistlib.loads(data).get("IOConsoleUsers") or []
    locked = any(u.get("CGSSessionScreenIsLocked") for u in users)
except Exception as exc:
    print(f"warning: 无法判断屏幕锁定状态：{exc}", file=sys.stderr)
    sys.exit(0)
if locked:
    print("error: 屏幕已锁定；先解锁并保持常亮（caffeinate -dims）再跑 UI 测试", file=sys.stderr)
    sys.exit(1)
PY

# 跑测试期间别让系统/屏幕空闲睡眠：锁屏会让 AX/截图整体失效（不是用例失败）。
# `-w $$`：本脚本退出时自动结束；不抢前台、不动鼠标。
if command -v caffeinate >/dev/null; then
  caffeinate -dims -w $$ &
fi

mkdir -p "$OUT"
GATE_JSON="$OUT/gate.json"
printf '[]\n' > "$GATE_JSON"

record_gate_result() {
  local key="$1" label="$2" rc="$3" seconds="$4" log_name="$5"
  if ! python3 - "$GATE_JSON" "$key" "$label" "$rc" "$seconds" "$log_name" <<'PY'
import json
import sys

path, key, label, rc, seconds, log = sys.argv[1:7]
try:
    with open(path, encoding="utf-8") as fh:
        data = json.load(fh)
except Exception:
    data = []
data.append({
    "key": key,
    "label": label,
    "rc": int(rc),
    "seconds": int(seconds),
    "log": log,
})
with open(path, "w", encoding="utf-8") as fh:
    json.dump(data, fh, ensure_ascii=False, indent=2)
PY
  then
    echo "warning: gate.json 写入失败" >&2
  fi
}

run_stage() {
  local key="$1" label="$2"; shift 2
  local log="$OUT/gate-$key.log"
  local start
  local rc
  start=$(date +%s)
  echo "==> [ship] $label"
  set +e
  "$@" 2>&1 | tee "$log"
  rc=${PIPESTATUS[0]}
  set -e
  local seconds=$(( $(date +%s) - start ))
  record_gate_result "$key" "$label" "$rc" "$seconds" "$(basename "$log")"
  if [ "$rc" -ne 0 ]; then
    echo "error: 验收门失败：${label}（rc=${rc}，日志 ${log}）" >&2
  fi
  return "$rc"
}

swift_test() { (cd "$ROOT/client/xHelper" && swift test); }

INSTANCE="$ROOT/.opencode/uitest/instances/$SLUG.json"

# 验收门失败也要有报告：没有 pytest/CEF 结果就当空，不伪造实例。
write_gate_report() {
  local fallback="$OUT/instance-gate.json"
  printf '{"slug":"%s","note":"验收门失败，UI 未启动"}\n' "$SLUG" > "$fallback"
  python3 "$SCRIPT_DIR/report.py" \
    --slug "$SLUG" \
    --junit "$OUT/pytest-missing.xml" \
    --cef-log "$OUT/cef-missing.log" \
    --instance "$fallback" \
    --gate-json "$GATE_JSON" \
    --out "$OUT/report.html"
}

# 无论成功/失败都停实例（8GB 机不养闲进程）；要留着手工点，--keep 或 XHAN_KEEP_INSTANCE=1。
cleanup() {
  if [ "${XHAN_KEEP_INSTANCE:-0}" = "1" ]; then return; fi
  (cd "$SCRIPT_DIR" && python3 - "$SLUG" <<'PYCLEAN'
import sys
from bridge_client import Bridge
try:
    Bridge.for_slug(sys.argv[1]).quit()
except Exception:
    pass
PYCLEAN
  ) || true
  local APP=""
  APP=$(jq -r '.app // empty' "$INSTANCE" 2>/dev/null || true)
  local PID=""
  PID=$(jq -r '.pid // empty' "$INSTANCE" 2>/dev/null || true)
  # 旧清单的 pid 可能已被系统复用：先确认它仍是本 slug 的测试实例，别误杀无关进程。
  if [ -n "$PID" ] && [ -n "$APP" ]; then
    if ! ps -p "$PID" -o command= 2>/dev/null | grep -F "$APP/Contents/MacOS/xhanHelper --test-instance $SLUG" >/dev/null; then
      PID=""
    fi
  fi
  if [ -n "$PID" ]; then
    for _ in $(seq 1 20); do kill -0 "$PID" 2>/dev/null || break; sleep 0.5; done
    if kill -0 "$PID" 2>/dev/null; then
      kill "$PID" 2>/dev/null || true
      sleep 1
    fi
  fi
  if [ -n "$APP" ]; then
    # 只清这个实例自己的 CEF Helper（按 user-data-dir 里的 slug 收窄），同 app 的别的实例不动。
    LEFT=$(pgrep -f "$APP/Contents/Frameworks/xhanHelper Helper.*--user-data-dir=.*/xhanHelper-dev-$SLUG/CEF" || true)
    if [ -n "$LEFT" ]; then
      echo "==> 清理残留 CEF Helper：$LEFT"
      kill $LEFT 2>/dev/null || true
    fi
  fi
  BRIDGE_FILE="$HOME/Library/Application Support/xhanHelper-dev-$SLUG/test-bridge.json"
  if [ -z "${PID:-}" ] || ! kill -0 "$PID" 2>/dev/null; then
    rm -f "$BRIDGE_FILE"
    if [ "$REMOTE" = "1" ]; then
      # 实例已停，清掉测试用户登录态（下一轮会重新注册）；--keep 在上面已提前返回。
      python3 "$SCRIPT_DIR/dev_auth.py" clear --slug "$SLUG" \
        || echo "warning: 清理测试用户登录态失败" >&2
    fi
    echo "==> 已停止实例"
  else
    echo "warning: 实例未退出（pid=${PID}），保留 $BRIDGE_FILE" >&2
  fi
}
trap cleanup EXIT

# 远程测试模式：先确认 `make dev` 在跑并注册独立测试用户。失败 = UI 未验（exit 3），不假绿。
if [ "$REMOTE" = "1" ]; then
  DEV_START=$(date +%s)
  set +e
  python3 "$SCRIPT_DIR/dev_auth.py" prepare --slug "$SLUG" --server "$SERVER" --out "$OUT/dev-auth.json" \
    2>&1 | tee "$OUT/gate-dev.log"
  DEV_RC=${PIPESTATUS[0]}
  set -e
  record_gate_result "dev" "dev 服务器 + 测试用户（${SERVER}）" "$DEV_RC" \
    "$(( $(date +%s) - DEV_START ))" "gate-dev.log"
  if [ "$DEV_RC" -ne 0 ]; then
    echo "error: dev 服务器不可用或测试用户注册失败 → UI 未验（先 make dev）" >&2
    exit 3
  fi
  SERVER_LOG=$(python3 "$SCRIPT_DIR/dev_auth.py" server-log --server "$SERVER" 2>/dev/null || true)
  if [ -n "$SERVER_LOG" ]; then
    SERVER_CWD=$(dirname "$(dirname "$SERVER_LOG")")
    if [ "$SERVER_CWD" != "$ROOT/server" ]; then
      echo "warning: :8080 的 dev 服务器来自 ${SERVER_CWD}，不是当前 worktree（${ROOT}/server）；后端改动不会被验到" >&2
    fi
  else
    echo "warning: 定位不到 :8080 的 dev 服务器日志，无法确认它来自哪个 worktree" >&2
  fi
fi

if [ "$SHIP" = "1" ]; then
  if [ ${#PYTEST_ARGS[@]} -gt 0 ]; then
    echo "warning: --ship 配了 pytest 过滤参数，本次不是完整验收门" >&2
  fi
  SHIP_OK=1
  run_stage backend "后端 build/vet/test（make ci）" make -C "$ROOT/server" ci || SHIP_OK=0
  if [ "$SHIP_OK" = "1" ]; then
    run_stage frontend "前端 test/build（make ci-frontend）" make -C "$ROOT/server" ci-frontend || SHIP_OK=0
  fi
  if [ "$SHIP_OK" = "1" ]; then
    run_stage swift "Swift 纯逻辑测试（swift test）" swift_test || SHIP_OK=0
  fi
  if [ "$SHIP_OK" != "1" ]; then
    echo "error: 验收门失败（详情见 gate.json / gate-*.log），未启动 UI" >&2
    write_gate_report || echo "warning: 报告生成失败" >&2
    exit 1
  fi
  echo "==> [ship] 验收门通过"
fi

UI_START=$(date +%s)
BUILD_ARGS=("$SLUG" --launch --bridge)
if [ "$REMOTE" = "1" ]; then BUILD_ARGS+=(--remote-server); fi
"$SCRIPT_DIR/build_instance.sh" "${BUILD_ARGS[@]}"

export XHAN_UITEST_SLUG="$SLUG"
export XHAN_UITEST_OUT="$OUT"
if [ "$REMOTE" = "1" ]; then
  export XHAN_UITEST_REMOTE_SERVER=1
  export XHAN_UITEST_DEV_SERVER="$SERVER"
  export XHAN_UITEST_AUTH_FILE="$OUT/dev-auth.json"
fi
set +e
if [ ${#PYTEST_ARGS[@]} -gt 0 ]; then
  (cd "$SCRIPT_DIR" && python3 -m pytest tests -q "${PYTEST_ARGS[@]}" --junitxml="$OUT/pytest.xml") 2>&1 | tee "$OUT/pytest.log"
else
  (cd "$SCRIPT_DIR" && python3 -m pytest tests -q --junitxml="$OUT/pytest.xml") 2>&1 | tee "$OUT/pytest.log"
fi
PYTEST_RC=${PIPESTATUS[0]}
(cd "$SCRIPT_DIR" && node cef_check.cjs "$SLUG") > "$OUT/cef.log" 2>&1
CEF_RC=$?
set -e
if [ "$CEF_RC" -ne 0 ]; then
  if ! python3 "$SCRIPT_DIR/artifacts.py" --slug "$SLUG" --out "$OUT" --name cef_check; then
    echo "warning: CEF 失败现场落盘失败" >&2
  fi
fi

RC=0
if [ "$PYTEST_RC" -ne 0 ] || [ "$CEF_RC" -ne 0 ]; then RC=1; fi

if [ "$SHIP" = "1" ]; then
  UI_SECONDS=$(( $(date +%s) - UI_START ))
  record_gate_result "ui" "UI 套件（build + pytest + CDP）" "$RC" "$UI_SECONDS" "pytest.log"
fi


if ! python3 "$SCRIPT_DIR/report.py" \
  --slug "$SLUG" \
  --junit "$OUT/pytest.xml" \
  --cef-log "$OUT/cef.log" \
  --instance "$INSTANCE" \
  --artifacts "$OUT/artifacts" \
  --gate-json "$GATE_JSON" \
  --out "$OUT/report.html"; then
  echo "warning: 报告生成失败" >&2
  RC=1
fi
echo "==> 报告：$OUT/report.html"

exit "$RC"
