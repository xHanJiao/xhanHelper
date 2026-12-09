import SwiftUI

/// 帮助中心：快速上手（7 步实拍轮播）、更多（右栏「更多」菜单说明）、快捷键、小贴士。
/// 内容模型见 `docs/design/onboarding/design.md`。
struct HelpView: View {
    /// 上限 1180×780；主窗口比它小时按「窗口 − 24」收缩，让实景图仍有足够展示空间。
    let sheetSize: CGSize
    let onReplayCoach: () -> Void

    @Environment(\.dismiss) private var dismiss
    @Environment(\.colorScheme) private var colorScheme
    @ObservedObject private var launchTips = LaunchTipsStore.shared
    @State private var topic: HelpTopic
    @State private var tourPage = 1

    init(
        sheetSize: CGSize = CGSize(width: 1180, height: 780),
        initialTopic: HelpTopic = .start,
        onReplayCoach: @escaping () -> Void
    ) {
        self.sheetSize = sheetSize
        self.onReplayCoach = onReplayCoach
        _topic = State(initialValue: initialTopic)
    }

    private var isDark: Bool { colorScheme == .dark }

    var body: some View {
        VStack(spacing: 0) {
            header
            Divider().opacity(0.6)
            HStack(spacing: 0) {
                rail
                Divider().opacity(0.6)
                content
            }
        }
        .frame(width: sheetSize.width, height: sheetSize.height)
        .background(AppBackdrop())
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("help.sheet")
    }

    private var header: some View {
        HStack(spacing: 10) {
            Text("帮助")
                .font(.system(size: 20, weight: .semibold))
                .foregroundStyle(Color("assistantText"))

            Spacer(minLength: 16)

            Button {
                dismiss()
            } label: {
                Image(systemName: "xmark.circle.fill")
                    .font(.system(size: 17))
                    .foregroundStyle(Color("assistantText").opacity(0.28))
            }
            .buttonStyle(.plain)
            .help("关闭帮助")
            .accessibilityIdentifier("help.close")
        }
        .padding(.horizontal, 20)
        .frame(height: 54)
    }

