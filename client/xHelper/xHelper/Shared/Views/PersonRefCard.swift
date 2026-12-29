import SwiftUI

/// 聊天里的人物卡入口：整卡可点，点了打开右栏人物面板并弹出该人详情。
/// 左插画栏 + 右主名/圈层关系，固定 240×96。
struct PersonRefCard: View {
    let ref: PersonRef
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            ChatRefCard(asset: "sidebar_person", showsChevron: true) {
                ChatCardText(
                    title: ref.title,
                    subtitle: ref.subtitle
                )
            }
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("chat.person-card")
        .help("查看人物卡")
    }
}

#Preview("单张") {
    PersonRefCard(
        ref: PersonRef(id: "1", name: "常勇", relation: "弟弟", circle: "家人", action: "created"),
        onOpen: {}
    )
    .padding(24)
    .background(XHColor.chatBackground)
}
