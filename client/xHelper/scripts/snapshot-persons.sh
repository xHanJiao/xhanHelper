#!/bin/bash
# 人物面板/聊天人物卡离屏渲染自检：把真 SwiftUI 叶子视图渲成 PNG（浅/深色）。
#
# 用法：client/xHelper/scripts/snapshot-persons.sh [输出目录] [light|dark|both]
#       默认 $TMPDIR/persons-snapshot + both
#
# 只编译无网络叶子视图（不编 PersonViewModel / APIClient / PersonListView，避免 .task 拉网络覆盖 mock）。
# 同 snapshot-cardstrip.sh：actool 编 Assets.car 塞进最小 .app，NSHostingView 真视图树出图。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
SHARED="$HERE/../xHelper/Shared"
ASSETS="$HERE/../xHelperMac/Assets.xcassets"
OUT_DIR="${1:-${TMPDIR:-/tmp}/persons-snapshot}"
MODE="${2:-both}"
TMP="${TMPDIR:-/tmp}/persons-build"
APP="$TMP/PersonsSnap.app"
BIN="$APP/Contents/MacOS/PersonsSnap"

[ -d "$ASSETS" ] || { echo "找不到 $ASSETS"; exit 1; }

mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources" "$OUT_DIR"

echo "编译 Assets.car ..."
xcrun actool "$ASSETS" --compile "$APP/Contents/Resources" --platform macosx \
  --minimum-deployment-target 13.0 --output-format human-readable-text >/dev/null

cat > "$APP/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>PersonsSnap</string>
<key>CFBundleIdentifier</key><string>local.personssnap</string>
<key>CFBundleName</key><string>PersonsSnap</string>
<key>CFBundlePackageType</key><string>APPL</string>
</dict></plist>
PLIST

echo "编译 snapshot-persons.swift ..."
cp "$HERE/snapshot-persons.swift" "$TMP/main.swift"
xcrun swiftc -O -o "$BIN" "$TMP/main.swift" \
  "$SHARED/Models/PersonModels.swift" \
  "$SHARED/LocalArtifacts/PersonRef.swift" \
  "$SHARED/Views/PersonCardView.swift" \
  "$SHARED/Views/PersonDetailContent.swift" \
  "$SHARED/Views/PersonRefCard.swift" \
  "$SHARED/Views/ChatRefCard.swift" \
  "$SHARED/Views/CardView.swift" \
  "$SHARED/Views/CardStyle.swift" \
  "$SHARED/Views/CardGridView.swift" \
  "$SHARED/Views/TagChip.swift" \
  "$SHARED/Views/DetailSheet.swift" \
  "$SHARED/Views/DesignTokens.swift" \
  -framework SwiftUI -framework AppKit

"$BIN" "$OUT_DIR" "$MODE"
echo "截图目录: ${OUT_DIR} (mode: ${MODE})"
