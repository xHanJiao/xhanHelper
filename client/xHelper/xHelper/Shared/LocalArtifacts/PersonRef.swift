import Foundation

/// 一张人物卡在聊天卡片里的轻量引用（只存展示需要的字段，可本地落盘）。
/// 由 `PersonArtifactProducer` 从 `record_person` 的 tool_result 构造。
struct PersonRef: Identifiable, Equatable, Codable, Hashable {
    let id: String
    var name: String
    var relation: String
    var circle: String
    var action: String

    var title: String { name.isEmpty ? "人物" : name }

    var actionLabel: String {
        switch action {
        case "created": return "已记录人物"
        case "updated": return "已更新人物"
        case "facts_added": return "新增人物事实"
        case "summary_updated": return "更新人物摘要"
        case "merged": return "已合并人物卡"
        default: return "人物"
        }
    }

    /// circle · relation 非空则拼接，否则用动作文案兜底（旧服务端没有展示字段时）。
    var subtitle: String {
        let parts = [circle, relation].filter { !$0.isEmpty }
        return parts.isEmpty ? actionLabel : parts.joined(separator: " · ")
    }
}

/// `record_person` 结果 → PersonRef。
/// action 只认写成功白名单；none/forgotten 不推卡。
/// data 的 key 存在即采用（空串表示已清空/合并后的空值），缺失才回退 args。
enum PersonArtifactProducer {
    private static let allowedActions: Set<String> = [
        "created", "updated", "facts_added", "summary_updated", "merged",
    ]

    static func ref(function: String, args: [String: Any], data: [String: Any]?) -> PersonRef? {
        guard function == "record_person",
              let action = data?["action"] as? String,
              allowedActions.contains(action),
              let id = data?["person_id"] as? String, !id.isEmpty
        else { return nil }
        return PersonRef(
            id: id,
            name: stringField("name", data: data, args: args),
            relation: stringField("relation", data: data, args: args),
            circle: stringField("circle", data: data, args: args),
            action: action
        )
    }

    private static func stringField(_ key: String, data: [String: Any]?, args: [String: Any]) -> String {
        if let raw = data, let value = raw[key] as? String { return value }
        return (args[key] as? String) ?? ""
    }
}
