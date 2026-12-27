#!/bin/bash
# 浏览器无痕模式 UI 候选离屏渲染：真 SwiftUI 渲成 PNG（不做 HTML 预览）。
# 无痕新标签页本身就是 HTML，用 headless Chrome 截同一份候选 HTML。
#
# 用法：client/xHelper/scripts/snapshot-incognito.sh [输出目录]
#       默认 $TMPDIR/incognito-snapshot
#
# 只信布局 / 图标语义 / token：底图与材质是近似色块，最终观感以 Xcode 真机为准。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
OUT_DIR="${1:-${TMPDIR:-/tmp}/incognito-snapshot}"
TMP="${TMPDIR:-/tmp}/incognito-build"
APP="$TMP/IncognitoSnap.app"
BIN="$APP/Contents/MacOS/IncognitoSnap"

mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources" "$OUT_DIR"

cat > "$APP/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>IncognitoSnap</string>
<key>CFBundleIdentifier</key><string>local.incognitosnap</string>
<key>CFBundleName</key><string>IncognitoSnap</string>
<key>CFBundlePackageType</key><string>APPL</string>
</dict></plist>
PLIST

echo "编译 snapshot-incognito.swift ..."
cp "$HERE/snapshot-incognito.swift" "$TMP/main.swift"
xcrun swiftc -O -o "$BIN" "$TMP/main.swift" -framework SwiftUI -framework AppKit
"$BIN" "$OUT_DIR"

# 无痕新标签页（Chrome 风格：始终深灰底）
HTML="$OUT_DIR/incognito-newtab.html"
cat > "$HTML" <<'HTML'
<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8"><title>无痕模式</title>
<meta name="viewport" content="width=device-width,initial-scale=1">
<style>
html,body{height:100%}
body{margin:0;background:#202124;color:#e8eaed;font-family:-apple-system,BlinkMacSystemFont,'PingFang SC',sans-serif;display:flex;align-items:center;justify-content:center}
.wrap{width:min(520px,80vw);padding-bottom:40px}
.hero{display:flex;align-items:center;gap:14px;margin-bottom:24px}
.hero svg{width:44px;height:44px;flex:none}
h1{font-size:22px;font-weight:500;margin:0;letter-spacing:.2px}
ul{margin:0;padding-left:20px;color:#9aa0a6;font-size:13px;line-height:1.55}
li{margin:0 0 8px}
.foot{margin-top:20px;font-size:12px;color:#9aa0a6;padding-top:14px;border-top:1px solid #3c4043}
</style></head><body>
<div class="wrap">
  <div class="hero">
    <svg viewBox="0 0 48 48" fill="none" stroke="#e8eaed" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
      <circle cx="15" cy="27" r="7.5"/><circle cx="33" cy="27" r="7.5"/>
      <path d="M22.5 26c1-1.4 2-1.4 3 0"/>
      <path d="M7.6 25.5L4 20"/><path d="M40.4 25.5L44 20"/>
    </svg>
    <h1>您已进入无痕模式</h1>
  </div>
  <ul>
    <li>不会保存您的浏览记录、Cookie 和网站数据</li>
    <li>网站、您的雇主或学校以及您的互联网服务提供商仍可能看到您的活动</li>
    <li>下载的文件和收藏会保留在此设备上</li>
  </ul>
  <div class="foot">关闭所有无痕标签页后，此会话的 Cookie 与网站数据会被清除。</div>
</div>
</body></html>
HTML

CHROME="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
if [ -x "$CHROME" ]; then
  "$CHROME" --headless=new --disable-gpu --hide-scrollbars --force-device-scale-factor=2 \
    --window-size=900,700 --screenshot="$OUT_DIR/04-incognito-newtab.png" "file://$HTML" >/dev/null 2>&1
  echo "✓ $OUT_DIR/04-incognito-newtab.png"
else
  echo "跳过新标签页截图（未找到 Google Chrome），HTML 在：$HTML" >&2
fi

echo "截图目录: ${OUT_DIR}"
