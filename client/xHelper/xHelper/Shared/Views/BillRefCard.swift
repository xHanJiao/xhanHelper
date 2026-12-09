import SwiftUI

/// 聊天里的账单入口卡片：整卡可点，点了打开右栏账单列表。
/// 左插画栏 + 右分类/项目金额，固定 240×96（单张也一样，见 docs/design/chat-card-bills-memory）。
struct BillRefCard: View {
    let ref: BillRef
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_bills", showsChevron: true) {
                ChatCardText(
                    title: ref.categoryTitle,
                    subtitle: ref.subtitle
                )
            }
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("chat.bill-card")
        .help("在右侧栏查看账单")
    }
}

#Preview("单张") {
    BillRefCard(ref: BillRef(id: "1", category: "餐饮/堂食", item: "午饭", amount: 28.5), onOpen: {})
        .padding(24)
        .background(Color("chatBackground"))
}
