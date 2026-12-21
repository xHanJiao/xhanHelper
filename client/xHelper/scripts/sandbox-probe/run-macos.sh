#!/bin/sh
# 一键跑 macOS WKWebView 沙箱探针：校验 fixtures → 生成 canonical → 编译并运行离屏探针。
# 先另开终端启动 canary：python3 canary_server.py
# 用法：./run-macos.sh [--only H01,H09] [--canary-http http://127.0.0.1:39479]
set -eu
DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$DIR"
[ -f .cache/canary.pid ] && kill -0 "$(cat .cache/canary.pid)" 2>/dev/null || {
  echo "提示：canary_server.py 似乎未运行（另开终端执行：python3 $DIR/canary_server.py &）" >&2
}
python3 prepare_fixtures.py
mkdir -p .cache
xcrun swiftc -O probe-macos.swift -o .cache/probe-macos
exec ./.cache/probe-macos --manifest fixtures/manifest.json --canonical-dir .cache/canonical "$@"
