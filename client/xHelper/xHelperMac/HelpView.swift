import SwiftUI

/// 帮助中心：引导只给地图，这里给手册。
/// 内容模型见 `docs/design/onboarding/design.md`：快速上手（三个误解 + 重看引导）、
/// 界面地图（右侧栏每个入口的来源 / 类型 / 能做什么）、快捷键（复用 ShortcutGuideView）。
struct HelpView: View {
    let onReplayCoach: () -> Void

    @Environment(\.dismiss) private var dismiss
    @Environment(\.colorScheme) private var colorScheme
    @State private var topic: HelpTopic = .start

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
        .frame(width: 820, height: 620)
        .background(Color("chatBackground"))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("help.sheet")
    }

    private var header: some View {
        HStack(spacing: 10) {
            Text("帮助")
                .font(.system(size: 20, weight: .semibold))
                .foregroundStyle(Color("assistantText"))

            KeycapView(label: "⌘?")
                .scaleEffect(0.9)

            Text("xhanHelper 使用指南")
                .font(.system(size: 11))
                .foregroundStyle(.tertiary)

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
            ScrollView {
                startContent
                    .padding(22)
            }
        case .map:
            ScrollView {
                mapContent
                    .padding(22)
            }
        case .keys:
            ShortcutGuideView()
        }
    }

    private var startContent: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("快速上手")
                .font(.system(size: 22, weight: .semibold))
                .foregroundStyle(Color("assistantText"))

            Text("三件看不见的事；其余控件可直接操作。")
                .font(.system(size: 12.5))
                .foregroundStyle(.secondary)
                .padding(.top, 5)

            VStack(spacing: 10) {
                ForEach(HelpRule.all) { rule in
                    ruleRow(rule)
                }
            }
            .padding(.top, 18)

            HStack(alignment: .top, spacing: 8) {
                Image(systemName: "info.circle")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(Color("appAccent"))
                Text("例外：图片可直接上传，书架需自行导入；其余内容由对话产生。")
                    .font(.system(size: 11))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background {
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .fill(Color("appAccent").opacity(0.06))
            }
            .padding(.top, 14)

            Button(action: onReplayCoach) {
                HStack(spacing: 5) {
                    Image(systemName: "arrow.counterclockwise")
                        .font(.system(size: 10, weight: .semibold))
                    Text("重看新手引导")
                        .font(.system(size: 11.5, weight: .medium))
                }
                .foregroundStyle(Color("appAccent"))
            }
            .buttonStyle(.plain)
            .padding(.top, 18)
            .accessibilityIdentifier("help.replay")

            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var mapContent: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("界面地图")
                .font(.system(size: 22, weight: .semibold))
                .foregroundStyle(Color("assistantText"))

            Text("右侧栏每个入口的来源、类型与能力。")
                .font(.system(size: 12.5))
                .foregroundStyle(.secondary)
                .padding(.top, 5)

            LazyVGrid(
                columns: [
                    GridItem(.flexible(), spacing: 10),
                    GridItem(.flexible(), spacing: 10),
                ],
                alignment: .leading,
                spacing: 10
            ) {
                ForEach(HelpMapItem.all) { item in
                    mapCard(item)
                }
            }
            .padding(.top, 18)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func ruleRow(_ rule: HelpRule) -> some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: rule.icon)
                .font(.system(size: 12, weight: .semibold))
                .foregroundStyle(Color("appAccent"))
                .frame(width: 26, height: 26)
                .background {
                    RoundedRectangle(cornerRadius: 7, style: .continuous)
                        .fill(Color("appAccent").opacity(0.11))
                }

            VStack(alignment: .leading, spacing: 2) {
                Text(rule.title)
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundStyle(Color("assistantText"))
                Text(rule.detail)
                    .font(.system(size: 11.5))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Spacer(minLength: 0)
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background {
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .fill(Color.white.opacity(isDark ? 0.05 : 0.42))
        }
        .overlay {
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(Color("assistantText").opacity(0.07), lineWidth: 0.5)
        }
    }

    private func mapCard(_ item: HelpMapItem) -> some View {
        HStack(alignment: .top, spacing: 9) {
            Image(systemName: item.icon)
                .font(.system(size: 11, weight: .semibold))
                .foregroundStyle(Color("appAccent"))
                .frame(width: 24, height: 24)
                .background {
                    RoundedRectangle(cornerRadius: 7, style: .continuous)
                        .fill(Color("appAccent").opacity(0.11))
                }

            VStack(alignment: .leading, spacing: 2) {
                Text(item.title)
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundStyle(Color("assistantText"))
                Text(item.detail)
                    .font(.system(size: 10.5))
                    .foregroundStyle(.secondary)
                    .lineSpacing(1.5)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Spacer(minLength: 0)
        }
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background {
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .fill(Color.white.opacity(isDark ? 0.05 : 0.42))
        }
        .overlay {
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(Color("assistantText").opacity(0.07), lineWidth: 0.5)
        }
    }
}

