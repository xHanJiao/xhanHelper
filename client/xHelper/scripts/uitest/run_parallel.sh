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
#   scripts/uitest/run_parallel.sh --slots 3      # 覆盖 uitest.json / XHAN_UITEST_APP_SLOTS
#   scripts/uitest/run_nightly.sh                 # 睡前手动入口（先等空闲，再选档）
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
exec env PYTHONPATH="$SCRIPT_DIR/.." python3 -m uitest.drivers.coordinator "$@"
