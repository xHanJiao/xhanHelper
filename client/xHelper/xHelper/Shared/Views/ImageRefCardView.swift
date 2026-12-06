import SwiftUI

/// 生成图片卡的纯展示层：不碰网络/下载，快照靶可以直接复用。
struct ImageRefCardView: View {
    let card: ImageCard
    var width: CGFloat? = nil
    var height: CGFloat? = nil
    var downloading: Bool = false
    let onOpen: () -> Void
    var onStop: (() -> Void)? = nil
    var onDownload: (() -> Void)? = nil

    private var status: ImageCard.Status { card.status }
    private var compact: Bool { width != nil }

    var body: some View {
        ChatRefCard(
            asset: "sidebar_images",
            width: width,
            height: height,
            railOverlay: railOverlay
        ) {
            VStack(alignment: .leading, spacing: 0) {
                Spacer(minLength: 0)
                ChatCardText(
                    title: title,
                    subtitle: card.subtitle,
                    compact: compact,
                    subtitleLineLimit: 1,
                    titleIdentifier: "chat.image-card"
                )
                Spacer(minLength: 0)
                footer
            }
        }
        .contentShape(Rectangle())
        .onTapGesture {
            if status == .ready { onOpen() }
        }
        .help(helpText)
        .accessibilityAddTraits(status == .ready ? .isButton : [])
        .accessibilityAction(named: Text("查看大图")) {
            if status == .ready { onOpen() }
        }
    }

    /// 插画上叠状态：生成中转圈，失败叠感叹号，已清理压暗。
    private var railOverlay: AnyView? {
        switch status {
        case .generating:
            return AnyView(ProgressView().controlSize(.small))
        case .error:
            return AnyView(
                Image(systemName: "exclamationmark")
                    .font(.system(size: 14, weight: .bold))
                    .foregroundColor(.red.opacity(0.75))
            )
        case .unavailable:
            return AnyView(Color("surfaceInput").opacity(0.55))
        case .ready:
            return nil
        }
    }

    private var helpText: String {
        switch status {
        case .ready: return "查看大图（可下载原图）"
        case .generating: return "模型正在出图"
        case .error: return card.localError ?? "生成失败"
        case .unavailable: return "图片已超过保留期，无法再查看"
        }
    }

    private var footer: some View {
        HStack(spacing: 6) {
            Text(footText)
                .font(.system(size: 10))
                .foregroundColor(Color("assistantText").opacity(0.45))
            Spacer(minLength: 0)
            if status == .generating, let onStop {
                Button("停止", action: onStop)
                    .buttonStyle(.plain)
                    .font(.system(size: 10))
                    .foregroundColor(Color("appAccent"))
            } else if status == .ready, let onDownload {
                Button(action: onDownload) {
                    Image(systemName: downloading ? "hourglass" : "arrow.down")
                        .font(.system(size: 10, weight: .medium))
                        .frame(width: 20, height: 20)
                        .background(
                            RoundedRectangle(cornerRadius: 6)
                                .strokeBorder(Color("assistantText").opacity(0.16), lineWidth: 0.5)
                        )
                }
                .buttonStyle(.plain)
                .foregroundColor(Color("assistantText").opacity(0.55))
                .help("下载原图")
                .disabled(downloading)
            }
        }
    }

    private var title: String {
        switch status {
        case .generating: return "正在生成图片…"
        case .error: return "这次没有生成成功"
        case .unavailable: return "图片已清理"
        case .ready: return "图片已生成"
        }
    }

    private var footText: String {
        switch status {
        case .generating:
            return [card.resolution ?? "1K", card.ratio].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
        case .ready:
            return mimeLabel
        case .error:
            return "请求已结束"
        case .unavailable:
            return ""
        }
    }

    private var mimeLabel: String {
        guard let sub = card.mime.split(separator: "/").last, !sub.isEmpty else { return "JPEG" }
        return String(sub).uppercased()
    }
}

#if DEBUG
#Preview("生成中") {
    ImageRefCardView(
        card: ImageCard(id: "p", ratio: "4:5", resolution: "1K", localStatus: .generating),
        onOpen: {}, onStop: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}

#Preview("成功") {
    ImageRefCardView(
        card: ImageCard(id: "a", mime: "image/jpeg", bytes: 180_000, width: 1024, height: 1280,
                        ratio: "4:5", resolution: "1K", available: true),
        onOpen: {}, onDownload: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}

#Preview("失败") {
    ImageRefCardView(
        card: ImageCard(id: "e", ratio: "1:1", resolution: "1K", localStatus: .error, localError: "生成超时"),
        onOpen: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}
#endif
