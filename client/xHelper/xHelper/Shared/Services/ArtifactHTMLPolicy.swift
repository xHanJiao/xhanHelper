import CryptoKit
import Foundation

/// 灵阅安全 HTML Profile v1 的客户端纯逻辑（不依赖 SwiftUI/WebKit，SwiftPM 可直接测）：
/// 基线占位填充、CSP/权限响应头常量、render-url/内容响应元数据解析、导航白名单、image 白名单、缓存展示模式。

/// 版式基线（与 server/internal/controller/artifact.go 的 artifactBaselineCSS 保持一致）。
/// v1 canonical 只带空的 `<style id="xh-baseline"></style>` 占位，渲染期填当前基线（不写库）。
let artifactBaselineCSS = """
html,body{margin:0;padding:0;background:#fff}
html{min-height:100%}
body{box-sizing:border-box;min-height:100vh;padding:24px 20px;line-height:1.6;font-size:16px;font-family:-apple-system,"PingFang SC",sans-serif;overflow-x:hidden;word-break:break-word;-webkit-font-smoothing:antialiased}
body > *{max-width:min(760px,100%);margin-left:auto;margin-right:auto}
img{max-width:100%;height:auto}
table{max-width:100%;border-collapse:collapse}
pre,code{white-space:pre-wrap;word-break:break-word}
"""

/// 内容端点同款 CSP（canonical meta 也用这一串，不含 sandbox/frame-ancestors）。
enum ArtifactCSP {
    static let v1 = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob: image:; font-src data:; media-src data: blob:; connect-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; manifest-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"
    static let staticVariant = "default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src data: blob: image:; font-src data:; media-src data: blob:; connect-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; manifest-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"
    static let permissionsPolicy = "accelerometer=(), autoplay=(), camera=(), clipboard-read=(), clipboard-write=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=()"
}

/// 一次渲染需要的全部输入（Equatable：内容没变不重载 WebView）。
struct ArtifactRenderSpec: Equatable {
    /// 已按策略填好基线的 HTML（v1 填占位；v0 走旧注入）。
    let html: String
    let policyVersion: Int
    let effectiveJS: Bool
    let imageIDs: [String]
    /// 整页内容 SHA-256（构造时算一次；避免 SwiftUI body 每次比较 8MB 字符串，也避免只取首尾导致改版碰撞）。
    let contentDigest: String

    init(html: String, policyVersion: Int, effectiveJS: Bool, imageIDs: [String]) {
        let pv = max(0, policyVersion)
        self.html = html
        self.policyVersion = pv
        self.effectiveJS = pv >= 1 && effectiveJS
        self.imageIDs = ArtifactHTMLPolicy.normalizedImageIDs(imageIDs)
        self.contentDigest = ArtifactHTMLPolicy.contentDigest(html)
    }

    var allowedImageIDs: Set<String> { Set(imageIDs.map { $0.lowercased() }) }

    /// 轻量视图标识：整页摘要 + 元数据（改版后同长度同首尾也能区分）。
    var viewIdentity: String {
        "\(contentDigest)|\(policyVersion)|\(effectiveJS)|\(imageIDs.joined(separator: ","))"
    }
}

/// 服务端 `/api/artifacts/:id/html` 响应头 / 缓存元数据。
struct ArtifactHTMLMeta: Codable, Equatable {
    var policyVersion: Int = 0
    var effectiveJS: Bool = false
    var imageIDs: [String] = []
    var etag: String? = nil

    enum CodingKeys: String, CodingKey {
        case policyVersion = "policy_version"
        case effectiveJS = "effective_js"
        case imageIDs = "image_ids"
        case etag
    }

