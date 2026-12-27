// 浏览器无痕模式 UI 候选 —— 真 SwiftUI 离屏渲成 PNG（不做 HTML 预览；无痕新标签页本身是 HTML，单独用 Chrome 截）。
//
// 只信**布局 / 图标语义 / token**：底图与材质是近似色块，最终观感以 Xcode 真机为准。
//
// 用法：client/xHelper/scripts/snapshot-incognito.sh [输出目录]

import SwiftUI
import AppKit

// MARK: - token（与 App 代码同款算法：primary 透明度 + 白描边）

private struct Pal {
    let dark: Bool

    /// 右栏/顶栏坐在窗口底图上：浅色偏蓝渐变，深色近黑
    var backdrop: Color {
        dark ? Color(.sRGB, red: 0.11, green: 0.11, blue: 0.12, opacity: 1)
             : Color(.sRGB, red: 0.55, green: 0.67, blue: 0.78, opacity: 1)
    }
    var backdropBottom: Color {
        dark ? Color(.sRGB, red: 0.09, green: 0.09, blue: 0.10, opacity: 1)
             : Color(.sRGB, red: 0.93, green: 0.91, blue: 0.84, opacity: 1)
    }
    /// 浅色 primary = 黑，深色 primary = 白
    var primary: Color { dark ? .white : .black }
    var accent: Color {
        dark ? Color(.sRGB, red: 0.573, green: 0.784, blue: 0.706, opacity: 1)
             : Color(.sRGB, red: 0.184, green: 0.490, blue: 0.388, opacity: 1)
    }

    func chipBg(active: Bool) -> Color { primary.opacity(active ? 0.14 : 0.05) }
    func chipStroke(active: Bool) -> Color { Color.white.opacity(active ? 0.28 : 0.16) }
    func backdropGradient() -> LinearGradient {
        LinearGradient(colors: [backdrop, backdropBottom], startPoint: .top, endPoint: .bottom)
    }
}

private let sheetLabel = Font.system(size: 11, weight: .semibold)

// MARK: - 1. 顶栏按钮组（照抄 TopBarView：图标 26、组内间距 4、胶囊内边距 h6 v1）

private struct TopBarIcon: View {
    let p: Pal
    let symbol: String
    let active: Bool

    var body: some View {
        Image(systemName: symbol)
            .font(.system(size: 16, weight: .medium))
            .foregroundColor(active ? p.accent : p.primary.opacity(0.7))
            .frame(width: 26, height: 26)
    }
}

private struct TopBarSheet: View {
    let p: Pal
    private let symbols = [
        "folder", "trash", "plus", "arrow.down.circle", "shield",
        "menubar.rectangle", "bookmark", "clock", "eyeglasses",
    ]

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("顶栏 · 浏览器操作组（最右新增一颗眼镜）").font(sheetLabel).foregroundStyle(.secondary)
            row(label: "普通 tab（未激活，与其它按钮一致）", active: false)
            row(label: "无痕 tab 激活（仅图标变主题色）", active: true)
            Text("hover 淡圈与其它按钮相同；窄窗收进 ⋯ 时菜单行显示「无痕模式」。")
                .font(.system(size: 10))
                .foregroundStyle(.secondary)
        }
        .padding(16)
        .frame(width: 440, alignment: .leading)
        .background(p.backdropGradient())
        .environment(\.colorScheme, p.dark ? .dark : .light)
    }

    private func row(label: String, active: Bool) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label).font(.system(size: 10.5)).foregroundStyle(p.primary.opacity(0.75))
            HStack(spacing: 4) {
                ForEach(Array(symbols.enumerated()), id: \.offset) { index, symbol in
                    if index > 0 {
                        Rectangle()
                            .fill(p.primary.opacity(0.12))
                            .frame(width: 1, height: 14)
                            .padding(.horizontal, 4)
                    }
                    TopBarIcon(p: p, symbol: symbol,
                               active: active && symbol == "eyeglasses")
                }
            }
            .padding(.horizontal, 6)
            .padding(.vertical, 1)
            .background(Capsule().fill(p.dark ? Color.white.opacity(0.10) : Color.white.opacity(0.38)))
            .overlay(Capsule().stroke(Color.white.opacity(0.28), lineWidth: 0.5))
            .shadow(color: .black.opacity(0.12), radius: 4, y: 2)
        }
    }
}

