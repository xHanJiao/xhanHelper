import SwiftUI
#if os(macOS)
import AppKit
import UniformTypeIdentifiers
#else
import UIKit
#endif

/// 聊天里的生成图片卡：左缩略图 + 标题/参数/操作。
/// 单张按内容宽 240 渲染；卡片条里吃满条子的固定宽高（`ArtifactCardMetrics`）。
struct ImageRefCard: View {
    let card: ImageCard
    let baseURL: String
    let token: String
    var width: CGFloat? = nil
    var height: CGFloat? = nil
    let onOpen: () -> Void
    var onStop: (() -> Void)? = nil

    @ObservedObject private var loader = AttachmentImageLoader.shared
    @State private var downloading = false
    #if os(iOS)
    @State private var shareFile: ShareFile?
    #endif

    private var status: ImageCard.Status { card.status }
    private var loadFailed: Bool { status == .ready && loader.failed.contains(card.id) }

    var body: some View {
        HStack(spacing: 10) {
            thumbnail
            copy
        }
        .padding(9)
        .frame(maxWidth: width == nil ? ArtifactCardMetrics.width : .infinity, alignment: .leading)
        .frame(width: width, height: height, alignment: .leading)
        .background(Color("surfaceInput"), in: RoundedRectangle(cornerRadius: 11))
        .contentShape(Rectangle())
        .onTapGesture {
            if status == .ready { onOpen() }
        }
        .onAppear(perform: loadIfNeeded)
        .help(helpText)
        .accessibilityAddTraits(status == .ready ? .isButton : [])
        .accessibilityAction(named: Text("查看大图")) {
            if status == .ready { onOpen() }
        }
        #if os(iOS)
        .sheet(item: $shareFile, onDismiss: { downloading = false }) { file in
            ImageCardShareSheet(items: [file.url])
        }
        #endif
    }

    private var helpText: String {
        switch status {
        case .ready: return "查看大图（可下载原图）"
        case .generating: return "模型正在出图"
        case .error: return card.localError ?? "生成失败"
        case .unavailable: return "图片已超过保留期，无法再查看"
        }
    }

    @ViewBuilder
    private var thumbnail: some View {
        ZStack {
            RoundedRectangle(cornerRadius: 8).fill(Color("bubbleTool"))
            switch status {
            case .ready:
                if loadFailed {
                    clearedMark
                } else if let image = loader.cached(card.id) {
                    platformImage(image)
                } else {
                    ProgressView().controlSize(.small)
                }
            case .generating:
                ProgressView().controlSize(.small)
            case .error:
                Image(systemName: "exclamationmark")
                    .font(.system(size: 18, weight: .bold))
                    .foregroundColor(.red.opacity(0.75))
            case .unavailable:
                clearedMark
            }
        }
        .frame(width: 64, height: 64)
        .clipShape(RoundedRectangle(cornerRadius: 8))
    }

    private var clearedMark: some View {
        Text("图片已清理")
            .font(.system(size: 9))
            .foregroundColor(Color("assistantText").opacity(0.45))
            .multilineTextAlignment(.center)
            .padding(4)
    }

    @ViewBuilder
    private func platformImage(_ image: PlatformImage) -> some View {
        #if os(macOS)
        Image(nsImage: image).resizable().scaledToFill()
        #else
        Image(uiImage: image).resizable().scaledToFill()
        #endif
    }

    private var copy: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(title)
                .font(.system(size: 13.5, weight: .semibold))
                .foregroundColor(Color("assistantText"))
                .lineLimit(1)
                .truncationMode(.tail)
                // UI 回归基线按 identifier 等卡片出现/收尾，避免模型回复里的同名字样造成假阳性。
                .accessibilityIdentifier("chat.image-card")
            Text(status == .ready && loadFailed ? "图片已清理" : card.subtitle)
                .font(.system(size: 11.5))
                .foregroundColor(Color("assistantText").opacity(0.6))
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: 0)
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
                } else if status == .ready {
                    Button(action: download) {
                        Image(systemName: downloading ? "hourglass" : "arrow.down")
                            .font(.system(size: 10, weight: .medium))
                            .frame(width: 18, height: 18)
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
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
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

    private func loadIfNeeded() {
        guard status == .ready, loader.cached(card.id) == nil else { return }
        loader.load(id: card.id, baseURL: baseURL, token: token)
    }

    private var mimeLabel: String {
        guard let sub = card.mime.split(separator: "/").last, !sub.isEmpty else { return "JPEG" }
        return String(sub).uppercased()
    }

    private var fileExtension: String {
        switch card.mime {
        case "image/png": return "png"
        case "image/webp": return "webp"
        case "image/gif": return "gif"
        default: return "jpg"
        }
    }

    private func download() {
        guard !downloading else { return }
        downloading = true
        Task {
            do {
                let data = try await APIClient(baseURL: baseURL, token: token).fetchImageData(id: card.id)
                save(data: data)
            } catch {
                downloading = false
                LogBuffer.shared.error("download generated image \(card.id) failed: \(error)")
                ToastCenter.shared.show("下载失败，请稍后重试")
            }
        }
    }

    private func save(data: Data) {
        let filename = "generated-\(card.id.prefix(8)).\(fileExtension)"
        #if os(macOS)
        let panel = NSSavePanel()
        panel.allowedContentTypes = [UTType(mimeType: card.mime) ?? .jpeg]
        panel.nameFieldStringValue = filename
        panel.begin { response in
            Task { @MainActor in
                downloading = false
                guard response == .OK, let url = panel.url else { return }
                do {
                    try data.write(to: url)
                } catch {
                    LogBuffer.shared.error("save generated image failed: \(error)")
                    ToastCenter.shared.show("保存失败，请检查目录权限")
                }
            }
        }
        #else
        do {
            let url = FileManager.default.temporaryDirectory.appendingPathComponent(filename)
            try data.write(to: url)
            shareFile = ShareFile(url: url)
            // sheet 的 onDismiss 会复位 downloading；这里只负责弹出来
        } catch {
            downloading = false
            LogBuffer.shared.error("save generated image failed: \(error)")
            ToastCenter.shared.show("保存失败，请稍后重试")
        }
        #endif
    }
}

#if os(iOS)
private struct ShareFile: Identifiable {
    let id = UUID()
    let url: URL
}

private struct ImageCardShareSheet: UIViewControllerRepresentable {
    let items: [Any]

    func makeUIViewController(context: Context) -> UIActivityViewController {
        UIActivityViewController(activityItems: items, applicationActivities: nil)
    }

    func updateUIViewController(_ uiViewController: UIActivityViewController, context: Context) {}
}
#endif

#if DEBUG
#Preview("生成中") {
    ImageRefCard(
        card: ImageCard(id: "p", ratio: "4:5", resolution: "1K", localStatus: .generating),
        baseURL: "", token: "", onOpen: {}, onStop: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}

#Preview("成功") {
    ImageRefCard(
        card: ImageCard(id: "a", mime: "image/jpeg", bytes: 180_000, width: 1024, height: 1280,
                        ratio: "4:5", resolution: "1K", available: true),
        baseURL: "", token: "", onOpen: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}

#Preview("失败") {
    ImageRefCard(
        card: ImageCard(id: "e", ratio: "1:1", resolution: "1K", localStatus: .error, localError: "生成超时"),
        baseURL: "", token: "", onOpen: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}
#endif
