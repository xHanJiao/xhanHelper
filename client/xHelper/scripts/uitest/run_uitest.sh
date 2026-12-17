#!/bin/bash
# 一条命令跑 UI 用例：构建/启动测试实例（带 bridge + CDP）→ pytest → CEF/Playwright → 离线 HTML。
#
#   scripts/uitest/run_uitest.sh [--ship] [--regress] [--dev-server] [--keep] [slug] [-- pytest 参数]
#
#   --ship        验收门：先跑 server ci / ci-frontend / swift test，再从当前 worktree
#                 自起独立后端（SQLite 测试库）+ 独立测试用户，跑 UI 套件 + 真实旅程
#   --regress     完整回归：--ship + 8 条 API 工具旅程 + 用例清单完整性（约 10–15 分钟）
#   --safe        强制安全档：即使给了 -k 也排除 regress / intrusive
#   --dev-server  不走全门，只跑 UI 套件/旅程（优先复用本 worktree 的 :8080，否则自起）
#   --own-server  配合 --dev-server：忽略 :8080，强制自起独立后端
#   --allow-foreign-server  配合 XHAN_UITEST_DEV_SERVER：允许连不属于当前 worktree 的服务器
#   --out DIR     指定报告目录（协调器给每个作业包独立目录）
#   --build-only  只跑代码门 + 构建基准 app，不启动实例
#   --app PATH    复用已构建/已克隆的 app（跳过 xcodebuild；协调器用）
#   --port-start N  后端端口从 N 起找 10 个空位（协调器给每个 job 分不重叠的段）
#   --no-app      不启动 App（只跑 API 旅程等不依赖原生 UI 的用例）
#   --skip-gate   跳过代码门（协调器构建作业已经跑过）
#   --keep        保留实例与自起后端（等价 XHAN_KEEP_INSTANCE=1）
#   --doctor      只读列出本机 xhanHelper 进程的归属（prod / dev / uitest:<slug>）并退出
#   --            后面的参数原样传给 pytest（如 -k native_05；配 --ship/--regress 时不是完整门）
#
# 侵入用例（intrusive：物理拖拽/菜单/文件面板/键盘）默认不跑；--ship/--regress 才带上，
# 且开跑前检查 HID 空闲（用户操作中会跳过）。安全档不碰鼠标/前台，可边用电脑边跑。
#
# 环境变量：XHAN_UITEST_DEV_SERVER 显式指定外部服务器（默认校验归属）。
#
# 依赖：python3 + pytest、node + 全局 playwright、agent-desktop、peekaboo。
# 结果落在 .opencode/html/uitest-p0b/<时间戳>-<slug>/（不进 git）。
set -euo pipefail

usage() {
  cat <<'EOF'
用法：scripts/uitest/run_uitest.sh [--ship] [--regress] [--safe] [--dev-server] [--own-server] [--allow-foreign-server] [--keep] [--out DIR] [--build-only] [--app PATH] [--no-app] [--fake-llm] [--skip-gate] [slug] [-- pytest 参数]
  --ship        验收门：先跑 server ci / ci-frontend / swift test，再从当前 worktree 自起独立后端（SQLite）+ 真实旅程
  --regress     完整回归：--ship + 8 条 API 工具旅程 + 用例清单完整性
  --safe        强制安全档（带 -k 也排除 regress / intrusive）
  --dev-server  只跑 UI 套件/旅程（优先复用本 worktree 的 :8080，否则自起）
  --own-server  配合 --dev-server：忽略 :8080，强制自起独立后端
  --allow-foreign-server  允许连不属于当前 worktree 的服务器（只改客户端时用）
  --out DIR     指定报告目录
  --build-only  只跑代码门 + 构建基准 app，不启动实例
  --app PATH    复用已构建/已克隆的 app（跳过 xcodebuild）
  --port-start N  后端端口从 N 起找 10 个空位（协调器给每个 job 分不重叠的段）
  --no-app      不启动 App（只跑不依赖原生 UI 的用例）
  --fake-llm    自起后端接本地脚本化 LLM（API worker 用；必须 --own-server/--ship）
  --skip-gate   跳过代码门
  --keep        保留实例与自起后端（等价 XHAN_KEEP_INSTANCE=1）
  --doctor      只读列出本机 xhanHelper 进程的归属（prod / dev / uitest:<slug>）并退出
  --            后面的参数原样传给 pytest（如 -k native_05；配 --ship/--regress 时不是完整门）
默认只跑安全档（不碰鼠标/前台）；--ship/--regress 才带侵入用例，且需要电脑空闲。
EOF
}

