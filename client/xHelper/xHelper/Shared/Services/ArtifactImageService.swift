import Foundation
import WebKit

/// 灵阅正文里的图片是 `image:<id>` 引用：`<img>` 标签带不了 Authorization 头，
/// 所以注册自定义 scheme，由这里带 Bearer 取字节再回给 WebKit。
///
/// 缓存只存**字节 + MIME**。不要复用 `AttachmentImageLoader`：那边存的是解码后的
/// `PlatformImage`，给聊天气泡用，会话内不回收；这里要的是能直接交给 URL loading system 的原始字节。
@MainActor
final class ArtifactImageService {
    static let shared = ArtifactImageService()

    private let cache = NSCache<NSString, CachedImage>()
    private var inflight: [String: Task<CachedImage, Error>] = [:]
    private var baseURL = ""
    private var token = ""

    private init() {
        cache.totalCostLimit = 64 << 20
        cache.countLimit = 64
    }

    /// 跟随 `ArtifactOpenCoordinator.configure` 一起换配置（登录/切换服务器）。
    func configure(baseURL: String, token: String) {
        self.baseURL = baseURL
        self.token = token
        cache.removeAllObjects()
    }

    /// 每个 WKWebView 一个新 handler（避免多 web view 共用一个实例的兼容性问题）。
    /// allowedImageIDs 来自服务端 `image_ids`（本页白名单）；handler 先查白名单再查缓存。
    func makeHandler(allowedImageIDs: Set<String>) -> ArtifactImageSchemeHandler {
        ArtifactImageSchemeHandler(service: self, allowedImageIDs: allowedImageIDs)
    }

    fileprivate func image(id: String) async throws -> CachedImage {
        if let hit = cache.object(forKey: id as NSString) {
            return hit
        }
        // 同一张图在页面里重复引用时复用同一次请求（缓存只有首次完成后才生效）
        if let task = inflight[id] {
            return try await task.value
        }
        guard !baseURL.isEmpty, !token.isEmpty else {
            throw NSError(domain: "ArtifactImage", code: -1,
                userInfo: [NSLocalizedDescriptionKey: "图片服务未配置"])
        }
        let client = APIClient(baseURL: baseURL, token: token)
        let task = Task { () throws -> CachedImage in
            let (data, mime) = try await client.imageBytes(id: id)
            return CachedImage(data: data, mime: mime)
        }
        inflight[id] = task
        defer { inflight[id] = nil }
        let entry = try await task.value
        cache.setObject(entry, forKey: id as NSString, cost: entry.data.count)
        return entry
    }
}

@MainActor
final class CachedImage: NSObject {
    let data: Data
    let mime: String

    init(data: Data, mime: String) {
        self.data = data
        self.mime = mime
    }
}

/// WKURLSchemeTask 调过 stop 之后不能再回调，否则 WebKit 抛 ObjC 异常；用 box 记状态。
@MainActor
final class SchemeTaskBox {
    var stopped = false
}

/// `image:<id>` 的 WKURLSchemeHandler。取图失败只让那张图裂，不影响整页。
@MainActor
final class ArtifactImageSchemeHandler: NSObject, WKURLSchemeHandler {
    static let scheme = "image"

    private let service: ArtifactImageService
    private let allowedImageIDs: Set<String>
    private var tasks: [ObjectIdentifier: SchemeTaskBox] = [:]

    init(service: ArtifactImageService, allowedImageIDs: Set<String> = []) {
        self.service = service
        self.allowedImageIDs = Set(allowedImageIDs.map { $0.lowercased() })
        super.init()
    }

    func webView(_ webView: WKWebView, start urlSchemeTask: WKURLSchemeTask) {
        guard let url = urlSchemeTask.request.url,
              let id = ArtifactHTMLPolicy.allowedImageID(from: url, whitelist: allowedImageIDs) else {
            urlSchemeTask.didFailWithError(Self.notAllowed)
            return
        }

        let key = ObjectIdentifier(urlSchemeTask)
        let box = SchemeTaskBox()
        tasks[key] = box
        Task {
            defer { tasks[key] = nil }
            guard !box.stopped else { return }
            do {
                let image = try await service.image(id: id)
                guard !box.stopped else { return }
                let headers = [
                    "Content-Type": image.mime,
                    "Content-Length": String(image.data.count),
                    "X-Content-Type-Options": "nosniff",
                    "Cache-Control": "no-store",
                ]
                let response = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: headers)
                    ?? URLResponse(url: url, mimeType: image.mime, expectedContentLength: image.data.count, textEncodingName: nil)
                urlSchemeTask.didReceive(response)
                urlSchemeTask.didReceive(image.data)
                urlSchemeTask.didFinish()
            } catch {
                LogBuffer.shared.error("ArtifactImageSchemeHandler \(id): \(error)")
                guard !box.stopped else { return }
                urlSchemeTask.didFailWithError(error)
            }
        }
    }

    func webView(_ webView: WKWebView, stop urlSchemeTask: WKURLSchemeTask) {
        let key = ObjectIdentifier(urlSchemeTask)
        tasks[key]?.stopped = true
        tasks[key] = nil
    }

    private static var notAllowed: NSError {
        NSError(domain: "ArtifactImage", code: -3,
            userInfo: [NSLocalizedDescriptionKey: "图片不在本页白名单"])
    }
}
