#!/bin/bash
# 一条命令跑 P0b：构建/启动测试实例（带 bridge + CDP）→ pytest → CEF/Playwright → 离线 HTML。
#
#   scripts/uitest/run_uitest.sh [slug]
#
# 依赖：python3 + pytest（pip install --user pytest）、node + 全局 playwright。
# 结果落在 .opencode/html/uitest-p0b/<时间戳>/（不进 git）。
set -euo pipefail

SLUG="${1:-uitest-probe}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# 一个实例同时只跑一套用例（跨 worktree 生效）
if [ "${XHAN_INSTANCE_LOCKED:-0}" != "1" ]; then
  exec python3 "$SCRIPT_DIR/locks.py" run "instance:$SLUG" -- \
    env XHAN_INSTANCE_LOCKED=1 "$0" "$@"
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

"$SCRIPT_DIR/build_instance.sh" "$SLUG" --launch --bridge
mkdir -p "$OUT"

export XHAN_UITEST_SLUG="$SLUG"
set +e
(cd "$SCRIPT_DIR" && python3 -m pytest tests -q --junitxml="$OUT/pytest.xml") 2>&1 | tee "$OUT/pytest.log"
PYTEST_RC=${PIPESTATUS[0]}
(cd "$SCRIPT_DIR" && node cef_check.cjs "$SLUG") > "$OUT/cef.log" 2>&1
CEF_RC=$?
set -e

INSTANCE="$ROOT/.opencode/uitest/instances/$SLUG.json"
RC=0
if [ "$PYTEST_RC" -ne 0 ] || [ "$CEF_RC" -ne 0 ]; then RC=1; fi

# 无论报告成功与否都停实例（8GB 机不养闲进程）；要留着手工点，XHAN_KEEP_INSTANCE=1。
cleanup() {
  if [ "${XHAN_KEEP_INSTANCE:-0}" = "1" ]; then return; fi
  (cd "$SCRIPT_DIR" && python3 - "$SLUG" <<'PY'
import sys
from bridge_client import Bridge
try:
    Bridge.for_slug(sys.argv[1]).quit()
except Exception:
    pass
PY
  ) || true
  PID=$(jq -r '.pid // empty' "$INSTANCE" 2>/dev/null || true)
  if [ -n "$PID" ]; then
    for _ in $(seq 1 20); do kill -0 "$PID" 2>/dev/null || break; sleep 0.5; done
    if kill -0 "$PID" 2>/dev/null; then
      kill "$PID" 2>/dev/null || true
      sleep 1
    fi
  fi
  APP=$(jq -r '.app // empty' "$INSTANCE" 2>/dev/null || true)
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
    echo "==> 已停止实例"
  else
    echo "warning: 实例未退出（pid=$PID），保留 $BRIDGE_FILE" >&2
  fi
}
trap cleanup EXIT

if ! python3 "$SCRIPT_DIR/report.py" \
  --slug "$SLUG" \
  --junit "$OUT/pytest.xml" \
  --cef-log "$OUT/cef.log" \
  --instance "$INSTANCE" \
  --out "$OUT/report.html"; then
  echo "warning: 报告生成失败" >&2
  RC=1
fi
echo "==> 报告：$OUT/report.html"

exit "$RC"