SHIP=0
REGRESS=0
DEV_SERVER=0
ALLOW_FOREIGN=0
KEEP=0
DOCTOR=0
SAFE=0
BUILD_ONLY=0
NO_APP=0
OWN_SERVER=0
FAKE_LLM=0
SKIP_GATE=0
PARTIAL=0
APP_REUSE=""
OUT_OVERRIDE=""
PORT_START=""
SLUG=""
PYTEST_ARGS=()
ORIG_ARGS=("$@")
while [ $# -gt 0 ]; do
  case "$1" in
    --ship) SHIP=1; shift ;;
    --regress) REGRESS=1; SHIP=1; shift ;;
    --safe) SAFE=1; shift ;;
    --dev-server) DEV_SERVER=1; shift ;;
    --own-server) OWN_SERVER=1; shift ;;
    --allow-foreign-server) ALLOW_FOREIGN=1; shift ;;
    --out) OUT_OVERRIDE="${2:?--out 需要目录}"; shift 2 ;;
    --build-only) BUILD_ONLY=1; shift ;;
    --app) APP_REUSE="${2:?--app 需要路径}"; shift 2 ;;
    --port-start) PORT_START="${2:?--port-start 需要端口号}"; shift 2 ;;
    --no-app) NO_APP=1; shift ;;
    --fake-llm) FAKE_LLM=1; shift ;;
    --skip-gate) SKIP_GATE=1; shift ;;
    --keep) KEEP=1; shift ;;
    --doctor) DOCTOR=1; shift ;;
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
if [ "$OWN_SERVER" = "1" ]; then DEV_SERVER=1; fi
if [ "$NO_APP" = "1" ] && [ "$SHIP" != "1" ] && [ "$DEV_SERVER" != "1" ]; then
  echo "error: --no-app 需要 --dev-server 或 --ship（API 用例要有测试后端，否则会静默 skip）" >&2
  exit 2
fi
if [ "$FAKE_LLM" = "1" ] && [ "$SHIP" != "1" ] && [ "$OWN_SERVER" != "1" ]; then
  echo "error: --fake-llm 需要 --own-server 或 --ship（复用外部后端时改不了它的 LLM 地址）" >&2
  exit 2
fi

