import Foundation

/// 消息里的一条 HTML 产物引用（服务端 `artifacts` 字段下发）。
/// 只带 id/标题/摘要——**正文永远不在这里**，点开才按 id 拉。
struct ArtifactRef: Codable, Identifiable, Hashable {
    let id: String
    var type: String = "html"
    var title: String = ""
    var summary: String = ""
}

/// `GET /api/artifacts/:id` 的响应（唯一带正文的地方）。
/// policy_version / effective_js / image_ids 缺省按 0 / 禁 JS / 空处理（旧服务端兼容）；类型严格解码。
struct ArtifactPayload: Codable, Identifiable {
    let id: String
    let title: String
    let summary: String
    let html: String
    var policyVersion: Int? = nil
    var effectiveJS: Bool? = nil
    var imageIds: [String]? = nil

    enum CodingKeys: String, CodingKey {
        case id, title, summary, html
        case policyVersion = "policy_version"
        case effectiveJS = "effective_js"
        case imageIds = "image_ids"
    }

    var resolvedPolicyVersion: Int { max(0, policyVersion ?? 0) }
    var resolvedEffectiveJS: Bool { resolvedPolicyVersion >= 1 && (effectiveJS ?? false) }
    var resolvedMeta: ArtifactHTMLMeta {
        ArtifactHTMLMeta(policyVersion: resolvedPolicyVersion, effectiveJS: resolvedEffectiveJS, imageIDs: imageIds ?? [])
    }
}

/// `GET /api/artifacts/:id/html` 的结果：304 时 `html == nil`，调用方用本地缓存。
struct ArtifactHTMLResponse {
    let notModified: Bool
    let html: String?
    let etag: String?
    let policyVersion: Int
    let effectiveJS: Bool
    let imageIDs: [String]

    init(notModified: Bool, html: String?, etag: String?, policyVersion: Int = 0, effectiveJS: Bool = false, imageIDs: [String] = []) {
        self.notModified = notModified
        self.html = html
        self.etag = etag
        self.policyVersion = policyVersion
        self.effectiveJS = policyVersion >= 1 && effectiveJS
        self.imageIDs = ArtifactHTMLPolicy.normalizedImageIDs(imageIDs)
    }

    var meta: ArtifactHTMLMeta {
        ArtifactHTMLMeta(policyVersion: policyVersion, effectiveJS: effectiveJS, imageIDs: imageIDs, etag: etag)
    }
}

/// `GET /api/artifacts` 的列表项（右栏「灵阅」）：**不含正文**，点开才按 id 拉。
struct ArtifactSummary: Codable, Identifiable {
    let id: String
    let title: String
    let summary: String
    /// 逗号分隔的标签（服务端归一化过）。必填规则上线前生成的老页为空。
    var tags: String? = nil
    let conversationId: String
    let createdAt: String

    enum CodingKeys: String, CodingKey {
        case id, title, summary, tags
        case conversationId = "conversation_id"
        case createdAt = "created_at"
    }
}

struct ArtifactListResponse: Codable {
    let items: [ArtifactSummary]
    let total: Int
}

/// `POST /api/artifacts/:id/share` 的响应：token + 相对路径（客户端用 baseURL 拼绝对地址）。
struct ArtifactShare: Codable {
    let token: String
    let url: String
}

/// `DELETE /api/artifacts/:id/share` 的响应：`revoked=false` 表示本来就没分享。
struct ArtifactUnshare: Codable {
    let revoked: Bool
}