    init(policyVersion: Int = 0, effectiveJS: Bool = false, imageIDs: [String] = [], etag: String? = nil) {
        let pv = max(0, policyVersion)
        self.policyVersion = pv
        // 有效 JS 模式 = policy_version>=1 且服务端 effective_js；缺省/非法按禁 JS。
        self.effectiveJS = pv >= 1 && effectiveJS
        self.imageIDs = ArtifactHTMLPolicy.normalizedImageIDs(imageIDs)
        self.etag = (etag?.isEmpty == false) ? etag : nil
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let pv = try c.decodeIfPresent(Int.self, forKey: .policyVersion) ?? 0
        let eff = try c.decodeIfPresent(Bool.self, forKey: .effectiveJS) ?? false
        let ids = try c.decodeIfPresent([String].self, forKey: .imageIDs) ?? []
        let tag = try c.decodeIfPresent(String.self, forKey: .etag)
        self.init(policyVersion: pv, effectiveJS: eff, imageIDs: ids, etag: tag)
    }

    /// 从 `/html` 响应头解析（缺失/非法按 0/禁 JS；类型严格：policy 非整数按 0）。
    static func fromHeaders(policyVersion: String?, effectiveJS: String?, imageIDs: String?, etag: String?) -> ArtifactHTMLMeta {
        let pv = Int((policyVersion ?? "").trimmingCharacters(in: .whitespacesAndNewlines)) ?? 0
        let effRaw = (effectiveJS ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let eff = effRaw == "1" || effRaw == "true"
        let ids = (imageIDs ?? "").split(separator: ",").map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
        return ArtifactHTMLMeta(policyVersion: pv, effectiveJS: eff, imageIDs: Array(ids), etag: etag)
    }

    /// 200 用响应头（缺省即 0/禁 JS）；304 时响应头缺哪项就沿用缓存（保留模式）。
    static func forResponse(statusCode: Int, policyVersion: String?, effectiveJS: String?, imageIDs: String?, etag: String?, cached: ArtifactHTMLMeta?) -> ArtifactHTMLMeta {
        if statusCode == 304, let cached {
            let meta = ArtifactHTMLMeta.fromHeaders(
                policyVersion: policyVersion ?? String(cached.policyVersion),
                effectiveJS: effectiveJS ?? (cached.effectiveJS ? "1" : "0"),
                imageIDs: imageIDs ?? cached.imageIDs.joined(separator: ","),
                etag: etag ?? cached.etag
            )
            return meta
        }
        return ArtifactHTMLMeta.fromHeaders(policyVersion: policyVersion, effectiveJS: effectiveJS, imageIDs: imageIDs, etag: etag)
    }
}

enum ArtifactHTMLPolicy {
    static let pageScheme = "xhan-artifact"
    static let pageURL = URL(string: "xhan-artifact://page/index.html")!
    static let baselinePlaceholder = "<style id=\"xh-baseline\"></style>"

    /// 整页 SHA-256（hex）；用于渲染视图标识与缓存/改版判定。
    static func contentDigest(_ html: String) -> String {
        SHA256.hash(data: Data(html.utf8)).map { String(format: "%02x", $0) }.joined()
    }

    // MARK: 基线占位

    /// v1：只替换空的基线占位（脚本里出现 `</head>` 也不误伤；不向 v1 canonical 里另外拼标签）。
    static func fillBaselinePlaceholder(_ html: String, baseline: String = artifactBaselineCSS) -> String {
        guard let range = html.range(of: baselinePlaceholder) else { return html }
        return html.replacingCharacters(in: range, with: "<style id=\"xh-baseline\">\(baseline)</style>")
    }

    /// v0 老页：沿用原有注入逻辑（在 `<head>` 开头插 charset + 基线 style）。
    static func injectingLegacyBaseline(_ html: String) -> String {
        let prefix = "<meta charset=\"utf-8\"><style>\(artifactBaselineCSS)</style>"
        guard let headStart = html.range(of: "<head", options: .caseInsensitive),
              let tagEnd = html[headStart.lowerBound...].firstIndex(of: ">") else {
            return prefix + html
        }
        var out = html
        out.insert(contentsOf: prefix, at: html.index(after: tagEnd))
        return out
    }

    /// 按 policy_version 准备展示用 HTML：v1 只填占位；v0 走旧注入。
    static func prepareHTML(_ html: String, policyVersion: Int) -> String {
        policyVersion >= 1 ? fillBaselinePlaceholder(html) : injectingLegacyBaseline(html)
    }

