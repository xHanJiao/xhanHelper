#if os(macOS)
import AppKit
import SwiftUI

enum InAppNoticeMetrics {
    static let width: CGFloat = 430
    static let cornerRadius: CGFloat = 16
    static let stackPeek: CGFloat = 10
    static let cardSpacing: CGFloat = 8
    static let expandedMaxHeight: CGFloat = 560
}

struct InAppNoticeFooter {
    let warning: String
    let actionTitle: String
    let action: () -> Void
}

/// 应用内通知卡（通用）：卡面只负责展示标题/正文与可选 footer，点击行为由 `notice.onOpen` 注入。
struct InAppNoticeCardView: View {
    let notice: InAppNotice
    var footer: InAppNoticeFooter? = nil
    let onDismiss: () -> Void

    @Environment(\.colorScheme) private var colorScheme

    private var isDark: Bool { colorScheme == .dark }
    private var title: String { notice.title.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var bodyText: String { notice.body.trimmingCharacters(in: .whitespacesAndNewlines) }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .top, spacing: 10) {
                Button(action: notice.onOpen) {
                    VStack(alignment: .leading, spacing: 4) {
                        if !title.isEmpty {
                            Text(title)
                                .font(.system(size: 14.5, weight: .semibold))
                                .foregroundStyle(XHColor.assistantText)
                                .lineLimit(1)
                        }
                        if !bodyText.isEmpty {
                            Text(bodyText)
                                .font(.system(size: 12.5))
                                .foregroundStyle(XHColor.assistantText.opacity(0.66))
                                .lineSpacing(2.5)
                                .lineLimit(3)
                                .multilineTextAlignment(.leading)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("查看这条通知")

                Button(action: onDismiss) {
                    Image(systemName: "xmark")
                        .font(.system(size: 10, weight: .semibold))
                        .foregroundStyle(XHColor.assistantText.opacity(0.35))
                        .frame(width: 22, height: 22)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("关闭通知")
                .accessibilityLabel("关闭通知")
            }

            if let footer {
                footerRow(footer)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 12)
        .frame(width: InAppNoticeMetrics.width, alignment: .leading)
        .background {
            NoticeSurfaceBackground(cornerRadius: InAppNoticeMetrics.cornerRadius)
        }
        .shadow(
            color: isDark ? .white.opacity(0.06) : .black.opacity(0.13),
            radius: 16,
            y: 8
        )
    }

    private func footerRow(_ footer: InAppNoticeFooter) -> some View {
        VStack(spacing: 0) {
            Rectangle()
                .fill(XHColor.assistantText.opacity(0.08))
                .frame(height: 0.5)
                .padding(.top, 10)
            HStack(spacing: 6) {
                Spacer(minLength: 0)
                Image(systemName: "exclamationmark.circle.fill")
                    .font(.system(size: 11))
                    .foregroundStyle(.orange)
                Text(footer.warning)
                    .font(.system(size: 11.5))
                    .foregroundStyle(XHColor.assistantText.opacity(0.55))
                NoticeActionButton(title: footer.actionTitle, action: footer.action)
            }
            .padding(.top, 8)
        }
    }
}


private struct NoticeActionButton: View {
    let title: String
    let action: () -> Void
    @State private var hovered = false

    var body: some View {
        Button(action: action) {
            Text(title)
                .font(.system(size: 11.5, weight: .medium))
                .foregroundStyle(XHColor.appAccent)
                .padding(.horizontal, 10)
                .frame(height: 26)
                .background {
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .fill(Color.white.opacity(hovered ? 0.78 : 0.62))
                }
                .overlay {
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .strokeBorder(XHColor.assistantText.opacity(0.10), lineWidth: 0.5)
                }
                .contentShape(RoundedRectangle(cornerRadius: 8, style: .continuous))
        }
        .buttonStyle(.plain)
        .onHover { hovered = $0 }
        .help("打开系统通知设置")
        .accessibilityIdentifier("inAppNotice.openSettings")
    }
}

/// 淡蓝霜面：SwiftUI 原生 material 随窗口底图冷暖变化；叠一层 accentSecondary + 白霜提亮。
private struct NoticeSurfaceBackground: View {
    let cornerRadius: CGFloat
    var highlighted: Bool = false
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
        ZStack {
            shape.fill(.regularMaterial)
            shape.fill(XHColor.accentSecondary.opacity(0.10))
            shape.fill(Color.white.opacity(colorScheme == .dark ? 0.05 : 0.16))
            if highlighted {
                shape.fill(XHColor.appAccent.opacity(0.18))
            }
        }
        .overlay {
            shape.strokeBorder(XHColor.assistantText.opacity(0.10), lineWidth: 0.5)
        }
    }
}

/// 通用通知卡栈（挂在窗口级 overlay，整窗顶部水平居中）：
/// - 1 条：单张卡；2 条：前卡 + 1 层卡背；≥3 条：前卡 + 2 层卡背（最多 3 层，其余藏后）。
/// - 点前卡按 `onOpen`；点底部露出的卡背条展开全部（纯 VStack + 自定义滚轮滚动，不用 ScrollView/NSScrollView）。
struct InAppNoticeDeck: View {
    @ObservedObject var center: InAppNoticeCenter
    var footer: InAppNoticeFooter? = nil

    @State private var deckHovered = false
    @State private var frontHeight: CGFloat = 0
    @State private var expandedContentHeight: CGFloat = 0
    @State private var expandedScrollOffset: CGFloat = 0

    var body: some View {
        if !center.notices.isEmpty {
            Group {
                if center.isExpanded {
                    expandedList
                } else {
                    collapsedStack
                }
            }
            .background(NoticeOutsideClickMonitor { inside in
                center.handleOutsideClick(insideDeck: inside)
            })
            .animation(.easeInOut(duration: 0.2), value: center.notices.map(\.id))
            .animation(.easeInOut(duration: 0.2), value: center.isExpanded)
            .transition(.move(edge: .top).combined(with: .opacity))
        }
    }

    /// 展开列表不用 ScrollView/NSScrollView：macOS 26 下 NSScrollView 会在半透明卡片后透出灰底板；
    /// 这里用纯 VStack + 裁剪视口 + 滚轮监听实现滚动；内容不超出时保持原样（不裁剪阴影）。
    @ViewBuilder
    private var expandedList: some View {
        let maxHeight = InAppNoticeMetrics.expandedMaxHeight
        let measured = expandedCards
            .fixedSize(horizontal: false, vertical: true)
            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { height in
                expandedContentHeight = height
                expandedScrollOffset = InAppNoticeScroll.clamp(expandedScrollOffset, contentHeight: height, viewportHeight: maxHeight)
            }
        if expandedContentHeight > maxHeight {
            measured
                .offset(y: -expandedScrollOffset)
                .frame(height: maxHeight, alignment: .top)
                .clipped()
                .overlay(alignment: .trailing) {
                    expandedScrollIndicator(maxOffset: expandedContentHeight - maxHeight, viewportHeight: maxHeight)
                }
                .background(NoticeScrollWheelMonitor { delta in
                    expandedScrollOffset = InAppNoticeScroll.clamp(
                        expandedScrollOffset + delta,
                        contentHeight: expandedContentHeight,
                        viewportHeight: maxHeight
                    )
                    center.noteUserInteraction()
                })
        } else {
            measured
        }
    }

    private func expandedScrollIndicator(maxOffset: CGFloat, viewportHeight: CGFloat) -> some View {
        let thumbHeight = max(28, viewportHeight * viewportHeight / max(expandedContentHeight, viewportHeight))
        let progress = maxOffset > 0 ? expandedScrollOffset / maxOffset : 0
        return Capsule()
            .fill(XHColor.assistantText.opacity(0.25))
            .frame(width: 3, height: thumbHeight)
            .padding(.vertical, 8)
            .padding(.trailing, 2)
            .offset(y: (viewportHeight - 16 - thumbHeight) * progress)
            .frame(maxHeight: .infinity, alignment: .top)
            .allowsHitTesting(false)
    }

    private var expandedCards: some View {
        VStack(spacing: InAppNoticeMetrics.cardSpacing) {
            ForEach(Array(center.notices.enumerated()), id: \.element.id) { index, notice in
                InAppNoticeCardView(
                    notice: notice,
                    footer: index == center.notices.count - 1 ? footer : nil,
                    onDismiss: { center.dismiss(id: notice.id) }
                )
            }
        }
    }

    private var collapsedStack: some View {
        let notices = center.notices
        let front = notices[0]
        let hidden = min(InAppNoticeCenter.maxStackLayers - 1, notices.count - 1)
        let peek = InAppNoticeMetrics.stackPeek
        return ZStack(alignment: .top) {
            if hidden >= 2 {
                ghostLayer(width: InAppNoticeMetrics.width - 16, height: frontHeight)
                    .offset(y: peek * 2)
            }
            if hidden >= 1 {
                ghostLayer(width: InAppNoticeMetrics.width - 8, height: frontHeight)
                    .offset(y: peek)
            }
            InAppNoticeCardView(
                notice: front,
                footer: footer,
                onDismiss: { center.dismiss(id: front.id) }
            )
            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { frontHeight = $0 }
        }
        .padding(.bottom, peek * CGFloat(hidden))
        .frame(width: InAppNoticeMetrics.width, alignment: .top)
        .overlay(alignment: .bottom) {
            if hidden > 0 {
                Button {
                    center.expand()
                } label: {
                    Color.clear
                        .frame(width: InAppNoticeMetrics.width, height: peek * CGFloat(hidden))
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .onHover { inside in
                    guard inside != deckHovered else { return }
                    withAnimation(.easeInOut(duration: 0.12)) { deckHovered = inside }
                    if inside {
                        NSCursor.pointingHand.push()
                    } else {
                        NSCursor.pop()
                    }
                }
                .onDisappear {
                    if deckHovered {
                        deckHovered = false
                        NSCursor.pop()
                    }
                }
                .help("展开全部 \(notices.count) 条通知")
                .accessibilityLabel("展开全部 \(notices.count) 条通知")
                .accessibilityIdentifier("inAppNotice.deck")
            }
        }
    }

    private func ghostLayer(width: CGFloat, height: CGFloat) -> some View {
        NoticeSurfaceBackground(
            cornerRadius: InAppNoticeMetrics.cornerRadius,
            highlighted: deckHovered
        )
        .frame(width: width, height: height)
        .shadow(color: .black.opacity(0.06), radius: 4, y: 2)
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// 窗口级点击监听：把点击是否落在卡片区域内交给回调；事件继续穿透到底下控件。
private struct NoticeOutsideClickMonitor: NSViewRepresentable {
    var onClick: (Bool) -> Void

    func makeNSView(context: Context) -> ClickView {
        let view = ClickView()
        view.onClick = onClick
        return view
    }

    func updateNSView(_ nsView: ClickView, context: Context) {
        nsView.onClick = onClick
    }

    final class ClickView: NSView {
        var onClick: ((Bool) -> Void)?
        private var monitor: Any?

        override func hitTest(_ point: NSPoint) -> NSView? { nil }

        override func viewWillMove(toWindow newWindow: NSWindow?) {
            if newWindow == nil { removeMonitor() }
            super.viewWillMove(toWindow: newWindow)
        }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            installMonitorIfNeeded()
        }

        private func installMonitorIfNeeded() {
            guard window != nil, monitor == nil else { return }
            monitor = NSEvent.addLocalMonitorForEvents(matching: .leftMouseDown) { [weak self] event in
                guard let self, let window = self.window, event.window === window else { return event }
                let point = self.convert(event.locationInWindow, from: nil)
                self.onClick?(self.bounds.contains(point))
                return event
            }
        }

        private func removeMonitor() {
            if let monitor {
                NSEvent.removeMonitor(monitor)
                self.monitor = nil
            }
        }
    }
}

/// 仅监听鼠标/触控板滚轮并转成偏移量；不绘制、不拦截点击（不引入 NSScrollView）。
private struct NoticeScrollWheelMonitor: NSViewRepresentable {
    var onScroll: (CGFloat) -> Void

    func makeNSView(context: Context) -> WheelView {
        let view = WheelView()
        view.onScroll = onScroll
        return view
    }

    func updateNSView(_ nsView: WheelView, context: Context) {
        nsView.onScroll = onScroll
    }

    final class WheelView: NSView {
        var onScroll: ((CGFloat) -> Void)?
        private var monitor: Any?

        override func hitTest(_ point: NSPoint) -> NSView? { nil }

        override func viewWillMove(toWindow newWindow: NSWindow?) {
            if newWindow == nil { removeMonitor() }
            super.viewWillMove(toWindow: newWindow)
        }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            installMonitorIfNeeded()
        }

        private func installMonitorIfNeeded() {
            guard window != nil, monitor == nil else { return }
            monitor = NSEvent.addLocalMonitorForEvents(matching: .scrollWheel) { [weak self] event in
                guard let self, let window = self.window, event.window === window else { return event }
                let point = self.convert(event.locationInWindow, from: nil)
                guard self.bounds.contains(point) else { return event }
                let dy = event.hasPreciseScrollingDeltas ? event.scrollingDeltaY : event.scrollingDeltaY * 12
                self.onScroll?(-dy)
                return nil
            }
        }

        private func removeMonitor() {
            if let monitor {
                NSEvent.removeMonitor(monitor)
                self.monitor = nil
            }
        }
    }
}
#endif
