#!/bin/bash
# MCP 管理面板离屏渲染自检：把真 SwiftUI 视图（MCPSettingsView / MCPServerFormView / MCPImportView）
# 按浅/深色渲成 PNG，不给 HTML mockup。
#
# 用法：client/xHelper/scripts/snapshot-mcp-settings.sh [输出目录]
#       默认 $TMPDIR/mcp-settings-snapshot
#
# 为什么要一个 .app 壳：视图用 Color("appAccent") 这类 token，靠 asset catalog 解析；
# 裸可执行文件的 Bundle.main 找不到 Assets.car，颜色会解析成透明（踩过）。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
MAC="$HERE/../xHelperMac"
ASSETS="$MAC/Assets.xcassets"
OUT_DIR="${1:-${TMPDIR:-/tmp}/mcp-settings-snapshot}"
TMP="${TMPDIR:-/tmp}/mcp-settings-build"
APP="$TMP/MCPSettingsSnap.app"
BIN="$APP/Contents/MacOS/MCPSettingsSnap"

[ -d "$ASSETS" ] || { echo "找不到 $ASSETS"; exit 1; }

mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources" "$OUT_DIR"

echo "编译 Assets.car ..."
xcrun actool "$ASSETS" --compile "$APP/Contents/Resources" --platform macosx \
  --minimum-deployment-target 13.0 --output-format human-readable-text >/dev/null

cat > "$APP/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>MCPSettingsSnap</string>
<key>CFBundleIdentifier</key><string>local.mcpsettingssnap</string>
<key>CFBundleName</key><string>MCPSettingsSnap</string>
<key>CFBundlePackageType</key><string>APPL</string>
</dict></plist>
PLIST

echo "编译 snapshot-mcp-settings.swift ..."
# 拷成 main.swift：swiftc 只认这个文件名里的顶层代码当入口
cp "$HERE/snapshot-mcp-settings.swift" "$TMP/main.swift"
xcrun swiftc -O -D DEBUG -o "$BIN" "$TMP/main.swift" \
  "$MAC/MCPSettingsView.swift" \
  "$MAC/MCPSettingsView+Previews.swift" \
  "$MAC/SettingsStyle.swift" \
  -framework SwiftUI -framework AppKit

"$BIN" "$OUT_DIR"
echo "截图目录: ${OUT_DIR}"
