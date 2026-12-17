#!/bin/bash
# 清理 UI 测试可再生产物；默认保留最新 1 份 run 与单份后端二进制，
# 不删共享 SourcePackages/CEF 缓存和 daemon locks。
#   scripts/uitest/clean.sh --dry-run
#   scripts/uitest/clean.sh --all   # 另清 CEF 缓存与本 worktree 的 DerivedData
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
export PYTHONPATH="$SCRIPT_DIR/..${PYTHONPATH:+:$PYTHONPATH}"
exec python3 -m uitest.targets.xhan_helper.clean --root "$ROOT" "$@"
