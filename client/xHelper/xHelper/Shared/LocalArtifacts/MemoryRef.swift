import Foundation

/// 一条记忆在聊天卡片里的轻量引用（只存展示需要的字段，可本地落盘）。
/// 由 `MemoryArtifactProducer` 从 `record_memory` 的 tool_result 构造。
struct MemoryRef: Identifiable, Equatable, Codable, Hashable {
    let id: String
    var topic: String
    var content: String

    var title: String { topic.isEmpty ? "记忆" : topic }
}

/// `record_memory` / `push_card` 结果 → MemoryRef。
/// record_memory 只认 add / update（data 里的最终 topic / memory_value 优先，旧服务端退回入参）；
/// push_card 从 data 取 id / topic / memory_value（不依赖 action，不读 args）。
enum MemoryArtifactProducer {
    static func ref(function: String, args: [String: Any], data: [String: Any]?) -> MemoryRef? {
        if function == "push_card" {
            guard let id = data?["id"] as? String, !id.isEmpty else { return nil }
            let topic = (data?["topic"] as? String) ?? ""
            guard let content = data?["memory_value"] as? String, !content.isEmpty else { return nil }
            return MemoryRef(id: id, topic: topic, content: content)
        }
        guard function == "record_memory",
              let action = data?["action"] as? String,
              action == "add" || action == "update"
        else { return nil }
        guard let id = data?["id"] as? String, !id.isEmpty else { return nil }

        let topic = (data?["topic"] as? String) ?? (args["topic"] as? String) ?? ""
        let content = (data?["memory_value"] as? String) ?? (args["summary"] as? String) ?? ""
        guard !content.isEmpty else { return nil }
        return MemoryRef(id: id, topic: topic, content: content)
    }
}
