import Foundation

/// 输入框发送历史的本地存储 + ↑/↓ 召回状态机（纯逻辑，无 UI）。
///
/// 只存文字：跨会话、重启保留，与 opencode 的 prompt history 同思路。
/// 存储放 UserDefaults 而不是文件：单条上限 50，总量天然很小；读写都在主线程。
/// 纯逻辑、不依赖 AppKit，便于 `swift test` 覆盖（Tests/PromptHistoryCoreTests）。
enum PromptHistoryStore {
    static let defaultsKey = "xhan_prompt_history"
    static let maxEntries = 50

    static func load(defaults: UserDefaults = .standard) -> [String] {
        defaults.stringArray(forKey: defaultsKey) ?? []
    }

    /// 新条目放最前；相同内容只保留一份（移到最前）；空串跳过。
    static func record(_ text: String, defaults: UserDefaults = .standard) {
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        var entries = load(defaults: defaults)
        if entries.first == text {
            return
        }
        entries.removeAll { $0 == text }
        entries.insert(text, at: 0)
        if entries.count > maxEntries {
            entries.removeLast(entries.count - maxEntries)
        }
        defaults.set(entries, forKey: defaultsKey)
    }
}

/// ↑/↓ 召回状态：`index == nil` 未在浏览；0 = 最新一条。
struct PromptHistoryNavigator {
    private(set) var index: Int?
    private var savedDraft = ""
    private var entries: [String] = []

    var isBrowsing: Bool { index != nil }

    /// 开始浏览。草稿为空或光标在全文开头才接管；返回要填入的文字。
    mutating func begin(draft: String, atDocumentStart: Bool,
                        load: () -> [String]) -> String? {
        guard draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || atDocumentStart else {
            return nil
        }
        let loaded = load()
        guard !loaded.isEmpty else { return nil }
        entries = loaded
        savedDraft = draft
        index = 0
        return entries[0]
    }

    /// 往旧走；到头返回 nil（调用方仍应吞掉按键，不让光标乱跑）。
    mutating func older() -> String? {
        guard let current = index else { return nil }
        let next = current + 1
        guard next < entries.count else { return nil }
        index = next
        return entries[next]
    }

    /// 往新走；越过最新一条时回到进入前的草稿。
    mutating func newer() -> String? {
        guard let current = index else { return nil }
        if current == 0 {
            index = nil
            return savedDraft
        }
        index = current - 1
        return entries[current - 1]
    }

    mutating func reset() {
        index = nil
        savedDraft = ""
        entries = []
    }
}
