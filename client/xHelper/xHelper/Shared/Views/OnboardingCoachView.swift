#if os(macOS)
import Combine
import SwiftUI

/// 首启浮层：整窗压暗 + 居中一张快速上手卡。
///
/// 与帮助里的「快速上手」共用 `QuickTourView`；这里只负责浮层、压暗与关闭。
/// 点击卡片以外的任何区域即退出。视觉与文案的定稿在 `docs/design/onboarding/design.md`。
struct OnboardingTourOverlay: View {
    @Binding var page: Int
    let onDismiss: () -> Void

    @Environment(\.colorScheme) private var colorScheme

    private var isDark: Bool { colorScheme == .dark }

    var body: some View {
        GeometryReader { proxy in
            let cardWidth = min(920, max(0, proxy.size.width - 64))
            ZStack {
                Color.black.opacity(isDark ? 0.42 : 0.50)
                    .ignoresSafeArea()
                    .contentShape(Rectangle())
                    .onTapGesture { onDismiss() }

                ScrollView(.vertical, showsIndicators: false) {
                    VStack(spacing: 0) {
                        Spacer(minLength: 0)
                        QuickTourView(
                            mode: .onboarding,
                            page: $page,
                            shotHeight: 532
                        )
                        .padding(24)
                        .frame(width: cardWidth)
                        .contentShape(Rectangle())
                        .onTapGesture {}
                        .background {
                            AppBackdrop()
                                .clipShape(RoundedRectangle(cornerRadius: 18, style: .continuous))
                        }
                        .overlay {
                            RoundedRectangle(cornerRadius: 18, style: .continuous)
                                .strokeBorder(
                                    Color("assistantText").opacity(isDark ? 0.16 : 0.07),
                                    lineWidth: 0.5
                                )
                        }
                        .clipShape(RoundedRectangle(cornerRadius: 18, style: .continuous))
                        .shadow(color: .black.opacity(isDark ? 0.55 : 0.26), radius: 30, y: 14)
                        .accessibilityElement(children: .contain)
                        .accessibilityIdentifier("onboarding.coach")
                        .onGeometryChange(for: CGRect.self) { proxy in
                            proxy.frame(in: .named(LayoutProbeSpace.name))
                        } action: { rect in
                            LayoutProbe.shared.set(.coachCard, rect)
                        }
                        .onDisappear { LayoutProbe.shared.clear(.coachCard) }
                        Spacer(minLength: 0)
                    }
                    .frame(minHeight: proxy.size.height)
                }
                .contentShape(Rectangle())
                .onTapGesture { onDismiss() }
            }
        }
        .ignoresSafeArea()
        .closeOnEscape(onDismiss)
        .transition(.opacity)
    }
}

/// 快速上手轮播：7 步截图 + 标题；首启与帮助共用。
///
/// 自动前进 20 秒/步，最后一步停住；手动切页重置计时。
struct QuickTourView: View {
    enum Mode {
        case onboarding
        case help
    }

    let mode: Mode
    @Binding var page: Int
    var shotHeight: CGFloat = 330

    @Environment(\.colorScheme) private var colorScheme
    @State private var elapsed: Double = 0

    private let stepSeconds: Double = 20
    private let ticker = Timer.publish(every: 0.1, on: .main, in: .common).autoconnect()

    private var safePage: Int { OnboardingCoach.clampPage(page) }
    private var step: QuickTourStep { OnboardingCoach.step(at: safePage) }
    private var isLast: Bool { safePage == OnboardingCoach.pageCount }

    private var accent: Color { Color("appAccent") }
    private var text: Color { Color("assistantText") }
    private var tertiary: Color { text.opacity(0.45) }
    private var hairline: Color { text.opacity(0.10) }
    private var isDark: Bool { colorScheme == .dark }
    private static let arrowSize: CGFloat = 44
    /// 圆心相对实景图边缘再外移的量（只挪视觉，不占布局，实景图尺寸不变）。
    private static let arrowOutset: CGFloat = 12

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
            progress
            shot
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier(mode == .onboarding ? "onboarding.tour" : "help.tour")
        .background {
            // 触控板双指横滑切页；只认本视图所在窗口。
            TrackpadSwipeMonitor { delta in
                goTo(page + delta)
            }
        }
        .onReceive(ticker) { _ in
            guard !isLast else { return }
            elapsed = min(stepSeconds, elapsed + 0.1)
            if elapsed >= stepSeconds {
                goTo(safePage + 1)
            }
        }
        .onChange(of: page) { _, _ in
            elapsed = 0
        }
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Text("快速上手")
                .font(.system(size: 22, weight: .semibold))
                .tracking(-0.3)
                .foregroundStyle(text)

