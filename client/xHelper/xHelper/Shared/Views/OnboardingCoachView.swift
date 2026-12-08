#if os(macOS)
import SwiftUI

/// 首次进入的悬浮引导：整窗压暗、挖出被讲到的区域、两页浮卡。
///
/// 视觉与文案的定稿在 `docs/design/onboarding/design.md`；这里只负责把既有探针
/// （中栏 / 右栏 / 输入栏 / 顶栏簇 / 会话切换）翻译成暗层上的洞。
struct OnboardingCoachHost: View {
    let page: Int
    let onSkip: () -> Void
    let onBack: () -> Void
    let onAdvance: () -> Void

    /// 探针在 resize / 右栏开合后会更新；必须观察，否则覆盖层只会在尺寸变化的那一帧读旧值。
    @ObservedObject private var probe = LayoutProbe.shared

    var body: some View {
        GeometryReader { proxy in
            let origin = proxy.frame(in: .named(LayoutProbeSpace.name)).origin
            let container = proxy.size
            let middle = local(probe.frame(.middleCard), origin: origin)
                ?? CGRect(
                    x: 6,
                    y: 64,
                    width: max(0, container.width - 12),
                    height: max(0, container.height - 140)
                )
            OnboardingCoachView(
                page: page,
                container: container,
                middleFrame: middle,
                rightSidebarFrame: local(probe.frame(.rightSidebar), origin: origin),
                conversationFrame: local(probe.frame(.topbarConversation), origin: origin),
                topBarFrame: local(probe.frame(.topbarTrailingButtons), origin: origin),
                composerFrame: local(probe.frame("composer.input"), origin: origin),
                onSkip: onSkip,
                onBack: onBack,
                onAdvance: onAdvance
            )
        }
        .ignoresSafeArea()
        .transition(.opacity)
    }

    private func local(_ rect: CGRect?, origin: CGPoint) -> CGRect? {
        rect?.offsetBy(dx: -origin.x, dy: -origin.y)
    }
}

struct OnboardingCoachView: View {
    let page: Int
    let container: CGSize
    let middleFrame: CGRect
    let rightSidebarFrame: CGRect?
    let conversationFrame: CGRect?
    let topBarFrame: CGRect?
    let composerFrame: CGRect?
    let onSkip: () -> Void
    let onBack: () -> Void
    let onAdvance: () -> Void

    @Environment(\.colorScheme) private var colorScheme

    private var isDark: Bool { colorScheme == .dark }
    private var accent: Color { Color("appAccent") }
    private var text: Color { Color("assistantText") }
    private var secondary: Color { text.opacity(0.62) }
    private var tertiary: Color { text.opacity(0.45) }
    private var hairline: Color { text.opacity(0.10) }

    private var cardWidth: CGFloat {
        OnboardingCoach.cardWidth(middleWidth: middleFrame.width)
    }

    private var holes: [CGRect] {
        if page == 2 {
            return [rightSidebarFrame].compactMap { $0?.insetBy(dx: -2, dy: -2) }
        }
        return [
            conversationFrame?.insetBy(dx: -4, dy: -4),
            composerFrame?.insetBy(dx: -6, dy: -6),
            topBarFrame?.insetBy(dx: -6, dy: -6),
            rightSidebarFrame?.insetBy(dx: -2, dy: -2),
        ].compactMap { $0 }
    }

    private var spots: [(number: Int, rect: CGRect)] {
        guard page == 1 else { return [] }
        return [
            conversationFrame.map { (1, $0.insetBy(dx: -4, dy: -4)) },
            composerFrame.map { (2, $0.insetBy(dx: -6, dy: -6)) },
            topBarFrame.map { (3, $0.insetBy(dx: -6, dy: -6)) },
        ].compactMap { $0 }
    }

    private var cardTop: CGFloat {
        max(middleFrame.minY + 12, 8)
    }

    private var cardBottom: CGFloat {
        min(
            middleFrame.maxY - 12,
            (composerFrame?.minY ?? middleFrame.maxY) - 16
        )
    }

    /// 短窗（窗口底线 400）下卡片必须能收住，不能压输入栏。
    private var maxCardHeight: CGFloat {
        max(160, cardBottom - cardTop - 24)
    }

    private var cardY: CGFloat {
        cardBottom > cardTop ? (cardTop + cardBottom) / 2 : middleFrame.midY
    }