// MARK: - 2. 右栏 tab 条（照抄 RightSidebarTabStrip / TabChipView 的实际尺寸）

private struct HomeChip: View {
    let p: Pal
    var body: some View {
        Image(systemName: "house")
            .font(.system(size: 11, weight: .medium))
            .foregroundStyle(.secondary)
            .frame(width: 26, height: 26)
            .background(p.chipBg(active: false), in: Capsule())
            .overlay(Capsule().stroke(p.chipStroke(active: false), lineWidth: 0.5))
    }
}

private struct CloseAllChip: View {
    let p: Pal
    var body: some View {
        Image(systemName: "xmark")
            .font(.system(size: 13, weight: .semibold))
            .foregroundStyle(.secondary)
            .frame(width: 26, height: 26)
            .background(p.chipBg(active: false), in: Capsule())
            .overlay(Capsule().stroke(p.chipStroke(active: false), lineWidth: 0.5))
    }
}

private struct TabChip: View {
    let p: Pal
    let symbol: String
    let title: String
    let active: Bool
    /// 无痕 tab：图标主题色（取代 favicon）
    let incognito: Bool
    /// 方案 B：标题后加「无痕」小标
    let badge: Bool

    var body: some View {
        HStack(spacing: 5) {
            Image(systemName: symbol)
                .font(.system(size: 10.5, weight: .medium))
                .foregroundStyle(incognito ? p.accent : Color.secondary)
            Text(title)
                .font(.system(size: 12, weight: active ? .semibold : .regular))
                .foregroundStyle(active ? Color.primary : Color.secondary)
                .lineLimit(1)
                .fixedSize(horizontal: true, vertical: false)
            if badge {
                Text("无痕")
                    .font(.system(size: 9, weight: .semibold))
                    .foregroundStyle(p.accent)
                    .fixedSize()
                    .padding(.horizontal, 5)
                    .frame(height: 16)
                    .background(p.accent.opacity(0.15), in: Capsule())
            }
            Image(systemName: "xmark")
                .font(.system(size: 8, weight: .bold))
                .foregroundStyle(.secondary)
                .frame(width: 14, height: 14)
        }
        .padding(.leading, 9)
        .padding(.trailing, 5)
        .frame(height: 26)
        .background(p.chipBg(active: active),
                    in: RoundedRectangle(cornerRadius: 13, style: .continuous))
        .overlay(RoundedRectangle(cornerRadius: 13, style: .continuous)
            .stroke(p.chipStroke(active: active), lineWidth: 0.5))
    }
}

private struct TabsSheet: View {
    let p: Pal

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("右栏 tab 条").font(sheetLabel).foregroundStyle(.secondary)
            row(label: "现状（普通 tab）") {
                HomeChip(p: p)
                CloseAllChip(p: p)
                TabChip(p: p, symbol: "globe", title: "知乎", active: false, incognito: false, badge: false)
                TabChip(p: p, symbol: "globe", title: "www.xiaohongshu.com", active: true, incognito: false, badge: false)
                TabChip(p: p, symbol: "globe", title: "文档", active: false, incognito: false, badge: false)
            }
            row(label: "方案 A · 无痕 tab 只换眼镜图标（主题色）") {
                HomeChip(p: p)
                CloseAllChip(p: p)
                TabChip(p: p, symbol: "globe", title: "知乎", active: false, incognito: false, badge: false)
                TabChip(p: p, symbol: "eyeglasses", title: "www.xiaohongshu.com", active: true, incognito: true, badge: false)
                TabChip(p: p, symbol: "eyeglasses", title: "mail.google.com", active: false, incognito: true, badge: false)
                TabChip(p: p, symbol: "globe", title: "文档", active: false, incognito: false, badge: false)
            }
            row(label: "方案 B · 眼镜图标 + 「无痕」小标") {
                HomeChip(p: p)
                CloseAllChip(p: p)
                TabChip(p: p, symbol: "globe", title: "知乎", active: false, incognito: false, badge: false)
                TabChip(p: p, symbol: "eyeglasses", title: "www.xiaohongshu.com", active: true, incognito: true, badge: true)
                TabChip(p: p, symbol: "eyeglasses", title: "mail.google.com", active: false, incognito: true, badge: true)
                TabChip(p: p, symbol: "globe", title: "文档", active: false, incognito: false, badge: false)
            }
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 14)
        .frame(width: 720, alignment: .leading)
        .background(p.backdropGradient())
        .environment(\.colorScheme, p.dark ? .dark : .light)
    }

    private func row<Content: View>(label: String, @ViewBuilder content: () -> Content) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label).font(.system(size: 10.5)).foregroundStyle(p.primary.opacity(0.75))
            HStack(spacing: 6) {
                content()
            }
        }
    }
}