enum HelpTopic: String, CaseIterable, Identifiable {
    case start = "快速上手"
    case map = "界面地图"
    case keys = "快捷键"

    var id: String { rawValue }

    var title: String { rawValue }

    var icon: String {
        switch self {
        case .start: return "sparkles"
        case .map: return "rectangle.split.3x1"
        case .keys: return "command"
        }
    }

    var identifier: String {
        switch self {
        case .start: return "help.tab.start"
        case .map: return "help.tab.map"
        case .keys: return "help.tab.keys"
        }
    }
}

private struct HelpRule: Identifiable {
    let icon: String
    let title: String
    let detail: String

    var id: String { title }

    static let all: [HelpRule] = [
        HelpRule(
            icon: "bubble.left.and.text.bubble.right",
            title: "内容在对话里产生",
            detail: "右侧栏负责查看与整理；创建和修改都在对话里。"
        ),
        HelpRule(
            icon: "globe",
            title: "浏览器是共享的",
            detail: "你与 agent 都能用；agent 可读取、操作网页，沿用你的登录状态。"
        ),
        HelpRule(
            icon: "rectangle.topthird.inset.filled",
            title: "顶栏中部随内容变化",
            detail: "打开网页或文档后，操作出现在顶栏中部；内容换，按钮换。"
        ),
    ]
}

private struct HelpMapItem: Identifiable {
    let icon: String
    let title: String
    let detail: String

    var id: String { title }

    static let all: [HelpMapItem] = [
        HelpMapItem(
            icon: "rectangle.topthird.inset.filled",
            title: "顶栏",
            detail: "左：会话标题，点击切换、＋ 新建（⌘N 新建，⌘⇧↑↓ 切换）。中：当前内容的操作，随内容变化。右：右侧栏入口（⌘1–6），空间不足收进 ⋯。"
        ),
        HelpMapItem(
            icon: "rectangle.split.3x1",
            title: "标签栏",
            detail: "网页、文档与列表都以标签页呈现。⌘T 新建浏览器标签（右栏已有标签时生效）；切换用 ⌃1–8 / ⌃9 与 ⌘⇧[ ]，⌘W 关闭当前标签。"
        ),
        HelpMapItem(
            icon: "house",
            title: "首页",
            detail: "浏览器与常用面板的入口；六张卡与顶栏 ⌘1–6 一一对应。"
        ),
        HelpMapItem(
            icon: "globe",
            title: "浏览器",
            detail: "来源：你打开，agent 也可打开、接管。类型：网页、本地 HTML / PDF。右栏可搜索、下载、收藏、历史；agent 打开的页先收在「Agent 工作区」。"
        ),
        HelpMapItem(
            icon: "yensign.circle",
            title: "账单",
            detail: "来源：对话记账与修改。类型：分类、消费类型、支付方式、记账人。右栏可查看、筛选、金额统计。"
        ),
        HelpMapItem(
            icon: "books.vertical",
            title: "书架",
            detail: "来源：你导入的本地 EPUB。右栏阅读、记录进度、划线批注；agent 没有书籍工具。"
        ),
        HelpMapItem(
            icon: "doc.richtext",
            title: "灵阅",
            detail: "来源：对话生成的 HTML 页面。类型：报告、对比图、可视化、小工具。右栏可重开、下载、分享链接。"
        ),
        HelpMapItem(
            icon: "doc.text",
            title: "文档",
            detail: "来源：对话生成与更新。类型：笔记、报告、方案；标签、划线批注。右栏可阅读、打标签、分享、回收站；没有版本 / 回滚。"
        ),
        HelpMapItem(
            icon: "photo.on.rectangle.angled",
            title: "图片",
            detail: "来源：你上传，或 agent 生成 / 改图。类型：上传图、生成图。右栏可预览、检索、上传、清理。"
        ),
        HelpMapItem(
            icon: "ellipsis.circle",
            title: "更多",
            detail: "右下入口：备忘、记忆、事件、智能体、监控看板、帮助与快捷键。"
        ),
    ]
}

#if DEBUG
#Preview("Help") {
    HelpView(onReplayCoach: {})
}
#endif