    var body: some View {
        ZStack(alignment: .topLeading) {
            // 压暗层不命中洞里的内容：引导期间不让用户误点背后的按钮。
            Color.clear
                .contentShape(Rectangle())
                .onTapGesture {}
                .frame(width: container.width, height: container.height)

            CoachDimShape(holes: holes)
                .fill(
                    Color.black.opacity(isDark ? 0.42 : 0.50),
                    style: FillStyle(eoFill: true)
                )
                .allowsHitTesting(false)

            ForEach(Array(holes.enumerated()), id: \.offset) { _, hole in
                RoundedRectangle(cornerRadius: 12, style: .continuous)
                    .strokeBorder(accent.opacity(isDark ? 0.70 : 0.45), lineWidth: 1)
                    .frame(width: hole.width, height: hole.height)
                    .position(x: hole.midX, y: hole.midY)
                    .allowsHitTesting(false)
            }

            ForEach(spots, id: \.number) { spot in
                BadgeDot(number: spot.number, fill: Color("chatBackground"), accent: accent, dark: isDark)
                    .position(badgePoint(number: spot.number, rect: spot.rect))
                    .allowsHitTesting(false)
            }

            card
                .onGeometryChange(for: CGRect.self) { proxy in
                    proxy.frame(in: .named(LayoutProbeSpace.name))
                } action: { rect in
                    LayoutProbe.shared.set(.coachCard, rect)
                }
                .onDisappear { LayoutProbe.shared.clear(.coachCard) }
                .position(x: middleFrame.midX, y: cardY)
        }
        .frame(width: container.width, height: container.height)
    }

    private func badgePoint(number: Int, rect: CGRect) -> CGPoint {
        let point: CGPoint
        switch number {
        case 1: point = CGPoint(x: rect.minX + 14, y: rect.maxY + 14)
        case 2: point = CGPoint(x: rect.minX + 18, y: rect.minY - 12)
        default: point = CGPoint(x: rect.maxX - 18, y: rect.maxY + 14)
        }
        return CGPoint(
            x: min(max(point.x, 12), container.width - 12),
            y: min(max(point.y, 12), container.height - 12)
        )
    }

    // MARK: - 浮卡

    private var card: some View {
        ViewThatFits(in: .vertical) {
            cardContent
            ScrollView(.vertical, showsIndicators: false) {
                cardContent
            }
        }
        .frame(width: cardWidth)
        .frame(maxHeight: maxCardHeight)
        .background {
            RoundedRectangle(cornerRadius: 18, style: .continuous)
                .fill(Color("chatBackground"))
        }
        .overlay {
            RoundedRectangle(cornerRadius: 18, style: .continuous)
                .strokeBorder(text.opacity(isDark ? 0.16 : 0.07), lineWidth: 0.5)
        }
        .clipShape(RoundedRectangle(cornerRadius: 18, style: .continuous))
        .shadow(color: .black.opacity(isDark ? 0.55 : 0.26), radius: 30, y: 14)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("onboarding.coach")
    }

