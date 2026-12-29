import SwiftUI

/// 人物详情内容（纯展示叶子视图，无 VM/网络）：详情弹层和快照脚本共用。
struct PersonDetailContent: View {
    let detail: AppPersonDetail
    let isLoadingMoreFacts: Bool
    let factsMoreError: String?
    let onLoadMoreFacts: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            HStack(spacing: 8) {
                Text(detail.name)
                    .font(.system(size: FontSizeManager.shared.scaledSize * 1.65, weight: .semibold))
                if detail.isCore {
                    badge("核心", color: XHColor.appAccent)
                }
                if !detail.circle.isEmpty {
                    badge(detail.circle, color: XHColor.appAccent)
                }
                if !detail.relation.isEmpty {
                    badge(detail.relation, color: XHColor.accentSecondary)
                }
            }

            if !detail.aliases.isEmpty {
                Text("别名：" + detail.aliases.joined(separator: "、"))
                    .font(.system(size: FontSizeManager.shared.scaledSize * 0.94))
                    .foregroundColor(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if !detail.summary.isEmpty {
                Text(detail.summary)
                    .font(.system(size: FontSizeManager.shared.scaledSize * 1.12))
                    .foregroundColor(.primary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Divider()

            Text("事实 (\(detail.factTotal))")
                .font(.system(size: FontSizeManager.shared.scaledSize * 0.94, weight: .semibold))
                .foregroundColor(.secondary)

            if detail.facts.isEmpty {
                Text("还没有人物事实")
                    .font(.system(size: FontSizeManager.shared.scaledSize * 0.94))
                    .foregroundColor(.secondary)
            } else {
                ForEach(detail.facts) { fact in
                    factRow(fact)
                }
            }

            if detail.factTotal > detail.facts.count {
                if isLoadingMoreFacts {
                    ProgressView()
                        .controlSize(.small)
                } else {
                    if let error = factsMoreError {
                        Text("加载更多失败：\(error)")
                            .font(.system(size: FontSizeManager.shared.scaledSize * 0.82))
                            .foregroundColor(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    Button(factsMoreError == nil ? "加载更多事实" : "重试") {
                        onLoadMoreFacts()
                    }
                }
            }
        }
    }

    private func badge(_ text: String, color: Color) -> some View {
        Text(text)
            .font(.system(size: FontSizeManager.shared.scaledSize * 0.76))
            .foregroundColor(color)
            .padding(.horizontal, 8)
            .padding(.vertical, 2)
            .background(color.opacity(0.12))
            .clipShape(Capsule())
    }

    private func factRow(_ fact: AppPersonFact) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 8) {
                if !fact.topic.isEmpty {
                    Text(fact.topic)
                        .font(.system(size: FontSizeManager.shared.scaledSize * 0.76))
                        .foregroundColor(XHColor.appAccent)
                        .padding(.horizontal, 8)
                        .padding(.vertical, 2)
                        .background(XHColor.appAccent.opacity(0.10))
                        .clipShape(Capsule())
                }
                Spacer()
                Text(personShortDate(fact.saidAt))
                    .font(.system(size: FontSizeManager.shared.scaledSize * 0.76))
                    .foregroundColor(.secondary)
            }
            Text(fact.quote)
                .font(.system(size: FontSizeManager.shared.scaledSize * 0.94))
                .foregroundColor(.primary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.vertical, 2)
    }
}
