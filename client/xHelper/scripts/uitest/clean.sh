#!/bin/bash
# 清理 UI 测试可再生产物；默认保留最近 5 份 run、3 个后端二进制缓存。
#   scripts/uitest/clean.sh --dry-run
#   scripts/uitest/clean.sh --all
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
export PYTHONPATH="$SCRIPT_DIR/..${PYTHONPATH:+:$PYTHONPATH}"
exec python3 -m uitest.targets.xhan_helper.clean --root "$ROOT" "$@"
