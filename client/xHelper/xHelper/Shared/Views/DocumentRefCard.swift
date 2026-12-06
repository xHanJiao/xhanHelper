import SwiftUI

/// 聊天里的文档入口卡片：整卡可点，点了把右栏切到文档面板并定位。
/// 左插画栏 + 右标题/摘要，单张 360×180、条内 240×120（见 docs/design/chat-card-split）。
///
/// `width` / `height` 只在**横向卡片条**里给（多张卡要等宽等高、条子按固定卡宽算排布）；
/// 都不传＝按单张尺寸。
struct DocumentRefCard: View {
    let ref: DocumentRef
    var width: CGFloat? = nil
    var height: CGFloat? = nil
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_document", width: width, height: height, showsChevron: true) {
                ChatCardText(
                    title: ref.title,
                    subtitle: ref.preview ?? "",
                    compact: width != nil
                )
            }
        }
        .buttonStyle(.plain)
        .help("在右侧栏打开《\(ref.title)》")
    }
}

#Preview("单张") {
    DocumentRefCard(ref: DocumentRef(id: "1", title: "リオグランデ西新宿 · 入住与落地指南", preview: "**10/17 入住（15:00 后）— 10/21 退房，房间 102。** 现场照着做就行。"), onOpen: {})
        .padding(24)
        .background(Color("chatBackground"))
}

#Preview("条内") {
    DocumentRefCard(
        ref: DocumentRef(id: "1", title: "リオグランデ西新宿 · 入住与落地指南", preview: "10/17 入住（15:00 后）— 10/21 退房，房间 102。现场照着做就行。"),
        width: ArtifactCardMetrics.width,
        height: ArtifactCardMetrics.height,
        onOpen: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}
