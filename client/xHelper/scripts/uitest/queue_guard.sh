#!/bin/bash
# 设备队列守卫：daemon 活跃时拒绝直接跑设备门，退出 2 并提示改用 uitestd submit。
# 用法：. "$SCRIPT_DIR/queue_guard.sh"
#       uitestd_guard_or_exit "$ROOT" "--fast" "run_parallel.sh" || exit 2
uitestd_guard_or_exit() {
  local root="$1" mode_hint="$2" label="$3"
  if [ -n "${XHAN_UITEST_QUEUE_JOB:-}" ]; then
    return 0
  fi
  local out rc
  if out=$(python3 -m uitest.drivers.uitestd probe 2>/dev/null); then
    rc=0
  else
    rc=$?
  fi
  if [ "$rc" -eq 1 ] && [ "$out" = "inactive" ]; then
    return 0
  fi
  if [ "$rc" -ne 0 ]; then
    echo "warning: 设备队列 probe 异常（rc=${rc}），按 daemon 活跃处理避免绕过队列" >&2
  fi
  echo "error: 设备队列 daemon 正在运行，直接执行 ${label} 已被禁用" >&2
  echo "请改用队列提交：$root/client/xHelper/scripts/uitest/uitestd submit --worktree \"$root\" $mode_hint" >&2
  return 2
}