            Text(step.kicker)
                .font(.system(size: 11, weight: .semibold))
                .tracking(0.6)
                .foregroundStyle(accent)

            Spacer(minLength: 8)

            Text("\(safePage) / \(OnboardingCoach.pageCount)")
                .font(.system(size: 11))
                .monospacedDigit()
                .foregroundStyle(tertiary)
        }
    }

    private var progress: some View {
        HStack(spacing: 6) {
            ForEach(OnboardingCoach.steps) { item in
                Button {
                    goTo(item.index)
                } label: {
                    GeometryReader { proxy in
                        ZStack(alignment: .leading) {
                            Capsule().fill(hairline)
                            Capsule()
                                .fill(accent)
                                .frame(width: proxy.size.width * fillFraction(item.index))
                        }
                        .frame(height: 3)
                        .frame(maxHeight: .infinity, alignment: .center)
                    }
                    .frame(height: 16)
                }
                .buttonStyle(.plain)
                .frame(maxWidth: .infinity)
                .contentShape(Rectangle())
                .accessibilityIdentifier("tour.progress.\(item.index)")
                .accessibilityLabel("第 \(item.index) 步")
            }
        }
        .padding(.top, 12)
        .animation(.linear(duration: 0.1), value: elapsed)
    }

    private var shot: some View {
        Image(step.imageName)
            .resizable()
            .scaledToFit()
            .accessibilityHidden(true)
            .frame(maxWidth: .infinity)
            .frame(height: shotHeight)
            // 给左右箭头留出整颗按钮的命中区，圆心落在实景图容器边缘外 12pt。
            .padding(.horizontal, Self.arrowSize / 2)
            .overlay(alignment: .leading) {
                arrowButton("arrow.left", key: .leftArrow, label: "上一步", id: "tour.prev", disabled: safePage == 1) {
                    goTo(safePage - 1)
                }
                .offset(x: -Self.arrowOutset)
            }
            .overlay(alignment: .trailing) {
                arrowButton("arrow.right", key: .rightArrow, label: "下一步", id: "tour.next", disabled: isLast) {
                    goTo(safePage + 1)
                }
                .offset(x: Self.arrowOutset)
            }
            .padding(.top, 14)
    }

    private func arrowButton(
        _ systemName: String,
        key: KeyEquivalent,
        label: String,
        id: String,
        disabled: Bool,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            Image(systemName: systemName)
                .font(.system(size: 15, weight: .semibold))
                .foregroundStyle(text.opacity(0.78))
                .frame(width: Self.arrowSize, height: Self.arrowSize)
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
                    Circle().strokeBorder(hairline, lineWidth: 0.5)
                }
                .contentShape(Circle())
        }
        .buttonStyle(.plain)
        // 不用 .disabled：那会把 key equivalent 一起摘掉，方向键会漏给下层滚动。
        // 两端只置灰，goTo 自带 clamp。
        .opacity(disabled ? 0.35 : 1)
        .help(label)
        .accessibilityIdentifier(id)
        .accessibilityLabel(label)
        .keyboardShortcut(key, modifiers: [])
    }

    private func fillFraction(_ index: Int) -> CGFloat {
        if index < safePage { return 1 }
        if index > safePage { return 0 }
        if isLast { return 1 }
        return min(1, max(0, elapsed / stepSeconds))
    }

    private func goTo(_ target: Int) {
        let next = OnboardingCoach.clampPage(target)
        elapsed = 0
        if next != page {
            page = next
        }
    }
}

#if DEBUG
#Preview("Tour") {
    QuickTourView(mode: .help, page: .constant(1), shotHeight: 330)
        .padding(22)
        .frame(width: 650, height: 560)
        .background(Color("chatBackground"))
}
#endif
#endif