    private var cardContent: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline) {
                Text("快速上手")
                    .font(.system(size: 10.5, weight: .semibold))
                    .tracking(1.2)
                    .foregroundStyle(accent)
                Spacer(minLength: 8)
                HStack(spacing: 4) {
                    ForEach(1...OnboardingCoach.pageCount, id: \.self) { index in
                        Capsule()
                            .fill(index == page ? accent.opacity(0.85) : text.opacity(0.13))
                            .frame(width: 14, height: 3)
                    }
                }
            }

            Text(page == 1 ? "界面概览" : "右侧栏")
                .font(.system(size: 22, weight: .semibold))
                .tracking(-0.3)
                .foregroundStyle(text)
                .padding(.top, 12)
                .accessibilityIdentifier("onboarding.title")

            Text(page == 1
                 ? "左侧对话，右侧查看。创建与编辑都在对话里。"
                 : "只负责查看。对话产物、导入内容与上传图片都落在这里。")
                .font(.system(size: 13.5))
                .foregroundStyle(secondary)
                .lineSpacing(4)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 7)

            if page == 1 {
                example
                    .padding(.top, 16)
            }

            VStack(alignment: .leading, spacing: 13) {
                ForEach(Array(rows.enumerated()), id: \.element.id) { index, row in
                    coachRow(row, number: index + 1)
                }
            }
            .padding(.top, page == 1 ? 18 : 20)

            Rectangle()
                .fill(hairline)
                .frame(height: 0.5)
                .padding(.top, 18)

            footer
                .padding(.top, 14)
        }
        .padding(.horizontal, 24)
        .padding(.top, 22)
        .padding(.bottom, 18)
        .fixedSize(horizontal: false, vertical: true)
    }

    private var example: some View {
        HStack(spacing: 8) {
            Text("例")
                .font(.system(size: 10, weight: .bold))
                .foregroundStyle(accent)
                .frame(width: 18, height: 18)
                .background {
                    RoundedRectangle(cornerRadius: 4.5, style: .continuous)
                        .fill(accent.opacity(isDark ? 0.22 : 0.12))
                }

            Text("说「整理成文档」")
                .foregroundStyle(text.opacity(0.82))

            Text("→")
                .foregroundStyle(tertiary)

            Text("右侧栏出现「文档」")
                .foregroundStyle(accent)
                .fontWeight(.medium)

            Spacer(minLength: 0)
        }
        .font(.system(size: 11.5))
        .padding(.horizontal, 12)
        .frame(height: 36)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background {
            RoundedRectangle(cornerRadius: 9, style: .continuous)
                .fill(accent.opacity(isDark ? 0.14 : 0.07))
        }
    }

    private func coachRow(_ row: CoachRow, number: Int) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            if row.muted {
                // 隐形文字占位：Color.clear 没有基线，会让这一行比上面几行左移。
                Text("0").opacity(0).frame(width: 20, height: 20)
            } else {
                Text("\(number)")
                    .font(.system(size: 10, weight: .semibold, design: .rounded))
                    .foregroundStyle(accent)
                    .frame(width: 20, height: 20)
                    .background(Circle().fill(Color("chatBackground")))
                    .overlay(Circle().strokeBorder(accent.opacity(0.50), lineWidth: 1))
            }

            VStack(alignment: .leading, spacing: 3) {
                Text(row.title)
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundStyle(row.muted ? tertiary : text)

                Text(row.detail)
                    .font(.system(size: 11.5))
                    .foregroundStyle(row.muted ? secondary.opacity(0.85) : secondary)
                    .lineSpacing(2)
                    .fixedSize(horizontal: false, vertical: true)

                if !row.shortcuts.isEmpty {
                    HStack(spacing: 12) {
                        ForEach(Array(row.shortcuts.enumerated()), id: \.offset) { _, shortcut in
                            HStack(spacing: 5) {
                                CoachKeycap(label: shortcut.keys, text: text)
                                Text(shortcut.label)
                                    .font(.system(size: 10.5))
                                    .foregroundStyle(tertiary)
                            }
                        }
                    }
                    .padding(.top, 3)
                }
            }

            Spacer(minLength: 0)
        }
    }

    private var footer: some View {
        HStack(spacing: 10) {
            Text(page == 1 ? "以后可在「帮助」重看" : "详细说明见「帮助」")
                .font(.system(size: 10.5))
                .foregroundStyle(tertiary)

            Spacer(minLength: 8)

            if page == 1 {
                Button("跳过", action: onSkip)
                    .buttonStyle(.plain)
                    .font(.system(size: 11.5))
                    .foregroundStyle(tertiary)
                    .padding(.horizontal, 6)
                    .frame(height: 28)
                    .accessibilityIdentifier("onboarding.skip")
            } else {
                Button("上一步", action: onBack)
                    .buttonStyle(.plain)
                    .font(.system(size: 11.5))
                    .foregroundStyle(tertiary)
                    .padding(.horizontal, 6)
                    .frame(height: 28)
                    .accessibilityIdentifier("onboarding.back")
            }

            Button(page == 1 ? "下一步" : "开始使用", action: onAdvance)
                .buttonStyle(.plain)
                .font(.system(size: 12, weight: .semibold))
                .foregroundStyle(isDark ? Color("chatBackgroundDeep") : .white)
                .padding(.horizontal, 16)
                .frame(height: 29)
                .background(Capsule().fill(accent))
                .accessibilityIdentifier(page == 1 ? "onboarding.next" : "onboarding.finish")
        }
    }

    private var rows: [CoachRow] {
        page == 1 ? CoachRow.pageOne : CoachRow.pageTwo
    }
}

