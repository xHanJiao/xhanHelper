import SwiftUI

/// 聊天里的 HTML 产物入口卡片：整卡可点，点了在右栏打开。
/// 观感与 `DocumentRefCard` 一致：左插画栏 + 右标题/摘要，固定 240×96（单张也一样）。
///
/// 数据来自消息的 `artifacts` 字段（服务端下发）；正文不进消息，点开时才按 id 拉
/// （见 docs/design/html-artifact §4.1）。
struct HTMLArtifactCard: View {
    let title: String
    let summary: String
    var titleIdentifier: String? = nil
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_artifact", showsChevron: true) {
                ChatCardText(
                    title: title.isEmpty ? "页面" : title,
                    subtitle: summary,
                    titleIdentifier: titleIdentifier
                )
            }
        }
        .buttonStyle(.plain)
        .help("在右侧栏打开《\(title)》")
    }
}

#Preview("单张") {
    HTMLArtifactCard(title: "三方案对比", summary: "按成本、维护性、迁移难度横向对比，结论偏 B。", onOpen: {})
        .padding(24)
        .background(Color("chatBackground"))
}
