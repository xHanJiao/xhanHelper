#if os(macOS)
import AppKit
import SwiftUI

/// 整窗底图：程序化渐变（定稿方案「云影」）——上蓝下米白，右上白光晕、左下淡米白暖光。
///
/// 底层永远不透明（渐变即底色），与桌面/其他 app 无关；玻璃模糊的是我们自己的渐变。
/// 遮罩 `veil` 与白霜 `frost` 只做微调，补偿正文对比度 / 移除整窗 material 后的提亮（bug 030）。
///
/// 只应出现在窗口根（`GlassWindowModifier`）——**任何列/列表都不许再自铺底层色**
/// （曾因把色块挂在中间列导致"标题栏只盖一半"）。
struct AppBackdrop: View {
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    /// 光晕半径 = max(窗口宽, 高) × 系数。按窗口尺寸归一化，大窗口里光斑不会缩成小点。
    private let cloudRadiusRatio: CGFloat = 0.46
    private let warmRadiusRatio: CGFloat = 0.52
    /// 白光晕 / 米白暖光不透明度（浅色接近满强度，深色只留一点）。
    private let cloudLight: Double = 0.55
    private let cloudDark: Double = 0.08
    private let warmLight: Double = 0.25
    private let warmDark: Double = 0.05
    /// 明暗遮罩不透明度。
    private let veilLight: Double = 0.03
    private let veilDark: Double = 0.06
    /// 中性白霜不透明度：补偿移除整窗 `.regularMaterial` 后丢失的提亮（bug 030）。
    private let frostLight: Double = 0.12
    private let frostDark: Double = 0.03

    private var isDark: Bool { colorScheme == .dark }

    /// 遮罩色：浅色用暖米压白，深色用近黑压暗。
    private var veilColor: Color {
        isDark ? Color("chatBackgroundDeep") : Color("chatBackground")
    }

    /// 渐变主色标：浅色蓝 → 米白；深色深蓝灰 → 近黑。
    private var gradientStops: [Gradient.Stop] {
        if isDark {
            return [
                .init(color: rgb(0x1E3140), location: 0.00),
                .init(color: rgb(0x293C48), location: 0.38),
                .init(color: rgb(0x242829), location: 0.70),
                .init(color: rgb(0x18181A), location: 1.00),
            ]
        }
        return [
            .init(color: rgb(0x6398BD), location: 0.00),
            .init(color: rgb(0xAFC7D6), location: 0.38),
            .init(color: rgb(0xE5E7E2), location: 0.70),
            .init(color: rgb(0xF7EEDD), location: 1.00),
        ]
    }

    var body: some View {
        if reduceTransparency {
            // 降透明度模式：交给不透明窗底，不画渐变（也不透明，避免 sheet 里透出下层）。
            Color(nsColor: .windowBackgroundColor).ignoresSafeArea()
        } else {
            GeometryReader { geo in
                let radius = max(geo.size.width, geo.size.height)
                ZStack {
                    LinearGradient(stops: gradientStops, startPoint: .top, endPoint: .bottom)
                    RadialGradient(
                        colors: [Color.white.opacity(isDark ? cloudDark : cloudLight), .clear],
                        center: UnitPoint(x: 0.72, y: 0.12),
                        startRadius: 0,
                        endRadius: radius * cloudRadiusRatio
                    )
                    RadialGradient(
                        colors: [rgb(0xFBF5E7).opacity(isDark ? warmDark : warmLight), .clear],
                        center: UnitPoint(x: 0.24, y: 0.88),
                        startRadius: 0,
                        endRadius: radius * warmRadiusRatio
                    )
                    veilColor.opacity(isDark ? veilDark : veilLight)
                    Color.white.opacity(isDark ? frostDark : frostLight)
                }
                .frame(width: geo.size.width, height: geo.size.height)
            }
            // `.ignoresSafeArea()` 在 GeometryReader 外层：连同 32pt 标题栏一起铺满，不留横缝。
            .ignoresSafeArea()
        }
    }

    private func rgb(_ hex: UInt32) -> Color {
        Color(.sRGB,
              red: Double((hex >> 16) & 0xFF) / 255,
              green: Double((hex >> 8) & 0xFF) / 255,
              blue: Double(hex & 0xFF) / 255)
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
