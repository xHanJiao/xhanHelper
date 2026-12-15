#!/bin/bash
# 睡前手动入口：等电脑空闲 → 按白天 --fast 结果选 deep/regress → 报告落 uitest-nightly。
#
#   scripts/uitest/run_nightly.sh                 # auto：fast 绿且源码未变只补 deep，否则完整回归
#   scripts/uitest/run_nightly.sh --deep          # 明确跑侵入 + slow
#   scripts/uitest/run_nightly.sh --intrusive     # 明确只跑侵入档
#   scripts/uitest/run_nightly.sh --regress       # 明确跑完整回归
#   scripts/uitest/run_nightly.sh --wait 300 --timeout 1800
#
# 不装 cron：只有用户明确说“跑夜间回归”时才执行。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
export PYTHONPATH="$SCRIPT_DIR/..${PYTHONPATH:+:$PYTHONPATH}"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
OUT_ROOT="$ROOT/.opencode/html/uitest-nightly"

MODE="auto"
WAIT=300
TIMEOUT=1800

while [ $# -gt 0 ]; do
  case "$1" in
    --intrusive) MODE="intrusive"; shift ;;
    --deep) MODE="deep"; shift ;;
    --regress) MODE="regress"; shift ;;
    --auto) MODE="auto"; shift ;;
    --wait) WAIT="${2:?--wait 需要秒数}"; shift 2 ;;
    --timeout) TIMEOUT="${2:?--timeout 需要秒数}"; shift 2 ;;
    --out-root) OUT_ROOT="${2:?--out-root 需要目录}"; shift 2 ;;
    -h|--help)
      sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
      exit 0 ;;
    *) echo "error: 未知参数 $1" >&2; exit 2 ;;
  esac
done

# daemon 活跃时交给设备队列（轮到执行时才按该 worktree 的 fast 标记选档）。
if [ -z "${XHAN_UITEST_QUEUE_JOB:-}" ] && "$SCRIPT_DIR/uitestd" probe >/dev/null 2>&1; then
  echo "==> 设备队列活跃：提交 --$MODE 作业并等待"
  exec "$SCRIPT_DIR/uitestd" submit --worktree "$ROOT" "--$MODE" --out-root "$OUT_ROOT" --wait
fi

# 等待和跑测试期间都别睡；-w $$ 在本脚本退出（含 exec 后）时自动结束。
caffeinate -dimsu -w $$ &

echo "==> 等电脑空闲 ${WAIT}s（最多等 ${TIMEOUT}s）"
if ! python3 -m uitest.drivers.user_idle --wait "$WAIT" --timeout "$TIMEOUT"; then
  echo "error: 电脑仍在使用或读不到空闲时间，夜间任务未启动" >&2
  exit 1
fi

if [ "$MODE" = "auto" ]; then
  MODE="$(python3 -m uitest.drivers.nightly decide)"
fi
if [ "$MODE" = "skip" ]; then
  echo "==> 跳过夜间回归：白天 --fast 是红的，先修"
  exit 0
fi

case "$MODE" in
  intrusive|deep|regress) ;;
  *) echo "error: 未知模式 $MODE" >&2; exit 2 ;;
esac

mkdir -p "$OUT_ROOT"
echo "==> 夜间门：--$MODE（$(date '+%F %T')）"
exec "$SCRIPT_DIR/run_parallel.sh" "--$MODE" --out-root "$OUT_ROOT"
