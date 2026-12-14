import Foundation

/// 服务端 `task` 工具结果里的 `writes` → 聊天卡片（契约见 `tool.WorkerWrite`）。
///
/// 纯逻辑：只认 `kind` / `id`，未知 kind 跳过（旧客户端遇到新 kind 安静忽略，不误出卡）。
/// 服务端已在子会话里从真实 ToolCallLog 提炼、同目标去重，这里只做展示映射。
enum WorkerWriteCards {
    struct Write: Equatable {
        let kind: String
        let id: String
        let title: String
        let tags: String?
        let preview: String?
        let summary: String
    }

    /// 解析一条 write；缺 kind/id 视为无效。
    static func parse(_ raw: [String: Any]) -> Write? {
        guard let kind = raw["kind"] as? String, !kind.isEmpty,
              let id = raw["id"] as? String, !id.isEmpty
        else { return nil }
        return Write(
            kind: kind,
            id: id,
            title: raw["title"] as? String ?? "",
            tags: raw["tags"] as? String,
            preview: raw["preview"] as? String,
            summary: raw["summary"] as? String ?? ""
        )
    }

    /// 灵阅卡：只认 html。
    static func htmlCard(_ write: Write) -> (id: String, title: String, summary: String)? {
        guard write.kind == "html" else { return nil }
        return (write.id, write.title, write.summary)
    }

    /// 文档卡：只认 document。语义与 `DocumentArtifactProducer.patch` 对齐：
    /// tags 缺失 = 保留旧值，空串 = 显式清空；preview 缺失 = 保留旧值。
    static func documentPatch(_ write: Write) -> DocumentRefPatch? {
        guard write.kind == "document" else { return nil }
        return DocumentRefPatch(
            id: write.id,
            title: write.title.isEmpty ? nil : write.title,
            tags: write.tags.map(DocumentArtifactProducer.parseTags),
            preview: DocumentArtifactProducer.makePreview(write.preview)
        )
    }
}