// MARK: - 3. 地址栏三候选（照抄 BrowserTabView.addressBarRow 的尺寸）

private struct AddressBar: View {
    let p: Pal
    /// 1 = 不改；2 = 占位文案；3 = 右端常驻眼镜
    let variant: Int

    var body: some View {
        HStack(spacing: 6) {
            Image(systemName: "chevron.left")
                .font(.system(size: 12, weight: .semibold))
                .foregroundColor(.secondary)
                .frame(width: 22, height: 22)
            Image(systemName: "chevron.right")
                .font(.system(size: 12, weight: .semibold))
                .foregroundColor(.secondary)
                .frame(width: 22, height: 22)
                .opacity(0.3)
            Image(systemName: "arrow.clockwise")
                .font(.system(size: 12, weight: .medium))
                .foregroundColor(.secondary)
            if variant == 2 {
                Image(systemName: "globe")
                    .font(.system(size: 12))
                    .foregroundColor(.secondary)
            } else {
                Image(systemName: "lock.fill")
                    .font(.system(size: 10))
                    .foregroundColor(.secondary)
            }
            if variant == 2 {
                Text("在无痕模式下搜索或输入网址")
                    .font(.system(size: 12))
                    .foregroundColor(.secondary)
                    .frame(maxWidth: .infinity, alignment: .leading)
            } else {
                Text(verbatim: "www.xiaohongshu.com/explore")
                    .font(.system(size: 12))
                    .foregroundColor(p.dark ? .white : .black)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            Image(systemName: "photo.on.rectangle.angled")
                .font(.system(size: 12))
                .foregroundColor(.secondary)
                .frame(width: 22, height: 22)
            Image(systemName: "bookmark")
                .font(.system(size: 12))
                .foregroundColor(.secondary)
                .frame(width: 22, height: 22)
            if variant == 3 {
                Image(systemName: "eyeglasses")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundColor(p.accent)
                    .frame(width: 22, height: 22)
            }
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 6)
        .background(Rectangle().fill(p.dark ? Color.white.opacity(0.07) : Color.white.opacity(0.55)))
    }
}

private struct AddressBarSheet: View {
    let p: Pal

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("地址栏 · 无痕 tab 的三种候选").font(sheetLabel).foregroundStyle(.secondary)
            candidate(label: "候选 1 · 不改地址栏", variant: 1)
            candidate(label: "候选 2 · 占位文案改为无痕提示", variant: 2)
            candidate(label: "候选 3 · 地址栏右端常驻眼镜（主题色）", variant: 3)
        }
        .padding(16)
        .frame(width: 540, alignment: .leading)
        .background(p.backdropGradient())
        .environment(\.colorScheme, p.dark ? .dark : .light)
    }

    private func candidate(label: String, variant: Int) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label).font(.system(size: 10.5)).foregroundStyle(p.primary.opacity(0.75))
            AddressBar(p: p, variant: variant)
                .clipShape(RoundedRectangle(cornerRadius: 8, style: .continuous))
        }
    }
}

