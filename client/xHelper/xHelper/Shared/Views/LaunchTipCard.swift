#if os(macOS)
import AppKit
import SwiftUI

/// 新对话空态的小贴士卡：每次启动静态展示一条；✕ 只收起本轮。
/// 视觉定稿见 `docs/design/onboarding/design.md`。
struct LaunchTipCard: View {
    let tip: LaunchTip
    let width: CGFloat
    let onClose: () -> Void

    @Environment(\.colorScheme) private var colorScheme

    private var isDark: Bool { colorScheme == .dark }
    private var accent: Color { Color("appAccent") }
    private var text: Color { Color("assistantText") }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header

            HStack(alignment: .top, spacing: 14) {
                iconTile

                VStack(alignment: .leading, spacing: 7) {
                    if !tip.keys.isEmpty {
                        HStack(spacing: 4) {
                            ForEach(tip.keys, id: \.self) { key in
                                KeycapView(label: key)
                            }
                        }
                    }

                    Text(tip.title)
                        .font(.system(size: 15.5, weight: .semibold))
                        .foregroundStyle(text)

                    Text(tip.detail)
                        .font(.system(size: 12.5))
                        .foregroundStyle(text.opacity(0.60))
                        .lineSpacing(2)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .padding(14)
        .frame(width: width)
        .background {
            RoundedRectangle(cornerRadius: 16, style: .continuous)
                .fill(.thinMaterial)
        }
        .overlay {
            RoundedRectangle(cornerRadius: 16, style: .continuous)
                .strokeBorder(text.opacity(0.10), lineWidth: 0.5)
        }
        .shadow(
            color: isDark ? .white.opacity(0.06) : .black.opacity(0.13),
            radius: 16,
            y: 8
        )
        .contentShape(Rectangle())
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("tips.card")
    }

    private var header: some View {
        HStack(spacing: 7) {
            Image(systemName: "lightbulb.fill")
                .font(.system(size: 10.5, weight: .semibold))
                .foregroundStyle(accent)

            Text("小贴士")
                .font(.system(size: 11.5, weight: .semibold))
                .tracking(0.6)
                .foregroundStyle(accent)

            Spacer(minLength: 8)

            Button(action: onClose) {
                Image(systemName: "xmark")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(text.opacity(0.35))
                    .frame(width: 22, height: 22)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("关闭小贴士")
            .accessibilityIdentifier("tips.close")
        }
        .padding(.bottom, 10)
    }

    private var iconTile: some View {
        RoundedRectangle(cornerRadius: 11, style: .continuous)
            .fill(accent.opacity(0.12))
            .frame(width: 38, height: 38)
            .overlay {
                Image(systemName: tip.resolvedIcon)
                    .font(.system(size: 16, weight: .medium))
                    .foregroundStyle(accent)
            }
    }
}

extension LaunchTip {
    /// icon 来自服务端：拼错或旧系统没有该符号时退回灯泡，别画一块空白。
    var resolvedIcon: String {
        NSImage(systemSymbolName: icon, accessibilityDescription: nil) != nil ? icon : "lightbulb"
    }
}
#endif
