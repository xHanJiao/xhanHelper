import Foundation

/// 导入接口统一 warnings schema（文档 / 灵阅共用）。
struct ImportWarning: Codable, Equatable, Identifiable {
    let code: String
    let message: String
    let count: Int

    var id: String { "\(code)|\(message)" }
}

/// `POST /api/documents/import` 返回的文档摘要（不含正文）。
struct ImportedDocumentSummary: Codable, Equatable {
    let id: String
    let title: String
    let tags: String?
    let audience: String?
    let status: Int?
    let conversationId: String?
    let createdAt: String?

    enum CodingKeys: String, CodingKey {
        case id, title, tags, audience, status
        case conversationId = "conversation_id"
        case createdAt = "created_at"
    }
}

/// `POST /api/artifacts/import` 返回的灵阅摘要（不含 html/source_html）。
struct ImportedArtifactSummary: Codable, Equatable {
    let id: String
    let title: String
    let summary: String
    let tags: String?
    let policyVersion: Int?
    let effectiveJS: Bool?
    let conversationId: String?
    let createdAt: String?

    enum CodingKeys: String, CodingKey {
        case id, title, summary, tags
        case policyVersion = "policy_version"
        case effectiveJS = "effective_js"
        case conversationId = "conversation_id"
        case createdAt = "created_at"
    }
}

struct DocumentImportResponse: Codable, Equatable {
    let document: ImportedDocumentSummary
    let warnings: [ImportWarning]
}

struct ArtifactImportResponse: Codable, Equatable {
    let artifact: ImportedArtifactSummary
    let warnings: [ImportWarning]
}
