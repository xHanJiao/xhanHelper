import SwiftUI

/// 用户消息下方操作栏（桌面 hover / iOS 点气泡展开；纯图片消息 iOS 常显）。
/// 隐藏态保留占位但不接收命中事件，避免布局跳动与隐形按钮拦截点击。
struct MessageActionBar: View {
    let message: Message
    let cost: MessageCostSummary?
    let isAdmin: Bool
    let isHistory: Bool
    let isEphemeral: Bool
    let isTurnActive: Bool
    let isCompacting: Bool
    let isBusy: Bool
    let isShown: Bool
    let onCopy: () -> Void
    let onFork: () -> Void
    let onRewind: () -> Void
    let onDebug: () -> Void

    #if os(iOS)
    private let controlHeight: CGFloat = 36
    private let buttonSize: CGFloat = 36
    private let iconSize: CGFloat = 15
    #else
    private let controlHeight: CGFloat = 22
    private let buttonSize: CGFloat = 22
    private let iconSize: CGFloat = 14
    #endif

    var body: some View {
        let state = ForkRewindCore.actionState(
            role: message.role,
            id: message.id,
            content: message.content,
            isHistory: isHistory,
            isEphemeral: isEphemeral,
            isAdmin: isAdmin,
            isTurnActive: isTurnActive,
            isCompacting: isCompacting,
            isBusy: isBusy
        )
        let costText = cost.flatMap {
            ForkRewindCore.formatMessageCost(total: $0.total, calls: $0.calls, unpricedModels: $0.unpricedModels)
        }
        let timeText = ForkRewindCore.formatMessageTime(iso: message.createdAt)

        HStack(spacing: 4) {
            if state.showCopy {
                actionButton("doc.on.doc", label: ForkRewindCore.labelCopy, id: "copy", action: onCopy)
            }
            if state.showFork {
                actionButton("arrow.triangle.branch", label: ForkRewindCore.labelFork, id: "fork",
                             disabled: state.disabled, action: onFork)
            }
            if state.showRewind {
                actionButton("arrow.uturn.backward", label: ForkRewindCore.labelRewind, id: "rewind",
                             disabled: state.disabled, action: onRewind)
            }
            if let costText {
                Text(costText)
                    .font(.caption2)
                    .foregroundColor(.secondary)
                    .lineLimit(1)
                    .accessibilityLabel(costAccessibilityLabel(costText))
            }
            if !timeText.isEmpty {
                Text(timeText)
                    .font(.caption2)
                    .foregroundColor(.secondary)
                    .lineLimit(1)
            }
            if state.showDebug {
                actionButton("ladybug.fill", label: ForkRewindCore.labelDebug, id: "debug", action: onDebug)
            }
        }
        .frame(height: controlHeight)
        .opacity(isShown ? 1 : 0)
        .allowsHitTesting(isShown)
        .accessibilityHidden(!isShown)
    }

    private func costAccessibilityLabel(_ text: String) -> String {
        guard let models = cost?.unpricedModels, !models.isEmpty else { return "本条消息消耗 \(text)" }
        return "本条消息消耗 \(text)，含未定价模型：\(models.joined(separator: "、"))"
    }

    @ViewBuilder
    private func actionButton(_ systemImage: String, label: String, id: String,
                              disabled: Bool = false, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Image(systemName: systemImage)
                .font(.system(size: iconSize))
                .frame(width: buttonSize, height: buttonSize)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .foregroundColor(.secondary)
        .disabled(disabled)
        .opacity(disabled ? 0.4 : 1)
        .accessibilityLabel(label)
        .accessibilityIdentifier("message.action.\(id)")
    }
}
