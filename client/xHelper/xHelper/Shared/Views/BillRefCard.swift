import SwiftUI

/// 聊天里的账单入口卡片：整卡可点，点了打开右栏账单列表。
/// 左插画栏 + 右分类/项目金额，单张 360×180、条内 240×96（见 docs/design/chat-card-bills-memory）。
///
/// `width` / `height` 只在**横向卡片条**里给（多张卡要等宽等高）；都不传＝按单张尺寸。
struct BillRefCard: View {
    let ref: BillRef
    var width: CGFloat? = nil
    var height: CGFloat? = nil
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_bills", width: width, height: height, showsChevron: true) {
                ChatCardText(
                    title: ref.categoryTitle,
                    subtitle: ref.subtitle,
                    compact: width != nil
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

#Preview("条内") {
    BillRefCard(
        ref: BillRef(id: "1", category: "餐饮/堂食", item: "午饭", amount: 28.5),
        width: ArtifactCardMetrics.width,
        height: ArtifactCardMetrics.height,
        onOpen: {}
    )
    .padding(24)
    .background(Color("chatBackground"))
}
