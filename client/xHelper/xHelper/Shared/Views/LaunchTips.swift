import Foundation

/// 启动时在新对话空态展示的小贴士：7 条文案、分组、不重复抽取与首启判定。
/// 文案与交互见 `docs/design/onboarding/design.md`。
struct LaunchTip: Identifiable, Equatable {
    enum Group: String, CaseIterable {
        case voice = "语音"
        case interface = "界面"
        case content = "内容"
    }

    let id: Int
    let group: Group
    let icon: String
    let title: String
    let detail: String
    let keys: [String]
}

enum LaunchTips {
    static let all: [LaunchTip] = [
        LaunchTip(
            id: 0, group: .voice, icon: "waveform",
            title: "按住左右 Command 说话",
            detail: "松手发送；关掉窗口也能用。",
            keys: ["⌘", "⌘"]
        ),
        LaunchTip(
            id: 1, group: .voice, icon: "waveform",
            title: "开个新会话说话",
            detail: "说完直接进新会话；只想新开空会话，按 ⌘N。",
            keys: ["⌥", "⌘", "⌘"]
        ),
        LaunchTip(
            id: 2, group: .voice, icon: "keyboard",
            title: "空格也能说话",
            detail: "语音条打开时，按住空格暂存、松手发送；Esc 取消。",
            keys: ["空格"]
        ),
        LaunchTip(
            id: 3, group: .interface, icon: "rectangle.split.2x1",
            title: "放大右栏",
            detail: "最大化 / 还原右栏内容，长网页和文档更好读。",
            keys: ["⇧", "⌘", "M"]
        ),
        LaunchTip(
            id: 4, group: .interface, icon: "pip",
            title: "聊天悬浮球",
            detail: "把聊天收成悬浮球，边看网页边聊。",
            keys: ["⇧", "⌘", "E"]
        ),
        LaunchTip(
            id: 5, group: .content, icon: "book.closed",
            title: "把书拖进书架",
            detail: "EPUB / PDF 拖到书架窗口，自动导入。",
            keys: []
        ),
        LaunchTip(
            id: 6, group: .content, icon: "text.bubble",
            title: "划线让 AI 回复",
            detail: "文档里选中文字划线写批注，点「让 AI 回复」继续追问。",
            keys: []
        ),
    ]

    static var count: Int { all.count }

    static func tip(at index: Int) -> LaunchTip {
        all[normalized(index)]
    }

    /// 轮换序号允许任意整数，落到 0..<count。
    static func normalized(_ index: Int) -> Int {
        let n = all.count
        return ((index % n) + n) % n
    }

    /// 从未出过的条目里随机挑一条；全部出过返回 nil（7 条一次性出完即止，不重置）。
    /// `randomIndex` 接收候选数量、返回下标，抽出来便于单测注入。
    static func pick(shown: Set<Int>, randomIndex: (Int) -> Int) -> LaunchTip? {
        let remaining = all.filter { !shown.contains($0.id) }
        guard !remaining.isEmpty else { return nil }
        let offset = min(max(randomIndex(remaining.count), 0), remaining.count - 1)
        return remaining[offset]
    }

    static func tips(in group: LaunchTip.Group) -> [LaunchTip] {
        all.filter { $0.group == group }
    }

    /// 启动展示只看「开关」和「是否 UI 测试实例」；首次启动只弹引导，不调用。
    static func shouldAutoShow(enabled: Bool, isUITestInstance: Bool) -> Bool {
        enabled && !isUITestInstance
    }
}