private struct CoachRow: Identifiable {
    let title: String
    let detail: String
    var shortcuts: [CoachShortcut] = []
    var muted = false

    var id: String { title }

    static let pageOne: [CoachRow] = [
        CoachRow(
            title: "会话切换",
            detail: "顶栏左侧为当前会话；点击切换，＋ 新建。",
            shortcuts: [
                CoachShortcut(keys: "⌘N", label: "新建"),
                CoachShortcut(keys: "⌘⇧↑↓", label: "切换"),
            ]
        ),
        CoachRow(
            title: "输入栏",
            detail: "一句话描述任务；可拖入图片，按住说话。",
            shortcuts: [
                CoachShortcut(keys: "⇧⏎", label: "换行"),
                CoachShortcut(keys: "⌘⌘", label: "按住说话"),
            ]
        ),
        CoachRow(
            title: "右侧栏",
            detail: "查看对话产生的结果；可随时开合。",
            shortcuts: [CoachShortcut(keys: "⌘⇧B", label: "开合")]
        ),
        CoachRow(
            title: "顶栏",
            detail: "右侧入口打开面板；操作出现在顶栏中部。",
            shortcuts: [CoachShortcut(keys: "⌘1–6", label: "打开入口")]
        ),
    ]

    static let pageTwo: [CoachRow] = [
        CoachRow(title: "浏览器", detail: "与 agent 共用；可读取、操作网页，沿用登录状态。"),
        CoachRow(title: "账单", detail: "支出记录与统计；由对话记账产生。"),
        CoachRow(title: "书架", detail: "本地 EPUB；导入后阅读。"),
        CoachRow(title: "灵阅", detail: "对话生成的 HTML 页面；可下载与分享。"),
        CoachRow(title: "文档", detail: "对话生成的长文；可打标签、划线批注。"),
        CoachRow(title: "图片", detail: "上传或生成；用于检索与配图。"),
        CoachRow(
            title: "更多",
            detail: "右下入口：备忘、记忆、事件、智能体、监控、帮助与快捷键。",
            muted: true
        ),
    ]
}

private struct CoachShortcut {
    let keys: String
    let label: String
}

private struct CoachKeycap: View {
    let label: String
    let text: Color

    var body: some View {
        Text(label)
            .font(.system(size: 10.5, weight: .medium, design: .monospaced))
            .foregroundStyle(text.opacity(0.78))
            .frame(minWidth: 20, minHeight: 18)
            .padding(.horizontal, 5)
            .background {
                RoundedRectangle(cornerRadius: 5, style: .continuous)
                    .fill(text.opacity(0.06))
            }
            .overlay {
                RoundedRectangle(cornerRadius: 5, style: .continuous)
                    .strokeBorder(text.opacity(0.10), lineWidth: 0.5)
            }
    }
}

private struct BadgeDot: View {
    let number: Int
    let fill: Color
    let accent: Color
    let dark: Bool

    var body: some View {
        Text("\(number)")
            .font(.system(size: 10.5, weight: .bold, design: .rounded))
            .foregroundStyle(accent)
            .frame(width: 21, height: 21)
            .background(Circle().fill(fill))
            .overlay(Circle().strokeBorder(accent.opacity(0.55), lineWidth: 1.2))
            .shadow(color: .black.opacity(dark ? 0.42 : 0.20), radius: 5, y: 2)
    }
}

private struct CoachDimShape: Shape {
    let holes: [CGRect]

    func path(in rect: CGRect) -> Path {
        var path = Path()
        path.addRect(rect)
        for hole in holes {
            path.addRoundedRect(in: hole, cornerSize: CGSize(width: 12, height: 12))
        }
        return path
    }
}

#if DEBUG
#Preview("Coach 1") {
    OnboardingCoachView(
        page: 1,
        container: CGSize(width: 1180, height: 800),
        middleFrame: CGRect(x: 6, y: 42, width: 380, height: 752),
        rightSidebarFrame: CGRect(x: 393, y: 42, width: 787, height: 752),
        conversationFrame: CGRect(x: 80, y: 8, width: 146, height: 36),
        topBarFrame: CGRect(x: 930, y: 8, width: 244, height: 36),
        composerFrame: CGRect(x: 6, y: 640, width: 380, height: 100),
        onSkip: {},
        onBack: {},
        onAdvance: {}
    )
    .frame(width: 1180, height: 800)
}
#endif
#endif
