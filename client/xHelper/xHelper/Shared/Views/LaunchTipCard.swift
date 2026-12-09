#if os(macOS)
import SwiftUI

/// 新对话空态的小贴士卡：一次启动先展示一条，可左右切换；✕ 关闭时询问是否停用启动显示。
/// 视觉定稿见 `docs/design/onboarding/design.md`。
struct LaunchTipCard: View {
    let width: CGFloat
    let onClose: (_ disableStartup: Bool) -> Void
    let onOpenAll: () -> Void

    @Environment(\.colorScheme) private var colorScheme
    @State private var index: Int
    @State private var showCloseConfirm = false

    init(
        initialIndex: Int,
        width: CGFloat,
        onClose: @escaping (_ disableStartup: Bool) -> Void,
        onOpenAll: @escaping () -> Void
    ) {
        self.width = width
        self.onClose = onClose
        self.onOpenAll = onOpenAll
        _index = State(initialValue: LaunchTips.normalized(initialIndex))
    }

    private var isDark: Bool { colorScheme == .dark }
    private var accent: Color { Color("appAccent") }
    private var text: Color { Color("assistantText") }
    private var tip: LaunchTip { LaunchTips.tip(at: index) }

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

            Rectangle()
                .fill(text.opacity(0.10))
                .frame(height: 0.5)
                .padding(.top, 18)

            footer
                .padding(.top, 12)
        }
        .padding(20)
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
        .overlay(alignment: .leading) {
            arrowButton("arrow.left", id: "tips.prev", label: "上一条小贴士") {
                goTo(index - 1)
            }
            .offset(x: -17)
        }
        .overlay(alignment: .trailing) {
            arrowButton("arrow.right", id: "tips.next", label: "下一条小贴士") {
                goTo(index + 1)
            }
            .offset(x: 17)
        }
        .background {
            TrackpadSwipeMonitor(
                onSwipe: { delta in goTo(index + delta) },
                onlyInsideView: true
            )
        }
        .alert("关闭小贴士", isPresented: $showCloseConfirm) {
            Button("不再显示", role: .destructive) { onClose(true) }
            Button("只关这次") { onClose(false) }
            Button("取消", role: .cancel) {}
        } message: {
            Text("以后启动时还要显示小贴士吗？")
        }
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

            Text("\(index + 1) / \(LaunchTips.count)")
                .font(.system(size: 10.5))
                .monospacedDigit()
                .foregroundStyle(text.opacity(0.38))

            Spacer(minLength: 8)

            Button {
                showCloseConfirm = true
            } label: {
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
        .padding(.bottom, 16)
    }

    private var iconTile: some View {
        RoundedRectangle(cornerRadius: 11, style: .continuous)
            .fill(accent.opacity(0.12))
            .frame(width: 38, height: 38)
            .overlay {
                Image(systemName: tip.icon)
                    .font(.system(size: 16, weight: .medium))
                    .foregroundStyle(accent)
            }
    }

    private var footer: some View {
        HStack(spacing: 2) {
            ForEach(Array(LaunchTips.all.enumerated()), id: \.element.id) { i, item in
                Button {
                    goTo(i)
                } label: {
                    Circle()
                        .fill(item.id == tip.id ? accent : text.opacity(0.15))
                        .frame(width: 5.5, height: 5.5)
                        .frame(width: 14, height: 16)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityLabel("第 \(i + 1) 条小贴士")
                .accessibilityIdentifier("tips.dot.\(i + 1)")
            }

            Spacer(minLength: 12)

            Button(action: onOpenAll) {
                HStack(spacing: 3) {
                    Text("全部小贴士")
                        .font(.system(size: 10.5, weight: .medium))
                    Image(systemName: "chevron.right")
                        .font(.system(size: 8, weight: .semibold))
                }
                .foregroundStyle(accent)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("tips.openAll")
        }
    }

    private func arrowButton(
        _ systemName: String,
        id: String,
        label: String,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            Image(systemName: systemName)
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(text.opacity(0.78))
                .frame(width: 34, height: 34)
                .background {
                    Circle()
                        .fill(.thinMaterial)
                        .shadow(
                            color: isDark ? .white.opacity(0.10) : .black.opacity(0.14),
                            radius: 6,
                            y: 2
                        )
                }
                .overlay {
                    Circle().strokeBorder(text.opacity(0.10), lineWidth: 0.5)
                }
                .contentShape(Circle())
        }
        .buttonStyle(.plain)
        .help(label)
        .accessibilityIdentifier(id)
        .accessibilityLabel(label)
    }

    private func goTo(_ target: Int) {
        let next = LaunchTips.normalized(target)
        guard next != index else { return }
        withAnimation(.easeInOut(duration: 0.16)) { index = next }
    }
}
#endif
