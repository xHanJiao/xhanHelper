import SwiftUI
#if os(macOS)
import AppKit
import UniformTypeIdentifiers
#else
import UIKit
#endif

/// 聊天里的生成图片卡：行为和下载逻辑在这里，展示交给 `ImageRefCardView`。
/// 卡内不再加载缩略图——左栏是 `sidebar_images` 插画，点卡看大图。
struct ImageRefCard: View {
    let card: ImageCard
    let baseURL: String
    let token: String
    var width: CGFloat? = nil
    var height: CGFloat? = nil
    let onOpen: () -> Void
    var onStop: (() -> Void)? = nil

    @State private var downloading = false
    #if os(iOS)
    @State private var shareFile: ShareFile?
    #endif

    var body: some View {
        ImageRefCardView(
            card: card,
            width: width,
            height: height,
            downloading: downloading,
            onOpen: onOpen,
            onStop: onStop,
            onDownload: download
        )
        #if os(iOS)
        .sheet(item: $shareFile, onDismiss: { downloading = false }) { file in
            ImageCardShareSheet(items: [file.url])
        }
        #endif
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
