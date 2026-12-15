import SwiftUI

/// 聊天里的文档入口卡片：整卡可点，点了把右栏切到文档面板并定位。
/// 左插画栏 + 右标题/摘要，固定 240×96（单张也一样，见 docs/design/chat-card-split）。
struct DocumentRefCard: View {
    let ref: DocumentRef
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_document", showsChevron: true) {
                ChatCardText(
                    title: ref.title,
                    subtitle: ref.preview ?? "",
                    titleIdentifier: "chat.doc-card.\(ref.id)"
                )
            }
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("chat.document-card.\(ref.id)")
        .help("在右侧栏打开《\(ref.title)》")
    }
}

#Preview("单张") {
    DocumentRefCard(ref: DocumentRef(id: "1", title: "リオグランデ西新宿 · 入住与落地指南", preview: "**10/17 入住（15:00 后）— 10/21 退房，房间 102。** 现场照着做就行。"), onOpen: {})
        .padding(24)
        .background(Color("chatBackground"))
}
