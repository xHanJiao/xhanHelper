import SwiftUI

/// 聊天里的记忆入口卡片：整卡可点，点了打开右栏记忆面板并弹出该条详情。
/// 左插画栏 + 右 topic/正文，固定 240×96（单张也一样，见 docs/design/chat-card-bills-memory）。
struct MemoryRefCard: View {
    let ref: MemoryRef
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_memory", showsChevron: true) {
                ChatCardText(
                    title: ref.title,
                    subtitle: ref.content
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
