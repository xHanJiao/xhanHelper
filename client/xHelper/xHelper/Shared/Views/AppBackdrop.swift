#if os(macOS)
import AppKit
import SwiftUI

/// 整窗底图：程序化渐变（定稿方案「云影」）——上蓝下米白，右上白光晕、左下淡米白暖光。
///
/// 参数唯一来源 `design-tokens/tokens.json` → 生成的 `XHBackdrop`（`DesignTokens.swift`）；
/// 改色改参数请改源后跑 `node scripts/design-tokens.mjs --write`，不要在此手写色值。
///
/// 底层永远不透明（渐变即底色），与桌面/其他 app 无关；遮罩 `veil` 与白霜 `frost` 只做微调，
/// 补偿正文对比度 / 移除整窗 material 后的提亮（bug 030）。
///
/// 只应出现在窗口根（`GlassWindowModifier`）——**任何列/列表都不许再自铺底层色**
/// （曾因把色块挂在中间列导致"标题栏只盖一半"）。
struct AppBackdrop: View {
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    private var isDark: Bool { colorScheme == .dark }
    private var spec: XHBackdrop.Spec { XHBackdrop.spec(dark: isDark) }

    var body: some View {
        if reduceTransparency {
            // 降透明度模式：交给不透明窗底，不画渐变（也不透明，避免 sheet 里透出下层）。
            Color(nsColor: .windowBackgroundColor).ignoresSafeArea()
        } else {
            GeometryReader { geo in
                let radius = max(geo.size.width, geo.size.height)
                ZStack {
                    LinearGradient(stops: spec.stops, startPoint: .top, endPoint: .bottom)
                    RadialGradient(
                        colors: [spec.cloudColor.opacity(spec.cloudOpacity), .clear],
                        center: spec.cloudCenter,
                        startRadius: 0,
                        endRadius: radius * spec.cloudRadiusRatio
                    )
                    RadialGradient(
                        colors: [spec.warmColor.opacity(spec.warmOpacity), .clear],
                        center: spec.warmCenter,
                        startRadius: 0,
                        endRadius: radius * spec.warmRadiusRatio
                    )
                    spec.veilColor.opacity(spec.veilOpacity)
                    spec.frostColor.opacity(spec.frostOpacity)
                }
                .frame(width: geo.size.width, height: geo.size.height)
            }
            // `.ignoresSafeArea()` 在 GeometryReader 外层：连同 32pt 标题栏一起铺满，不留横缝。
            .ignoresSafeArea()
        }
    }
}

#Preview("渐变底图 · 浅色") {
    AppBackdrop()
        .frame(width: 1180, height: 800)
}

#Preview("渐变底图 · 深色") {
    AppBackdrop()
        .frame(width: 1180, height: 800)
        .environment(\.colorScheme, .dark)
}
#endif
