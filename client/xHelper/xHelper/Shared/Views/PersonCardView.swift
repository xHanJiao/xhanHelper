import SwiftUI

private let personISOFractionalFormatter: ISO8601DateFormatter = {
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    return f
}()
private let personISOPlainFormatter = ISO8601DateFormatter()
private let personShortDateFormatter: DateFormatter = {
    let f = DateFormatter()
    f.dateFormat = "MM-dd"
    return f
}()

/// ISO 时间 → MM-dd（解析失败原样返回）。
func personShortDate(_ iso: String) -> String {
    guard let date = personISOFractionalFormatter.date(from: iso)
            ?? personISOPlainFormatter.date(from: iso) else {
        return iso
    }
    return personShortDateFormatter.string(from: date)
}

/// 人物简卡（纯展示叶子视图，无 VM/网络）：列表和快照脚本共用。
struct PersonCardView: View {
    let person: AppPerson
    var onTap: (() -> Void)? = nil

    var body: some View {
        CardView(config: config)
    }

    private var config: CardConfig {
        var tags: [TagBadge] = []
        if !person.circle.isEmpty {
            tags.append(TagBadge(text: person.circle, color: XHColor.appAccent))
        }
        if !person.relation.isEmpty {
            tags.append(TagBadge(text: person.relation, color: XHColor.accentSecondary))
        }
        if tags.isEmpty {
            let aliases = person.aliases.filter { !$0.isEmpty }.prefix(2)
            if !aliases.isEmpty {
                tags.append(TagBadge(text: "别名：" + aliases.joined(separator: "、"), color: XHColor.appAccent))
            }
        }
        let footer: String
        if let mentioned = person.lastMentionedAt {
            footer = "\(person.factCount) 条事实 · 最近提及 \(personShortDate(mentioned))"
        } else {
            footer = "\(person.factCount) 条事实 · 更新于 \(personShortDate(person.updatedAt))"
        }
        return CardConfig(
            title: person.name,
            subtitle: person.summary.isEmpty ? nil : person.summary,
            headerBadge: person.isCore ? TagBadge(text: "核心", color: XHColor.appAccent) : nil,
            tags: tags,
            footerText: footer,
            style: .event,
            onTap: onTap
        )
    }
}