    private var rail: some View {
        VStack(alignment: .leading, spacing: 2) {
            ForEach(HelpTopic.allCases) { item in
                Button {
                    topic = item
                } label: {
                    railItem(item)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier(item.identifier)
            }

            Spacer(minLength: 0)

            HStack(spacing: 6) {
                Image(systemName: "lightbulb")
                    .font(.system(size: 11))
                Text("帮助内容随版本更新")
                    .font(.system(size: 10.5))
            }
            .foregroundStyle(.tertiary)
            .padding(.horizontal, 10)
            .padding(.bottom, 14)
        }
        .padding(.top, 12)
        .padding(.horizontal, 8)
        .frame(width: 166)
        .frame(maxHeight: .infinity, alignment: .top)
        .background(Color("assistantText").opacity(0.025))
    }

    private func railItem(_ item: HelpTopic) -> some View {
        let selected = item == topic
        return HStack(spacing: 9) {
            Image(systemName: item.icon)
                .font(.system(size: 12, weight: .medium))
                .frame(width: 20)
            Text(item.title)
                .font(.system(size: 12.5, weight: selected ? .semibold : .regular))
            Spacer(minLength: 0)
        }
        .foregroundStyle(selected ? Color("appAccent") : Color("assistantText").opacity(0.74))
        .padding(.horizontal, 10)
        .frame(height: 34)
        .background {
            RoundedRectangle(cornerRadius: 8, style: .continuous)
                .fill(selected ? Color("appAccent").opacity(0.11) : .clear)
        }
        .contentShape(Rectangle())
    }

    @ViewBuilder
    private var content: some View {
        switch topic {
        case .start:
            ScrollView(showsIndicators: false) {
                startContent
                    .padding(22)
            }
        case .more:
            ScrollView(showsIndicators: false) {
                moreContent
                    .padding(22)
            }
        case .keys:
            ShortcutGuideView()
        case .tips:
            ScrollView(showsIndicators: false) {
                tipsContent
                    .padding(22)
            }
        }
    }

    // MARK: - 快速上手

    private var startContent: some View {
        VStack(alignment: .leading, spacing: 0) {
            QuickTourView(
                mode: .help,
                page: $tourPage,
                shotHeight: max(360, sheetSize.height - 192)
            )

            Button(action: onReplayCoach) {
                HStack(spacing: 5) {
                    Image(systemName: "arrow.counterclockwise")
                        .font(.system(size: 10, weight: .semibold))
                    Text("重看新手引导")
                        .font(.system(size: 11.5, weight: .medium))
                }
                .foregroundStyle(Color("appAccent"))
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .padding(.top, 14)
            .frame(maxWidth: .infinity, alignment: .trailing)
            .accessibilityIdentifier("help.replay")

            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    // MARK: - 小贴士

    private var tipsContent: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("小贴士")
                .font(.system(size: 22, weight: .semibold))
                .tracking(-0.3)
                .foregroundStyle(Color("assistantText"))

            Text("每次启动在新对话的空白页展示一条，轮换进行。")
                .font(.system(size: 11.5))
                .foregroundStyle(Color("assistantText").opacity(0.60))
                .padding(.top, 5)

            tipsSwitchCard
                .padding(.top, 18)

            ForEach(Array(LaunchTip.Group.allCases.enumerated()), id: \.offset) { index, group in
                tipsGroupCard(group, number: "0\(index + 1)")
                    .padding(.top, 12)
            }

            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var tipsSwitchCard: some View {
        HStack(spacing: 12) {
            RoundedRectangle(cornerRadius: 9, style: .continuous)
                .fill(Color("appAccent").opacity(0.12))
                .frame(width: 30, height: 30)
                .overlay {
                    Image(systemName: "lightbulb")
                        .font(.system(size: 13, weight: .medium))
                        .foregroundStyle(Color("appAccent"))
                }

            VStack(alignment: .leading, spacing: 3) {
                Text("启动时显示小贴士")
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(Color("assistantText"))
                Text("下次启动时，在新对话的空白页展示一条。")
                    .font(.system(size: 10.5))
                    .foregroundStyle(Color("assistantText").opacity(0.60))
            }

            Spacer(minLength: 12)

            Toggle("", isOn: $launchTips.isEnabled)
                .labelsHidden()
                .toggleStyle(.switch)
                .controlSize(.small)
                .tint(Color("appAccent"))
                .accessibilityIdentifier("help.tips.toggle")
        }
        .padding(14)
        .background { moreCardFill }
        .overlay { moreCardStroke }
    }

    private func tipsGroupCard(_ group: LaunchTip.Group, number: String) -> some View {
        let items = LaunchTips.tips(in: group)
        return VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline, spacing: 7) {
                Text(number)
                    .font(.system(size: 10, weight: .semibold))
                    .tracking(0.8)
                    .foregroundStyle(Color("appAccent"))
                Text(group.rawValue)
                    .font(.system(size: 16, weight: .semibold))
                    .foregroundStyle(Color("assistantText"))
                Spacer(minLength: 0)
            }

            Rectangle()
                .fill(Color("assistantText").opacity(0.10))
                .frame(height: 0.5)
                .padding(.top, 10)

            if group == .content {
                // 内容两条没有键帽：并排两列，别在右侧留一大片空白。
                HStack(alignment: .top, spacing: 0) {
                    ForEach(Array(items.enumerated()), id: \.element.id) { index, tip in
                        tipsContentCell(tip)
                        if index < items.count - 1 {
                            Divider().opacity(0.6)
                        }
                    }
                }
                .padding(.top, 4)
            } else {
                ForEach(Array(items.enumerated()), id: \.element.id) { index, tip in
                    tipsRow(tip)
                    if index < items.count - 1 {
                        Rectangle()
                            .fill(Color("assistantText").opacity(0.10))
                            .frame(height: 0.5)
                            .padding(.leading, 29)
                    }
                }
                .padding(.top, 4)
            }

            Spacer(minLength: 8)
        }
        .padding(14)
        .background { moreCardFill }
        .overlay { moreCardStroke }
    }

    private func tipsRow(_ tip: LaunchTip) -> some View {
        HStack(spacing: 11) {
            Image(systemName: tip.icon)
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(Color("appAccent"))
                .frame(width: 18)

            VStack(alignment: .leading, spacing: 3) {
                Text(tip.title)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(Color("assistantText"))
                Text(tip.detail)
                    .font(.system(size: 10.5))
                    .foregroundStyle(Color("assistantText").opacity(0.60))
                    .lineSpacing(1.5)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Spacer(minLength: 16)

            if !tip.keys.isEmpty {
                HStack(spacing: 4) {
                    ForEach(tip.keys, id: \.self) { key in
                        KeycapView(label: key)
                    }
                }
            }
        }
        .padding(.vertical, 7)
    }

    private func tipsContentCell(_ tip: LaunchTip) -> some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: tip.icon)
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(Color("appAccent"))
                .frame(width: 18)

            VStack(alignment: .leading, spacing: 3) {
                Text(tip.title)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(Color("assistantText"))
                Text(tip.detail)
                    .font(.system(size: 10.5))
                    .foregroundStyle(Color("assistantText").opacity(0.60))
                    .lineSpacing(1.5)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 8)
        .padding(.vertical, 8)
    }

    // MARK: - 更多

    private var moreContent: some View {
        let sections = MoreSection.all
        return VStack(alignment: .leading, spacing: 0) {
            Text("更多")
                .font(.system(size: 22, weight: .semibold))
                .tracking(-0.3)
                .foregroundStyle(Color("assistantText"))

            VStack(spacing: 12) {
                // 01 内容：全宽，3 项横排。
                moreWideCard(sections[0])

                // 02 查看 / 03 工具：并排。
                HStack(alignment: .top, spacing: 12) {
                    moreColumnCard(sections[1])
                    moreColumnCard(sections[2])
                }

                entryHintCard
            }
            .padding(.top, 18)
            .accessibilityIdentifier("help.more")

            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func moreWideCard(_ section: MoreSection) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            moreSectionHeader(section)
            HStack(alignment: .top, spacing: 20) {
                ForEach(section.items) { item in
                    moreItemColumn(item)
                }
            }
            .padding(.top, 14)
        }
        .padding(16)
        .background { moreCardFill }
        .overlay { moreCardStroke }
    }

    private func moreColumnCard(_ section: MoreSection) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            moreSectionHeader(section)
            ForEach(Array(section.items.enumerated()), id: \.element.id) { index, item in
                moreRow(item)
                if index < section.items.count - 1 {
                    Rectangle()
                        .fill(Color("assistantText").opacity(0.10))
                        .frame(height: 0.5)
                }
            }
        }
        .padding(16)
        .background { moreCardFill }
        .overlay { moreCardStroke }
        .frame(maxWidth: .infinity, alignment: .topLeading)
    }

    private func moreSectionHeader(_ section: MoreSection) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline, spacing: 7) {
                Text(section.number)
                    .font(.system(size: 10, weight: .semibold))
                    .tracking(0.8)
                    .foregroundStyle(Color("appAccent"))
                Text(section.title)
                    .font(.system(size: 16, weight: .semibold))
                    .foregroundStyle(Color("assistantText"))
            }
            .frame(maxWidth: .infinity, alignment: .leading)

            Rectangle()
                .fill(Color("assistantText").opacity(0.10))
                .frame(height: 0.5)
                .padding(.top, 10)
        }
    }

    /// 全宽卡里的一列：图标 + 名称一行，说明在下方。
    private func moreItemColumn(_ item: MoreItem) -> some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack(spacing: 7) {
                Image(systemName: item.icon)
                    .font(.system(size: 11))
                    .foregroundStyle(Color("appAccent"))
                    .frame(width: 16)
                Text(item.name)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(Color("assistantText"))
            }
            Text(item.detail)
                .font(.system(size: 10.5))
                .foregroundStyle(Color("assistantText").opacity(0.60))
                .lineSpacing(2)
                .fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .topLeading)
    }

    /// 「更多」菜单入口提示（右栏首页右下角 ⋯）。
    private var entryHintCard: some View {
        HStack(spacing: 10) {
            Image(systemName: "ellipsis.circle")
                .font(.system(size: 15, weight: .semibold))
                .foregroundStyle(Color("appAccent"))

            Text("这些入口都收在右栏首页右下角的「⋯」菜单里。")
                .font(.system(size: 11.5))
                .foregroundStyle(Color("assistantText").opacity(0.64))

            Spacer(minLength: 0)
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 13)
        .background { moreCardFill }
        .overlay { moreCardStroke }
    }

    private var moreCardFill: some View {
        RoundedRectangle(cornerRadius: 12, style: .continuous)
            .fill(Color.white.opacity(isDark ? 0.05 : 0.42))
    }

    private var moreCardStroke: some View {
        RoundedRectangle(cornerRadius: 12, style: .continuous)
            .strokeBorder(Color("assistantText").opacity(0.08), lineWidth: 0.5)
    }

    private func moreRow(_ item: MoreItem) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 7) {
            Image(systemName: item.icon)
                .font(.system(size: 11))
                .foregroundStyle(Color("appAccent"))
                .frame(width: 16)

            VStack(alignment: .leading, spacing: 3) {
                Text(item.name)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(Color("assistantText"))
                Text(item.detail)
                    .font(.system(size: 10.5))
                    .foregroundStyle(Color("assistantText").opacity(0.60))
                    .lineSpacing(2)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Spacer(minLength: 0)
        }
        .padding(.vertical, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

enum HelpTopic: String, CaseIterable, Identifiable {
    case start = "快速上手"
    case more = "更多"
    case keys = "快捷键"
    case tips = "小贴士"

    var id: String { rawValue }

    var title: String { rawValue }

    var icon: String {
        switch self {
        case .start: return "sparkles"
        case .more: return "square.grid.2x2"
        case .keys: return "command"
        case .tips: return "lightbulb"
        }
    }

    var identifier: String {
        switch self {
        case .start: return "help.tab.start"
        case .more: return "help.tab.more"
        case .keys: return "help.tab.keys"
        case .tips: return "help.tab.tips"
        }
    }
}

private struct MoreSection: Identifiable {
    let number: String
    let title: String
    let items: [MoreItem]

    var id: String { title }

    static let all: [MoreSection] = [
        MoreSection(
            number: "01",
            title: "内容",
            items: [
                MoreItem(
                    icon: "brain",
                    name: "记忆",
                    detail: "agent 记住的长期事实、偏好与决定。"
                ),
                MoreItem(
                    icon: "list.bullet.rectangle",
                    name: "事件",
                    detail: "把相关记忆归到一起的事件线；agent 通过它了解一件事的来龙去脉。"
                ),
                MoreItem(
                    icon: "sparkles",
                    name: "智能体",
                    detail: "把一类工作沉淀成智能体；以后同类任务在输入栏绑定它，不用再重新描述。"
                ),
            ]
        ),
        MoreSection(
            number: "02",
            title: "查看",
            items: [
                MoreItem(
                    icon: "checkmark.circle",
                    name: "备忘",
                    detail: "待办提醒，按到期时间排序。"
                ),
                MoreItem(
                    icon: "archivebox",
                    name: "已归档会话",
                    detail: "归档过的会话；可恢复到最近会话。"
                ),
            ]
        ),
        MoreSection(
            number: "03",
            title: "工具",
            items: [
                MoreItem(
                    icon: "person.crop.circle",
                    name: "我的画像",
                    detail: "agent 在聊天过程中形成的用户画像；可以在这里查看和修正。"
                ),
                MoreItem(
                    icon: "command",
                    name: "快捷键",
                    detail: "打开快捷键表；同帮助里的快捷键。"
                ),
            ]
        ),
    ]
}

private struct MoreItem: Identifiable {
    let icon: String
    let name: String
    let detail: String

    var id: String { name }
}

#if DEBUG
#Preview("Help") {
    HelpView(onReplayCoach: {})
}
#endif
