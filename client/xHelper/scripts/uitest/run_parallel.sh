#!/bin/bash
# 并行门：构建一次 → 按资源类发作业包（safe 并行 / exclusive drain / api 不占 App）→ 汇总报告。
#
#   scripts/uitest/run_parallel.sh                # 安全档
#   scripts/uitest/run_parallel.sh --fast         # 日常快档（排除侵入与 slow 大数据）
#   scripts/uitest/run_parallel.sh --ship         # 验收门（safe 并行 + exclusive 独占）
#   scripts/uitest/run_parallel.sh --intrusive    # 只跑侵入档
#   scripts/uitest/run_parallel.sh --deep         # 夜间补差集：侵入 + slow
#   scripts/uitest/run_parallel.sh --regress      # 完整回归（再加 API worker）
#   scripts/uitest/run_parallel.sh --plan-only    # 只打印作业包，不构建/不跑
#   scripts/uitest/run_parallel.sh --slots 2      # 覆盖 uitest.json / XHAN_UITEST_APP_SLOTS
#   scripts/uitest/run_nightly.sh                 # 睡前手动入口（按 fast 结果选档）
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
export PYTHONPATH="$SCRIPT_DIR/..${PYTHONPATH:+:$PYTHONPATH}"
PLAN_ONLY=0
for arg in "$@"; do
  [ "$arg" = "--plan-only" ] && PLAN_ONLY=1
done

# 设备队列守卫：daemon 活跃时拒绝直接跑（0.1s 退出 2，提示 submit）；队列子进程与 --plan-only 放行。
if [ "$PLAN_ONLY" != "1" ]; then
  MODE_HINT="--safe"
  TARGETED=0
  NEW_HINT=0
  BASE_HINT=""
  ONLY_HINT=""
  ARGS=("$@")
  argc=$#
  i=0
  while [ "$i" -lt "$argc" ]; do
    arg="${ARGS[$i]}"
    case "$arg" in
      --safe|--fast|--ship|--intrusive|--deep|--regress) MODE_HINT="$arg" ;;
      --targeted) TARGETED=1 ;;
      --new)
        TARGETED=1
        NEW_HINT=1 ;;
      --base)
        if [ $((i + 1)) -lt "$argc" ]; then
          BASE_HINT="${ARGS[$((i + 1))]}"
          i=$((i + 1))
        fi ;;
      --base=*) BASE_HINT="${arg#--base=}" ;;
      --only)
        if [ $((i + 1)) -lt "$argc" ]; then
          next="${ARGS[$((i + 1))]}"
          ONLY_HINT="${ONLY_HINT:+$ONLY_HINT }--only \"$next\""
          TARGETED=1
          i=$((i + 1))
        fi ;;
      --only=*)
        next="${arg#--only=}"
        ONLY_HINT="${ONLY_HINT:+$ONLY_HINT }--only \"$next\""
        TARGETED=1 ;;
    esac
    i=$((i + 1))
  done
  if [ "$TARGETED" = "1" ]; then
    SELECT_HINT=""
    if [ "$NEW_HINT" = "1" ]; then
      SELECT_HINT="--new"
      if [ -n "$BASE_HINT" ]; then
        SELECT_HINT="$SELECT_HINT --base \"$BASE_HINT\""
      fi
    fi
    if [ -n "$ONLY_HINT" ]; then
      SELECT_HINT="${SELECT_HINT:+$SELECT_HINT }$ONLY_HINT"
    fi
    if [ -n "$SELECT_HINT" ]; then
      MODE_HINT="$SELECT_HINT"
    else
      MODE_HINT="--new"
    fi
  fi
  # shellcheck source=queue_guard.sh
  . "$SCRIPT_DIR/queue_guard.sh"
  if ! uitestd_guard_or_exit "$ROOT" "$MODE_HINT" "run_parallel.sh"; then
    exit 2
  fi
fi

if [ "$PLAN_ONLY" != "1" ]; then
  MIN_FREE_GB="${XHAN_UITEST_MIN_FREE_GB:-15}"
  AVAIL_KB=$(df -k /System/Volumes/Data 2>/dev/null | awk 'NR==2 {print $4}')
  if [ -n "$AVAIL_KB" ] && [ "$AVAIL_KB" -lt $((MIN_FREE_GB * 1024 * 1024)) ]; then
    echo "error: 可用空间不足 ${MIN_FREE_GB}G（当前 $((AVAIL_KB / 1024 / 1024))G）；先跑 make uitest-clean" >&2
    exit 3
  fi
  # 每分支固定工作区预算（默认 4G，可配 uitest.json/branch_budget_gb 或 env）。
  python3 -m uitest.targets.xhan_helper.workspace enforce --root "$ROOT"
fi

rc=0
python3 -m uitest.drivers.coordinator "$@" || rc=$?
if [ "$PLAN_ONLY" != "1" ]; then
  # 每次 run 后只保留最近几份报告；slots/backend-data 不再占着盘。
  python3 -m uitest.targets.xhan_helper.clean --root "$ROOT" --runs-only >/dev/null 2>&1 || true
fi
exit "$rc"
