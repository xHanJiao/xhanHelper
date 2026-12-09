import SwiftUI

/// 聊天里的记忆入口卡片：整卡可点，点了打开右栏记忆面板并弹出该条详情。
/// 左插画栏 + 右 topic/正文，单张 360×180、条内 240×96（见 docs/design/chat-card-bills-memory）。
///
/// `width` / `height` 只在**横向卡片条**里给（多张卡要等宽等高）；都不传＝按单张尺寸。
struct MemoryRefCard: View {
    let ref: MemoryRef
    var width: CGFloat? = nil
    var height: CGFloat? = nil
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_memory", width: width, height: height, showsChevron: true) {
                ChatCardText(
                    title: ref.title,
                    subtitle: ref.content,
                    compact: width != nil
                )
            }
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("chat.memory-card")
        .help("查看这条记忆")
    }
}

#Preview("单张") {
    MemoryRefCard(ref: MemoryRef(id: "1", topic: "旅行", content: "计划十月去杭州，住西湖附近，行程四天。"), onOpen: {})
        .padding(24)
        .background(Color("chatBackground"))
}

#Preview("条内") {
    MemoryRefCard(
        ref: MemoryRef(id: "1", topic: "旅行", content: "计划十月去杭州，住西湖附近，行程四天。"),
        width: ArtifactCardMetrics.width,
        height: ArtifactCardMetrics.height,
        onOpen: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}