// MARK: - 4. 清数据确认框（文案变更；近似 macOS sheet）

private struct ClearDialogSheet: View {
    let p: Pal

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("无痕 tab 激活时点「清除浏览数据」的确认框（文案变更，近似渲染）")
                .font(sheetLabel)
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: 10) {
                Text("清除浏览数据")
                    .font(.system(size: 13, weight: .semibold))
                Text("将清除无痕会话中的 Cookie 与网页缓存，不影响普通标签页。关闭所有无痕标签页也会自动清除。")
                    .font(.system(size: 11))
                    .foregroundStyle(p.primary.opacity(0.82))
                    .fixedSize(horizontal: false, vertical: true)
                HStack(spacing: 8) {
                    Spacer()
                    Text("取消")
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, 12)
                        .frame(height: 22)
                        .background(p.primary.opacity(0.08), in: RoundedRectangle(cornerRadius: 5))
                    Text("清除")
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(.white)
                        .padding(.horizontal, 12)
                        .frame(height: 22)
                        .background(p.accent, in: RoundedRectangle(cornerRadius: 5))
                }
            }
            .padding(16)
            .frame(width: 320, alignment: .leading)
            .background(p.dark ? Color(white: 0.17) : Color.white,
                        in: RoundedRectangle(cornerRadius: 12, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous)
                .stroke(Color.white.opacity(0.18), lineWidth: 0.5))
        }
        .padding(16)
        .frame(width: 400, alignment: .leading)
        .background(p.backdropGradient())
        .environment(\.colorScheme, p.dark ? .dark : .light)
    }
}

// MARK: - main

private func render<V: View>(_ view: V, name: String, width: CGFloat, dark: Bool, to dir: URL) -> Bool {
    let host = NSHostingView(rootView: view)
    host.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
    host.frame = NSRect(x: 0, y: 0, width: width, height: 10)
    host.layoutSubtreeIfNeeded()
    let height = max(host.fittingSize.height, 1)
    host.frame = NSRect(x: 0, y: 0, width: width, height: height)
    host.layoutSubtreeIfNeeded()

    let scale: CGFloat = 2
    guard let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil,
        pixelsWide: Int(width * scale), pixelsHigh: Int(height * scale),
        bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
        colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0
    ) else { return false }
    rep.size = NSSize(width: width, height: height)
    host.cacheDisplay(in: host.bounds, to: rep)

    guard let png = rep.representation(using: .png, properties: [:]) else { return false }
    let url = dir.appendingPathComponent(name)
    do {
        try png.write(to: url)
        print("✓ \(url.path)")
        return true
    } catch {
        FileHandle.standardError.write(Data("写文件失败: \(error)\n".utf8))
        return false
    }
}

let outDir = URL(fileURLWithPath: CommandLine.arguments.count > 1
                 ? CommandLine.arguments[1]
                 : (NSTemporaryDirectory() + "incognito-snapshot"))
do {
    try FileManager.default.createDirectory(at: outDir, withIntermediateDirectories: true)
} catch {
    FileHandle.standardError.write(Data("建目录失败: \(error)\n".utf8))
    exit(1)
}

var ok = true
MainActor.assumeIsolated {
    for dark in [false, true] {
        let p = Pal(dark: dark)
        let suffix = dark ? "dark" : "light"
        if !render(TopBarSheet(p: p), name: "01-topbar-\(suffix).png", width: 440, dark: dark, to: outDir) { ok = false }
        if !render(TabsSheet(p: p), name: "02-tabs-\(suffix).png", width: 720, dark: dark, to: outDir) { ok = false }
        if !render(AddressBarSheet(p: p), name: "03-addressbar-\(suffix).png", width: 540, dark: dark, to: outDir) { ok = false }
        if !render(ClearDialogSheet(p: p), name: "05-clear-dialog-\(suffix).png", width: 400, dark: dark, to: outDir) { ok = false }
    }
}
exit(ok ? 0 : 1)
