import Foundation

/// 服务端下发的小贴士目录。结构见 `docs/design/tips-remote/design.md`。
struct LaunchTipGroup: Identifiable, Equatable, Codable {
    let id: String
    let title: String
}

struct LaunchTip: Identifiable, Equatable, Codable {
    /// 稳定 slug（如 `voice.both-command`）。落「已展示」集合，永不复用。
    let id: String
    let group: String
    let icon: String
    let title: String
    let detail: String
    /// 键帽显示 token（`["⇧","⌘","M"]`），客户端不解析；空 = 无键帽。
    let keys: [String]
}

struct TipsCatalog: Equatable, Codable {
    let version: Int
    let groups: [LaunchTipGroup]
    let tips: [LaunchTip]

    /// 服务端内容一律先过一遍：坏目录宁可不用，也不画出半截列表。
    var isValid: Bool {
        guard version > 0, !groups.isEmpty, !tips.isEmpty else { return false }
        guard Set(groups.map(\.id)).count == groups.count,
              Set(tips.map(\.id)).count == tips.count else { return false }
        let groupIDs = Set(groups.map(\.id))
        return groups.allSatisfy { !$0.id.isEmpty && !$0.title.isEmpty }
            && tips.allSatisfy {
                groupIDs.contains($0.group)
                    && !$0.id.isEmpty && !$0.title.isEmpty && !$0.detail.isEmpty && !$0.icon.isEmpty
            }
    }
}

extension TipsCatalog {
    /// 离线兜底：首次启动还没拉到服务端目录时用，不要求跟服务端同步。
    static let bundled = TipsCatalog(
        version: 1,
        groups: [
            LaunchTipGroup(id: "voice", title: "语音"),
            LaunchTipGroup(id: "interface", title: "界面"),
            LaunchTipGroup(id: "content", title: "内容"),
        ],
        tips: [
            LaunchTip(
                id: "voice.both-command", group: "voice", icon: "waveform",
                title: "按住左右 Command 说话",
                detail: "松手发送；关掉窗口也能用。",
                keys: ["⌘", "⌘"]
            ),
            LaunchTip(
                id: "voice.new-chat", group: "voice", icon: "waveform",
                title: "开个新会话说话",
                detail: "说完直接进新会话；只想新开空会话，按 ⌘N。",
                keys: ["⌥", "⌘", "⌘"]
            ),
            LaunchTip(
                id: "voice.space-hold", group: "voice", icon: "keyboard",
                title: "空格也能说话",
                detail: "语音条打开时，按住空格暂存、松手发送；Esc 取消。",
                keys: ["空格"]
            ),
            LaunchTip(
                id: "interface.expand-sidebar", group: "interface", icon: "rectangle.split.2x1",
                title: "放大右栏",
                detail: "最大化 / 还原右栏内容，长网页和文档更好读。",
                keys: ["⇧", "⌘", "M"]
            ),
            LaunchTip(
                id: "interface.chat-pip", group: "interface", icon: "pip",
                title: "聊天悬浮球",
                detail: "把聊天收成悬浮球，边看网页边聊。",
                keys: ["⇧", "⌘", "E"]
            ),
            LaunchTip(
                id: "content.drag-book", group: "content", icon: "book.closed",
                title: "把书拖进书架",
                detail: "EPUB / PDF 拖到书架窗口，自动导入。",
                keys: []
            ),
            LaunchTip(
                id: "content.annotate-reply", group: "content", icon: "text.bubble",
                title: "划线让 AI 回复",
                detail: "文档里选中文字划线写批注，点「让 AI 回复」继续追问。",
                keys: []
            ),
        ]
    )
}

/// 目录上的纯函数：定位 / 随机抽未展示 / 分组过滤。
enum LaunchTips {
    /// 轮换序号允许任意整数，落到 0..<count。
    static func normalized(_ index: Int, count: Int) -> Int {
        guard count > 0 else { return 0 }
        return ((index % count) + count) % count
    }

    static func tip(at index: Int, in catalog: TipsCatalog) -> LaunchTip? {
        guard !catalog.tips.isEmpty else { return nil }
        return catalog.tips[normalized(index, count: catalog.tips.count)]
    }

    /// 从未出过的条目里随机挑一条；全部出过返回 nil（一次性出完即止，不重置）。
    /// `randomIndex` 接收候选数量、返回下标，抽出来便于单测注入。
    static func pick(from catalog: TipsCatalog, shown: Set<String>, randomIndex: (Int) -> Int) -> LaunchTip? {
        let remaining = catalog.tips.filter { !shown.contains($0.id) }
        guard !remaining.isEmpty else { return nil }
        let offset = min(max(randomIndex(remaining.count), 0), remaining.count - 1)
        return remaining[offset]
    }

    static func tips(in groupID: String, catalog: TipsCatalog) -> [LaunchTip] {
        catalog.tips.filter { $0.group == groupID }
    }

    /// 启动展示只看「开关」和「是否 UI 测试实例」；首次启动只弹引导，不调用。
    static func shouldAutoShow(enabled: Bool, isUITestInstance: Bool) -> Bool {
        enabled && !isUITestInstance
    }
}
