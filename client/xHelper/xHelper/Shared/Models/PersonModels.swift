import Foundation

/// 人物卡简卡（`GET /api/persons` 列表项）。只存展示字段，写入口在聊天 `record_person`。
struct AppPerson: Identifiable, Codable, Equatable {
    let id: String
    let name: String
    let aliases: [String]
    let circle: String
    let relation: String
    let isCore: Bool
    let summary: String
    let factCount: Int
    let lastMentionedAt: String?
    let updatedAt: String

    enum CodingKeys: String, CodingKey {
        case id, name, aliases, circle, relation, summary
        case isCore = "is_core"
        case factCount = "fact_count"
        case lastMentionedAt = "last_mentioned_at"
        case updatedAt = "updated_at"
    }
}

struct AppPersonListResponse: Codable {
    let items: [AppPerson]
    let total: Int
}

struct AppPersonFact: Identifiable, Codable, Equatable {
    let id: String
    let quote: String
    let topic: String
    let saidAt: String
    let sourceType: String
    let eventID: String?

    enum CodingKeys: String, CodingKey {
        case id, quote, topic
        case saidAt = "said_at"
        case sourceType = "source_type"
        case eventID = "event_id"
    }
}

struct AppPersonDetail: Codable, Equatable {
    let id: String
    let name: String
    let aliases: [String]
    let circle: String
    let relation: String
    let isCore: Bool
    let summary: String
    var factTotal: Int
    var facts: [AppPersonFact]
    let lastMentionedAt: String?
    let updatedAt: String

    enum CodingKeys: String, CodingKey {
        case id, name, aliases, circle, relation, summary, facts
        case isCore = "is_core"
        case factTotal = "fact_total"
        case lastMentionedAt = "last_mentioned_at"
        case updatedAt = "updated_at"
    }
}