REMOTE=0
if [ "$SHIP" = "1" ] || [ "$DEV_SERVER" = "1" ]; then REMOTE=1; fi
# 完整门配了 pytest 过滤参数（-k / nodeid）时只跑子集：结果要标成「非完整门」。
# 协调器的并行分片也带过滤参数，但各分片合起来是完整门；分片自己标 partial 会让汇总报告误报。
if [ "$SHIP" = "1" ] && [ ${#PYTEST_ARGS[@]} -gt 0 ] && [ "${XHAN_UITEST_SHARDED:-0}" != "1" ]; then
  PARTIAL=1
fi
REPORT_TITLE="xhanHelper UI 测试报告"
if [ "$PARTIAL" = "1" ]; then
  REPORT_TITLE="xhanHelper UI 测试报告（非完整门：只跑了 pytest 过滤子集）"
fi
EXPLICIT_SERVER="${XHAN_UITEST_DEV_SERVER:-}"

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SELF="$SCRIPT_DIR/$(basename "$0")"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
TARGET_DIR="$SCRIPT_DIR/targets/xhan_helper"

if [ "$DOCTOR" = "1" ]; then
  exec python3 "$TARGET_DIR/doctor.py"
fi
export PYTHONPATH="$SCRIPT_DIR/..${PYTHONPATH:+:$PYTHONPATH}"
export XHAN_UITEST_LOCK_DIR="${XHAN_UITEST_LOCK_DIR:-$HOME/Library/Caches/xhanHelper-uitest/locks}"

# 设备队列守卫：daemon 活跃时，完整门与默认安全档都必须走队列；
# --build-only 与带 pytest 过滤参数的 --dev-server 单条调试放行。
if [ "$BUILD_ONLY" != "1" ]; then
  GUARD=1
  if [ "$SHIP" = "1" ]; then
    if [ "$REGRESS" = "1" ]; then
      MODE_HINT="--regress"
    else
      MODE_HINT="--ship"
    fi
  elif [ "$DEV_SERVER" = "1" ] && [ ${#PYTEST_ARGS[@]} -gt 0 ]; then
    GUARD=0
    MODE_HINT="--safe"
  else
    MODE_HINT="--safe"
  fi
  if [ "$GUARD" = "1" ]; then
    # shellcheck source=queue_guard.sh
    . "$SCRIPT_DIR/queue_guard.sh"
    if ! uitestd_guard_or_exit "$ROOT" "$MODE_HINT" "run_uitest.sh"; then
      exit 2
    fi
  fi
fi

# 清单预检：文档/用例集合漂移 <3s 报错，不等到门跑完才发现。
# targeted 子集允许先于 CASES/suite 更新运行，由 coordinator 解析好目标后跳过这两道整档预检。
if [ "${XHAN_UITEST_TARGETED:-0}" != "1" ]; then
  python3 -m uitest.drivers.catalog --check
  if [ "$REGRESS" = "1" ]; then
    python3 -m uitest.drivers.inventory check --regress
  fi
fi

# 完整门并发守卫：另一个 --ship/--regress 正在跑时默认拒绝（协调器会预先持有 gate 锁）。
# --build-only 只构建、不跑设备门，daemon 持锁时也必须允许直跑。
if [ "$SHIP" = "1" ] && [ "$BUILD_ONLY" != "1" ] && [ "${XHAN_UITEST_GATE_LOCKED:-0}" != "1" ]; then
  if [ ${#ORIG_ARGS[@]} -gt 0 ]; then
    exec python3 "$SCRIPT_DIR/drivers/locks.py" run --timeout 0 gate -- \
      env XHAN_UITEST_GATE_LOCKED=1 "$SELF" "${ORIG_ARGS[@]}"
  fi
  exec python3 "$SCRIPT_DIR/drivers/locks.py" run --timeout 0 gate -- \
    env XHAN_UITEST_GATE_LOCKED=1 "$SELF"
fi

# 一个实例同时只跑一套用例（跨 worktree 生效）
if [ "${XHAN_INSTANCE_LOCKED:-0}" != "1" ]; then
  # bash 3.2 + `set -u` 下空数组展开会报 unbound，必须分两条写，别合并。
  if [ ${#ORIG_ARGS[@]} -gt 0 ]; then
    exec python3 "$SCRIPT_DIR/drivers/locks.py" run "instance:$SLUG" -- \
      env XHAN_INSTANCE_LOCKED=1 "$SELF" "${ORIG_ARGS[@]}"
  fi
  exec python3 "$SCRIPT_DIR/drivers/locks.py" run "instance:$SLUG" -- \
    env XHAN_INSTANCE_LOCKED=1 "$SELF"
fi
OUT_ROOT="$ROOT/.opencode/html/uitest-p0b"
STAMP=$(date +%Y%m%d-%H%M%S)
if [ -n "$OUT_OVERRIDE" ]; then
  OUT="$OUT_OVERRIDE"
else
  OUT="$OUT_ROOT/$STAMP-$SLUG"
  # 直接跑也走分支固定工作区预算；协调器/worker 传 --out 时由 run_parallel 统一检查。
  python3 -m uitest.targets.xhan_helper.workspace enforce --root "$ROOT"
fi

# 磁盘满时构建/落库会半途失败，提前拒绝，并指到清理入口。
MIN_FREE_GB="${XHAN_UITEST_MIN_FREE_GB:-15}"
AVAIL_KB=$(df -k /System/Volumes/Data 2>/dev/null | awk 'NR==2 {print $4}')
if [ -n "$AVAIL_KB" ] && [ "$AVAIL_KB" -lt $((MIN_FREE_GB * 1024 * 1024)) ]; then
  echo "error: 可用空间不足 ${MIN_FREE_GB}G（当前 $((AVAIL_KB / 1024 / 1024))G）；先跑 make uitest-clean" >&2
  exit 3
fi

python3 -c "import pytest" 2>/dev/null || {
  echo "error: 缺 pytest；先 python3 -m pip install --user pytest" >&2
  exit 2
}
# 没有插件（或版本不符）就等于没有超时，必须显式拦住（pytest.ini 的 timeout 才会生效）。
python3 -c "import importlib.metadata as m, sys; sys.exit(0 if m.version('pytest-timeout') == '2.4.0' else 1)" 2>/dev/null || {
  echo "error: 缺 pytest-timeout 2.4.0（或版本不符）；先 python3 -m pip install --user pytest-timeout==2.4.0" >&2
  exit 2
}
# 真实 LLM 旅程的单个 turn 就允许 150s，180s 太紧；其它档保持 180s。
TEST_TIMEOUT="${XHAN_UITEST_TEST_TIMEOUT:-180}"
if [ "$REGRESS" = "1" ] && [ -z "${XHAN_UITEST_TEST_TIMEOUT:-}" ]; then
  TEST_TIMEOUT=300
fi
case "$TEST_TIMEOUT" in
  ''|*[!0-9]*)
    echo "error: XHAN_UITEST_TEST_TIMEOUT 必须是非负整数（秒）：$TEST_TIMEOUT" >&2
    exit 2 ;;
esac
FAULTHANDLER_TIMEOUT=$(( TEST_TIMEOUT > 15 ? TEST_TIMEOUT - 10 : 0 ))
command -v node >/dev/null || { echo "error: 缺 node" >&2; exit 2; }
if [ "$REMOTE" = "1" ]; then
  command -v go >/dev/null || { echo "error: 缺 go（自起后端需要）" >&2; exit 2; }
fi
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
if [ -z "$OUT_OVERRIDE" ]; then
  python3 -m uitest.targets.xhan_helper.workspace latest --out-root "$OUT_ROOT" --target "$OUT" || true
fi
GATE_JSON="$OUT/gate.json"
printf '[]\n' > "$GATE_JSON"

record_gate_result() {
  local key="$1" label="$2" rc="$3" seconds="$4" log_name="$5"
  if ! python3 - "$GATE_JSON" "$key" "$label" "$rc" "$seconds" "$log_name" "$PARTIAL" <<'PY'
import json
import sys

path, key, label, rc, seconds, log, partial = sys.argv[1:8]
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
    "partial": int(partial),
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
  python3 -m uitest.drivers.report \
    --slug "$SLUG" \
    --title "$REPORT_TITLE" \
    --tests-dir "$SCRIPT_DIR/tests/xhan_helper" \
    --junit "$OUT/pytest-missing.xml" \
    --cef-log "$OUT/cef-missing.log" \
    --instance "$fallback" \
    --gate-json "$GATE_JSON" \
    --out "$OUT/report.html"
}

# 全屏提示蒙版（仅侵入用例期间）：所有运行都预编译，pytest 的 intrusive_idle_guard 按需起停。
# 不能只在 --ship 编译：`--dev-server -- -m intrusive` 单跑侵入时同样需要提示。
NOTICE_BIN=""
if [ "$NO_APP" != "1" ] && [ "${XHAN_UITEST_NOTICE:-1}" != "0" ] && command -v swiftc >/dev/null 2>&1; then
  NOTICE_BIN="$OUT/notice"
  if ! swiftc -O -o "$NOTICE_BIN" "$SCRIPT_DIR/drivers/notice.swift" >/dev/null 2>&1; then
    echo "warning: 提示蒙版编译失败，侵入用例期间不显示蒙版" >&2
    NOTICE_BIN=""
  fi
fi
export XHAN_UITEST_NOTICE_BIN="$NOTICE_BIN"

# 无论成功/失败都停实例（8GB 机不养闲进程）；要留着手工点，--keep 或 XHAN_KEEP_INSTANCE=1。
cleanup() {
  if [ "${XHAN_KEEP_INSTANCE:-0}" = "1" ]; then
    if [ "${SERVER_OWNED:-0}" = "1" ] && [ -n "${SERVER_PID:-}" ]; then
      echo "==> 保留自起后端：pid=${SERVER_PID} ${SERVER}（停止：kill ${SERVER_PID}）" >&2
    fi
    if [ "${FAKE_ARK_OWNED:-0}" = "1" ] && [ -n "${FAKE_ARK_PID:-}" ]; then
      echo "==> 保留假方舟：pid=${FAKE_ARK_PID}（停止：kill ${FAKE_ARK_PID}）" >&2
    fi
    if [ "${FAKE_LLM_OWNED:-0}" = "1" ] && [ -n "${FAKE_LLM_PID:-}" ]; then
      echo "==> 保留假 LLM：pid=${FAKE_LLM_PID}（停止：kill ${FAKE_LLM_PID}）" >&2
    fi
    if [ "${FAULT_PROXY_OWNED:-0}" = "1" ] && [ -n "${FAULT_PROXY_PID:-}" ]; then
      echo "==> 保留故障代理：${FAULT_PROXY_URL}（停止：kill ${FAULT_PROXY_PID}）" >&2
    fi
    return
  fi
  if [ "${SERVER_OWNED:-0}" = "1" ] && [ -n "${SERVER_PID:-}" ]; then
    if kill -0 "$SERVER_PID" 2>/dev/null; then
      kill "$SERVER_PID" 2>/dev/null || true
      for _ in $(seq 1 20); do kill -0 "$SERVER_PID" 2>/dev/null || break; sleep 0.2; done
      kill -9 "$SERVER_PID" 2>/dev/null || true
    fi
    echo "==> 已停止自起后端（pid=${SERVER_PID}，日志 ${SERVER_LOG}）"
    rm -f "$OUT/dev-server.pid"
  fi
  if [ "${FAKE_ARK_OWNED:-0}" = "1" ] && [ -n "${FAKE_ARK_PID:-}" ]; then
    if kill -0 "$FAKE_ARK_PID" 2>/dev/null; then
      kill "$FAKE_ARK_PID" 2>/dev/null || true
      for _ in $(seq 1 10); do kill -0 "$FAKE_ARK_PID" 2>/dev/null || break; sleep 0.1; done
      kill -9 "$FAKE_ARK_PID" 2>/dev/null || true
    fi
    echo "==> 已停止假方舟（pid=${FAKE_ARK_PID}）"
  fi
  if [ "${FAKE_LLM_OWNED:-0}" = "1" ] && [ -n "${FAKE_LLM_PID:-}" ]; then
    if kill -0 "$FAKE_LLM_PID" 2>/dev/null; then
      kill "$FAKE_LLM_PID" 2>/dev/null || true
      for _ in $(seq 1 10); do kill -0 "$FAKE_LLM_PID" 2>/dev/null || break; sleep 0.1; done
      kill -9 "$FAKE_LLM_PID" 2>/dev/null || true
    fi
    echo "==> 已停止假 LLM（pid=${FAKE_LLM_PID}）"
  fi
  if [ "${FAULT_PROXY_OWNED:-0}" = "1" ] && [ -n "${FAULT_PROXY_PID:-}" ]; then
    kill "$FAULT_PROXY_PID" 2>/dev/null || true
    for _ in $(seq 1 10); do kill -0 "$FAULT_PROXY_PID" 2>/dev/null || break; sleep 0.1; done
    kill -9 "$FAULT_PROXY_PID" 2>/dev/null || true
    echo "==> 已停止故障代理（pid=${FAULT_PROXY_PID}）"
  fi
  python3 - "$SLUG" <<'PYCLEAN' || true
import sys
from uitest.drivers.bridge_client import Bridge
from uitest.targets.xhan_helper.config import bridge_info_path
try:
    Bridge.from_info_file(bridge_info_path(sys.argv[1])).quit()
except Exception:
    pass
PYCLEAN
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
      python3 "$TARGET_DIR/dev_auth.py" clear --slug "$SLUG" \
        || echo "warning: 清理测试用户登录态失败" >&2
    fi
    echo "==> 已停止实例"
    # 数据根里的 CEF 缓存 / SQLite / 书是每次 run 几十到上百 MB 的大头；
    # --keep 才保留，失败现场已经在 OUT/artifacts 里。
    python3 -m uitest.targets.xhan_helper.adapter cleanup --slug "$SLUG" >/dev/null 2>&1 || true
  else
    echo "warning: 实例未退出（pid=${PID}），保留 $BRIDGE_FILE" >&2
  fi
  if [ -z "$OUT_OVERRIDE" ] && [ "$BUILD_ONLY" != "1" ] && [ "${XHAN_UITEST_SHARDED:-0}" != "1" ]; then
    # 直接跑同样只留最新 1 份报告（协调器/worker 传 --out 时由 run_parallel 统一裁）；
    # 其它直接跑还在并发时跳过，避免删到别人正在写的报告/backend-data。
    python3 -m uitest.targets.xhan_helper.clean --root "$ROOT" --runs-only \
      --skip-if-other-run >/dev/null || echo "warning: 裁剪旧报告失败" >&2
  fi
}
trap cleanup EXIT

if [ "$SHIP" = "1" ] && [ "$SKIP_GATE" != "1" ]; then
  if [ "$PARTIAL" = "1" ]; then
    echo "warning: --ship/--regress 配了 pytest 过滤参数，本次不是完整门（gate.json partial=1，报告标题会标注）" >&2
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

# 协调器构建作业：只构建基准 app（远程模式跳过内嵌后端），不启动实例。
if [ "$BUILD_ONLY" = "1" ]; then
  BUILD_ARGS=("$SLUG")
  if [ "$REMOTE" = "1" ]; then BUILD_ARGS+=(--remote-server); fi
  echo "==> [build] 构建基准 app（slug=${SLUG}）"
  "$TARGET_DIR/build_instance.sh" "${BUILD_ARGS[@]}"
  echo "==> [build] 完成：$INSTANCE"
  exit 0
fi

# —— 后端选择 ——
# --ship 永远从当前 worktree 自起（避免验到旧进程/别的 worktree 的代码），后端用独立
# SQLite 测试库（APP_ENV=test + 数据根在报告目录），不写共享 dev MySQL；--dev-server 优先
# 复用本 worktree 的 :8080（用它自己的库）；显式 XHAN_UITEST_DEV_SERVER 则校验归属。
SERVER=""
SERVER_PID=""
SERVER_LOG=""
SERVER_OWNED=0
FAKE_ARK_PID=""
FAKE_ARK_OWNED=0
FAKE_LLM_PID=""
FAKE_LLM_OWNED=0
FAKE_LLM_BASE_URL=""
FAULT_PROXY_PID=""
FAULT_PROXY_OWNED=0
FAULT_PROXY_URL=""

same_dir() {
  [ -d "$1" ] && [ -d "$2" ] || return 1
  [ "$(cd "$1" && pwd -P)" = "$(cd "$2" && pwd -P)" ]
}

start_own_server() {
  local env_out env_file borrowed port data_root fake_port_file fake_port fake_log
  if ! env_out=$(python3 "$TARGET_DIR/dev_auth.py" env-file --root "$ROOT" 2>/dev/null); then
    echo "error: 找不到启动后端用的 server/.env（当前 worktree 和主 worktree 都没有）" >&2
    return 1
  fi
  IFS=$'\t' read -r env_file borrowed <<< "$env_out"
  if [ "$borrowed" = "1" ]; then
    echo "warning: 当前 worktree 没有 server/.env，借用主 worktree 的（只读）：$env_file" >&2
  fi
  if [ -n "$PORT_START" ]; then
    port=$(python3 "$TARGET_DIR/dev_auth.py" free-port --start "$PORT_START" --count 10)
  else
    port=$(python3 "$TARGET_DIR/dev_auth.py" free-port)
  fi
  SERVER="http://localhost:$port"
  SERVER_LOG="$OUT/dev-server.log"
  data_root="$OUT/backend-data"
  # 后端二进制：每分支固定单份，覆盖更新（key 变了才重编，不再按 key 堆多份）。
  BIN_CACHE="$ROOT/.opencode/uitest/cache/backend"
  mkdir -p "$BIN_CACHE"
  KEY=$(python3 "$TARGET_DIR/build_cache.py" backend-key --root "$ROOT" 2>/dev/null || true)
  if [ -z "$KEY" ]; then
    KEY="fallback-$(date +%Y%m%d%H%M%S)"
  fi
  BIN="$BIN_CACHE/xhan-helper"
  echo "==> [dev] 从当前 worktree 起后端：${SERVER}（独立 SQLite 测试库）"
  if ! python3 "$TARGET_DIR/build_cache.py" current --dir "$BIN_CACHE" --key "$KEY"; then
    TMP="$BIN.tmp.$$"
    if ! (cd "$ROOT/server" && go build -o "$TMP" ./cmd/xhan-helper/) >> "$OUT/gate-dev.log" 2>&1; then
      rm -f "$TMP"
      echo "error: 后端编译失败（日志 $OUT/gate-dev.log）" >&2
      return 1
    fi
    mv "$TMP" "$BIN"
    python3 "$TARGET_DIR/build_cache.py" mark --dir "$BIN_CACHE" --key "$KEY"
  fi
  # 生图旅程只碰本地假方舟：不花钱、不依赖 Ark 账号权限。端口由内核分配后回写。
  fake_port_file="$OUT/fake-ark.port"
  fake_log="$OUT/fake-ark.requests.jsonl"
  rm -f "$fake_port_file" "$fake_log"
  python3 "$TARGET_DIR/fake_ark.py" --port-file "$fake_port_file" --log-file "$fake_log" >> "$OUT/fake-ark.log" 2>&1 &
  FAKE_ARK_PID=$!
  FAKE_ARK_OWNED=1
  for _ in $(seq 1 50); do
    [ -s "$fake_port_file" ] && break
    if ! kill -0 "$FAKE_ARK_PID" 2>/dev/null; then
      echo "error: 假方舟启动失败（看 $OUT/fake-ark.log）" >&2
      return 1
    fi
    sleep 0.1
  done
  fake_port=$(cat "$fake_port_file" 2>/dev/null || true)
  if [ -z "$fake_port" ]; then
    echo "error: 假方舟 5s 内没有写出端口（看 $OUT/fake-ark.log）" >&2
    return 1
  fi
  export XHAN_UITEST_FAKE_IMAGE_GEN=1
  export XHAN_UITEST_FAKE_ARK_LOG="$fake_log"
  (
    cd "$ROOT/server" || exit 1
    set -a
    . "$env_file"
    set +a
    # 假方舟环境放在 source 之后：.env 里即使有同名变量也不能把测试指向真实 Ark。
    export XHAN_IMAGE_GEN_ENABLED=1
    export XHAN_IMAGE_GEN_BASE_URL="http://127.0.0.1:$fake_port"
    export XHAN_IMAGE_GEN_API_KEY="uitest-fake-key"
    if [ -n "${FAKE_LLM_BASE_URL:-}" ]; then
      export XHAN_LLM_BASE_URL="$FAKE_LLM_BASE_URL"
      export XHAN_LLM_MODEL="uitest-fake-llm"
      export XHAN_EMBEDDING_BASE_URL="$FAKE_LLM_BASE_URL"
      export XHAN_EMBEDDING_MODEL="uitest-fake-embedding"
      export XHAN_EMBEDDING_API_KEY="uitest-fake-key"
    fi
    export APP_ENV=test XHAN_SERVER_PORT="$port" XHAN_LOCAL_DATA_ROOT="$data_root" XHAN_DISABLE_BACKGROUND_TASKS=1
    exec "$BIN" >> "$SERVER_LOG" 2>&1
  ) &
  SERVER_PID=$!
  SERVER_OWNED=1
  echo "$SERVER_PID" > "$OUT/dev-server.pid"
  # 端口是 bind→close→再启动的 TOCTOU：核对监听 PID 必须是自己，绝不静默验别人的后端。
  sleep 0.3
  for _ in $(seq 1 50); do
    owner=$(lsof -nP -iTCP:"$port" -sTCP:LISTEN -t 2>/dev/null | head -1 || true)
    if [ -n "$owner" ]; then
      if [ "$owner" != "$SERVER_PID" ]; then
        echo "error: 端口 ${port} 被 pid ${owner} 抢走，不是自起的后端（${SERVER_PID}）" >&2
        return 1
      fi
      return 0
    fi
    if ! kill -0 "$SERVER_PID" 2>/dev/null; then
      echo "error: 自起后端已退出（看 ${SERVER_LOG}）" >&2
      return 1
    fi
    sleep 0.2
  done
  echo "error: 自起后端 10s 内没有监听端口 ${port}（看 ${SERVER_LOG}）" >&2
  return 1
}

check_server_owner() {
  local cwd
  cwd=$(python3 "$TARGET_DIR/dev_auth.py" server-cwd --server "$SERVER" 2>/dev/null || true)
  if [ -n "$cwd" ] && ! same_dir "$cwd" "$ROOT/server"; then
    if [ "$ALLOW_FOREIGN" = "1" ]; then
      echo "warning: 外部服务器属于 ${cwd}，不是当前 worktree（按 --allow-foreign-server 放行）" >&2
      return 0
    fi
    echo "error: ${SERVER} 的后端属于 ${cwd}，不是当前 worktree（${ROOT}/server）" >&2
    echo "       去掉 XHAN_UITEST_DEV_SERVER 让门自起，或加 --allow-foreign-server 显式接受" >&2
    return 1
  fi
  if [ -z "$cwd" ]; then
    if [ "$ALLOW_FOREIGN" = "1" ]; then
      echo "warning: 定位不到 $SERVER 的监听进程（按 --allow-foreign-server 放行）" >&2
      return 0
    fi
    echo "error: 定位不到 $SERVER 的监听进程；远程/容器服务器需加 --allow-foreign-server" >&2
    return 1
  fi
}

start_fake_llm() {
  local port_file="$OUT/fake-llm.port" log_file="$OUT/fake-llm.requests.jsonl"
  rm -f "$port_file" "$log_file"
  python3 "$TARGET_DIR/fake_llm.py" --port-file "$port_file" --log-file "$log_file" \
    >> "$OUT/fake-llm.log" 2>&1 &
  FAKE_LLM_PID=$!
  FAKE_LLM_OWNED=1
  for _ in $(seq 1 50); do
    [ -s "$port_file" ] && break
    if ! kill -0 "$FAKE_LLM_PID" 2>/dev/null; then
      echo "error: 假 LLM 启动失败（看 $OUT/fake-llm.log）" >&2
      return 1
    fi
    sleep 0.1
  done
  local port
  port=$(cat "$port_file" 2>/dev/null || true)
  if [ -z "$port" ]; then
    echo "error: 假 LLM 5s 内没有写出端口（看 $OUT/fake-llm.log）" >&2
    return 1
  fi
  FAKE_LLM_BASE_URL="http://127.0.0.1:$port"
  echo "==> [fake-llm] 脚本化 LLM：$FAKE_LLM_BASE_URL"
}

start_fault_proxy() {
  local port_file="$OUT/fault-proxy.port"
  rm -f "$port_file"
  python3 "$TARGET_DIR/fault_proxy.py" --target "$SERVER" \
    --port-file "$port_file" --log-file "$OUT/fault-proxy.jsonl" \
    >> "$OUT/fault-proxy.log" 2>&1 &
  FAULT_PROXY_PID=$!
  FAULT_PROXY_OWNED=1
  for _ in $(seq 1 50); do
    [ -s "$port_file" ] && break
    if ! kill -0 "$FAULT_PROXY_PID" 2>/dev/null; then
      echo "error: 故障代理启动失败（看 $OUT/fault-proxy.log）" >&2
      return 1
    fi
    sleep 0.1
  done
  local port
  port=$(cat "$port_file" 2>/dev/null || true)
  if [ -z "$port" ]; then
    echo "error: 故障代理 5s 内没有写出端口（看 $OUT/fault-proxy.log）" >&2
    return 1
  fi
  FAULT_PROXY_URL="http://127.0.0.1:$port"
  echo "==> [regress] 故障代理：$FAULT_PROXY_URL -> $SERVER"
}

# 远程测试模式：准备后端并注册独立测试用户。失败 = UI 未验（exit 3），不假绿。
if [ "$REMOTE" = "1" ]; then
  DEV_START=$(date +%s)
  DEV_RC=0
  if [ "$FAKE_LLM" = "1" ]; then
    start_fake_llm || DEV_RC=1
  fi
  if [ "$SHIP" = "1" ]; then
    # 门只认当前 worktree 的代码：环境里残留的显式服务器可能指向旧进程，忽略。
    if [ -n "$EXPLICIT_SERVER" ]; then
      echo "warning: --ship 忽略 XHAN_UITEST_DEV_SERVER（${EXPLICIT_SERVER}），始终从当前 worktree 自起" >&2
    fi
    start_own_server || DEV_RC=1
  elif [ "$OWN_SERVER" = "1" ]; then
    start_own_server || DEV_RC=1
  elif [ -n "$EXPLICIT_SERVER" ]; then
    SERVER="$EXPLICIT_SERVER"
    check_server_owner || DEV_RC=1
    SERVER_LOG=$(python3 "$TARGET_DIR/dev_auth.py" server-log --server "$SERVER" 2>/dev/null || true)
  else
    CANDIDATE="http://localhost:8080"
    CWD=$(python3 "$TARGET_DIR/dev_auth.py" server-cwd --server "$CANDIDATE" 2>/dev/null || true)
    if [ -n "$CWD" ] && same_dir "$CWD" "$ROOT/server"; then
      SERVER="$CANDIDATE"
      SERVER_LOG=$(python3 "$TARGET_DIR/dev_auth.py" server-log --server "$SERVER" 2>/dev/null || true)
      echo "==> [dev] 复用当前 worktree 的 :8080"
    else
      start_own_server || DEV_RC=1
    fi
  fi
  APP_SERVER="$SERVER"
  if [ "$DEV_RC" = "0" ] && [ "$REGRESS" = "1" ]; then
    start_fault_proxy || DEV_RC=1
    if [ -n "$FAULT_PROXY_URL" ]; then APP_SERVER="$FAULT_PROXY_URL"; fi
  fi
  if [ "$DEV_RC" = "0" ]; then
    set +e
    python3 "$TARGET_DIR/dev_auth.py" prepare --slug "$SLUG" --server "$SERVER" \
      --app-server "$APP_SERVER" --out "$OUT/dev-auth.json" \
      2>&1 | tee -a "$OUT/gate-dev.log"
    DEV_RC=${PIPESTATUS[0]}
    set -e
  fi
  if [ "$DEV_RC" = "0" ]; then
    set +e
    python3 "$TARGET_DIR/seed.py" --server "$SERVER" --auth "$OUT/dev-auth.json" \
      2>&1 | tee -a "$OUT/gate-dev.log"
    DEV_RC=${PIPESTATUS[0]}
    set -e
  fi
  record_gate_result "dev" "后端 + 测试用户 + 基线种子（${SERVER:-未启动}）" "$DEV_RC" \
    "$(( $(date +%s) - DEV_START ))" "gate-dev.log"
  if [ "$DEV_RC" -ne 0 ]; then
    echo "error: 后端不可用 / 测试用户注册失败 / 种子写入失败 → UI 未验" >&2
    exit 3
  fi
fi

UI_START=$(date +%s)
if [ "$NO_APP" = "1" ]; then
  # API worker：不启动 App，但报告仍需要一个实例清单占位（不能伪造 pid）。
  python3 - "$INSTANCE" "$SLUG" <<'PY'
import json, sys
from pathlib import Path
path, slug = sys.argv[1:3]
Path(path).parent.mkdir(parents=True, exist_ok=True)
Path(path).write_text(json.dumps({
    "slug": slug,
    "note": "API worker（未启动 App）",
    "remote_server": True,
}, ensure_ascii=False, indent=2) + "\n")
PY
  echo "==> [api] 不启动 App（slug=${SLUG}）"
else
  BUILD_ARGS=("$SLUG" --launch --bridge)
  if [ "$REMOTE" = "1" ]; then BUILD_ARGS+=(--remote-server); fi
  if [ -n "$APP_REUSE" ]; then BUILD_ARGS+=(--reuse "$APP_REUSE"); fi
  "$TARGET_DIR/build_instance.sh" "${BUILD_ARGS[@]}"
fi

export XHAN_UITEST_SLUG="$SLUG"
export XHAN_UITEST_OUT="$OUT"
if [ "$REMOTE" = "1" ]; then
  export XHAN_UITEST_REMOTE_SERVER=1
  export XHAN_UITEST_DEV_SERVER="$SERVER"
  export XHAN_UITEST_DEV_LOG="$SERVER_LOG"
  export XHAN_UITEST_AUTH_FILE="$OUT/dev-auth.json"
fi
if [ -n "$FAULT_PROXY_URL" ]; then
  export XHAN_UITEST_FAULT_PROXY="$FAULT_PROXY_URL"
fi
if [ "$REGRESS" = "1" ]; then
  export XHAN_UITEST_FULL=1
fi
if [ "$SHIP" = "1" ]; then
  echo "==> [ui] 侵入用例开跑前会等电脑空闲 ${XHAN_UITEST_IDLE_MIN:-5}s；用户操作中会跳过（XHAN_UITEST_IDLE_GUARD=0 关闭）"
fi
if [ "$SAFE" = "1" ]; then
  if [ ${#PYTEST_ARGS[@]} -gt 0 ]; then
    for arg in "${PYTEST_ARGS[@]}"; do
      if [ "$arg" = "-m" ] || [[ "$arg" == -m* ]]; then
        echo "error: --safe 会强制 -m \"not regress and not intrusive\"，不要再手写 -m" >&2
        exit 2
      fi
    done
  fi
  PYTEST_ARGS+=(-m "not regress and not intrusive")
fi
# 真实 LLM 旅程的单个 turn 就允许 150s，180s 太紧；其它档保持 180s。
PYTEST_TIMEOUT_ARGS=(--timeout "$TEST_TIMEOUT" -o "faulthandler_timeout=$FAULTHANDLER_TIMEOUT")
set +e
if [ ${#PYTEST_ARGS[@]} -gt 0 ]; then
  (cd "$SCRIPT_DIR" && python3 -m pytest tests/xhan_helper -q "${PYTEST_TIMEOUT_ARGS[@]}" "${PYTEST_ARGS[@]}" --junitxml="$OUT/pytest.xml") 2>&1 | tee "$OUT/pytest.log"
elif [ "$REGRESS" = "1" ]; then
  (cd "$SCRIPT_DIR" && python3 -m pytest tests/xhan_helper -q "${PYTEST_TIMEOUT_ARGS[@]}" --junitxml="$OUT/pytest.xml") 2>&1 | tee "$OUT/pytest.log"
elif [ "$SHIP" = "1" ]; then
  (cd "$SCRIPT_DIR" && python3 -m pytest tests/xhan_helper -q "${PYTEST_TIMEOUT_ARGS[@]}" -m "not regress" --junitxml="$OUT/pytest.xml") 2>&1 | tee "$OUT/pytest.log"
else
  (cd "$SCRIPT_DIR" && python3 -m pytest tests/xhan_helper -q "${PYTEST_TIMEOUT_ARGS[@]}" -m "not regress and not intrusive" --junitxml="$OUT/pytest.xml") 2>&1 | tee "$OUT/pytest.log"
fi
PYTEST_RC=${PIPESTATUS[0]}
if [ "$NO_APP" = "1" ]; then
  echo "PASS cef_check (skipped: no app)" > "$OUT/cef.log"
  CEF_RC=0
else
  (cd "$SCRIPT_DIR" && node "$TARGET_DIR/cef_check.cjs" "$SLUG") > "$OUT/cef.log" 2>&1
  CEF_RC=$?
fi
set -e
if [ "$CEF_RC" -ne 0 ]; then
  if ! python3 -m uitest.drivers.artifacts --slug "$SLUG" --instance "$INSTANCE" --out "$OUT" --name cef_check; then
    echo "warning: CEF 失败现场落盘失败" >&2
  fi
fi

RC=0
if [ "$PYTEST_RC" -ne 0 ] || [ "$CEF_RC" -ne 0 ]; then RC=1; fi

if [ "$SHIP" = "1" ]; then
  UI_SECONDS=$(( $(date +%s) - UI_START ))
  record_gate_result "ui" "UI 套件（build + pytest + CDP）" "$RC" "$UI_SECONDS" "pytest.log"
fi


if ! python3 -m uitest.drivers.report \
  --slug "$SLUG" \
  --title "$REPORT_TITLE" \
  --tests-dir "$SCRIPT_DIR/tests/xhan_helper" \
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