    /// 在线以最新 API 元数据为准；离线缓存一律禁 JS（静态展示）。
    static func displaySpec(html: String, meta: ArtifactHTMLMeta, online: Bool) -> ArtifactRenderSpec {
        let pv = max(0, meta.policyVersion)
        let effective = online && pv >= 1 && meta.effectiveJS
        return ArtifactRenderSpec(
            html: prepareHTML(html, policyVersion: pv),
            policyVersion: pv,
            effectiveJS: effective,
            imageIDs: meta.imageIDs
        )
    }

    /// 静态导出（下载 / PDF）：新端用 `?static=1`；旧端兼容 `?inline=1` 同样恒为无脚本静态变体。
    static func staticExportPath(id: String) -> String {
        "/api/artifacts/\(id)/html?static=1"
    }

    // MARK: 内容响应头

    static func contentSecurityPolicy(effectiveJS: Bool) -> String {
        effectiveJS
            ? "sandbox allow-scripts; frame-ancestors 'none'; " + ArtifactCSP.v1
            : "sandbox; frame-ancestors 'none'; " + ArtifactCSP.staticVariant
    }

    static func pageResponseHeaders(effectiveJS: Bool) -> [String: String] {
        [
            "Content-Type": "text/html; charset=utf-8",
            "Content-Security-Policy": contentSecurityPolicy(effectiveJS: effectiveJS),
            "X-Content-Type-Options": "nosniff",
            "Referrer-Policy": "no-referrer",
            "Permissions-Policy": ArtifactCSP.permissionsPolicy,
            "Cache-Control": "no-store",
        ]
    }

    // MARK: image 白名单

    /// 只接受 UUID 形状且在本页 `image_ids` 白名单里的图片（先查白名单再查缓存）。
    static func normalizedImageIDs(_ ids: [String]) -> [String] {
        var seen = Set<String>()
        var out: [String] = []
        for raw in ids {
            let id = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            guard UUID(uuidString: id) != nil, !seen.contains(id) else { continue }
            seen.insert(id)
            out.append(id)
        }
        return out
    }

    static func isAllowedImageID(_ id: String, whitelist: Set<String>) -> Bool {
        let lowered = id.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard UUID(uuidString: lowered) != nil else { return false }
        return whitelist.contains(lowered)
    }

    /// 解析 `image:<id>` 请求 URL；不在白名单/格式非法返回 nil。
    static func allowedImageID(from url: URL?, whitelist: Set<String>) -> String? {
        guard let url, url.scheme?.lowercased() == "image" else { return nil }
        let raw = url.absoluteString
        let prefix = "image:"
        guard raw.lowercased().hasPrefix(prefix) else { return nil }
        let id = String(raw.dropFirst(prefix.count))
            .trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        guard isAllowedImageID(id, whitelist: whitelist) else { return nil }
        return id.lowercased()
    }
}

/// 导航白名单：仅允许初始加载（我们的页面 URL / about:blank）与同文档锚点；
/// 其余（http/https/file/data/blob/javascript/其他自定义 scheme/新窗口）一律取消。
struct ArtifactNavigationPolicy: Equatable {
    let baseURL: URL
    private var allowedInitial = false

    init(baseURL: URL = ArtifactHTMLPolicy.pageURL) {
        self.baseURL = baseURL
    }

    mutating func allows(_ url: URL?) -> Bool {
        guard let url else { return false }
        if !allowedInitial {
            let raw = url.absoluteString.lowercased()
            if url.scheme?.lowercased() == "about" && raw == "about:blank" {
                allowedInitial = true
                return true
            }
            if Self.sameDocument(url, baseURL) {
                allowedInitial = true
                return true
            }
        }
        return Self.sameDocument(url, baseURL)
    }

    static func sameDocument(_ a: URL, _ b: URL) -> Bool {
        stripFragment(a) == stripFragment(b)
    }

    private static func stripFragment(_ url: URL) -> String {
        var comps = URLComponents(url: url, resolvingAgainstBaseURL: false)
        comps?.fragment = nil
        return comps?.string ?? url.absoluteString
    }
}
