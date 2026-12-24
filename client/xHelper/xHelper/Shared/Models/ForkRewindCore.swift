import Foundation
import os

// Fork & Rewind 纯逻辑（与 Web `utils/forkRewind.js` 同一套文案/规则；SwiftPM 单测覆盖）。
enum ForkRewindCore {
    static let forkSuffix = "（分叉）"
    static let maxTitleRunes = 200

    static let labelCopy = "复制内容"
    static let labelDebug = "调试此消息"
    static let labelFork = "从此消息分叉"
    static let labelRewind = "回退到此消息"
    static let rewindConfirmTitle = "回退到此消息？"
    static let rewindConfirmBody = "将隐藏这条消息及之后的内容；当前会话的计划会被清空。此操作无法撤销。"
    static let rewindConfirmOK = "回退"
    static let rewindConfirmCancel = "取消"
    static let toastForkOK = "已分叉到新会话"
    static let toastRewindOK = "已回退到此消息"

    /// 分叉标题：源标题为空用「新对话」；按 unicode scalar（后端 rune 口径）截断再拼后缀。
    static func forkTitle(sourceTitle: String?) -> String {
        let trimmed = (sourceTitle ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let source = trimmed.isEmpty ? "新对话" : trimmed
        let limit = max(0, maxTitleRunes - forkSuffix.unicodeScalars.count)
        return String(source.unicodeScalars.prefix(limit)) + forkSuffix
    }

    /// 临时/本地消息 ID 不可作为边界（纯数字、__streaming__、local_/local-/pending-/temp-/voice-）。
    static func isRealMessageID(_ id: String?) -> Bool {
        guard let raw = id?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else { return false }
        if raw.allSatisfy({ $0.isNumber }) { return false }
        let blockedPrefixes = ["local_", "local-", "pending-", "temp-", "voice-", "__streaming__"]
        return !blockedPrefixes.contains { raw.hasPrefix($0) }
    }

    struct MenuState: Equatable {
        let showFork: Bool
        let showRewind: Bool
        let disabled: Bool
    }

    /// 消息菜单两项的显示/禁用（与 Web `buildMessageMenuItems` 同口径）。
    static func menuState(
        role: String?,
        id: String?,
        isHistory: Bool,
        isEphemeral: Bool,
        isTurnActive: Bool,
        isCompacting: Bool,
        isBusy: Bool
    ) -> MenuState {
        guard role == "user", isHistory, isRealMessageID(id) else {
            return MenuState(showFork: false, showRewind: false, disabled: false)
        }
        let disabled = isTurnActive || isCompacting || isBusy
        return MenuState(showFork: !isEphemeral, showRewind: true, disabled: disabled)
    }

    static func forkPath(_ conversationId: String) -> String {
        "/api/conversations/\(conversationId)/fork"
    }

    static func rewindPath(_ conversationId: String) -> String {
        "/api/conversations/\(conversationId)/rewind"
    }

    static func forkBody(messageId: String, title: String?) -> [String: Any] {
        var body: [String: Any] = ["message_id": messageId]
        if let title, !title.isEmpty { body["title"] = title }
        return body
    }

    static func rewindBody(messageId: String) -> [String: Any] {
        ["message_id": messageId]
    }

    private static let seedLog = Logger(subsystem: "com.xhan.xhanHelper", category: "fork-seed")

    struct RewindHiddenRange: Equatable {
        let ids: [String]
        let since: String?
    }

    /// Rewind（user 目标 exclusive）后需从本地卡片缓存裁剪的范围：目标消息自身及其后全部消息。
    static func rewindHiddenRange(
        messages: [(id: String, createdAt: String)],
        targetMessageID: String
    ) -> RewindHiddenRange {
        guard let targetIdx = messages.firstIndex(where: { $0.id == targetMessageID }) else {
            return RewindHiddenRange(ids: [], since: nil)
        }
        let hidden = messages[targetIdx...]
        return RewindHiddenRange(ids: hidden.map(\.id), since: hidden.first?.createdAt)
    }

    /// Fork 输入框种子：目标 user 消息正文 + 已上传 imageIds（不重新上传，字节由 VM 加载新会话后异步取）。
    /// `imageIdsJSON` 非法/解码失败记日志按空图降级，不丢正文。
    static func draftSeed(text: String, imageIdsJSON: String?) -> ForkDraftSeed {
        let json = imageIdsJSON?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !json.isEmpty else { return ForkDraftSeed(text: text, imageIds: []) }
        guard let data = json.data(using: .utf8) else {
            seedLog.error("fork seed image_ids encode failed, treat as empty")
            return ForkDraftSeed(text: text, imageIds: [])
        }
        do {
            let ids = try JSONDecoder().decode([String].self, from: data)
            var seen = Set<String>()
            var out: [String] = []
            for raw in ids {
                let id = raw.trimmingCharacters(in: .whitespacesAndNewlines)
                guard !id.isEmpty, seen.insert(id).inserted else { continue }
                out.append(id)
            }
            return ForkDraftSeed(text: text, imageIds: out)
        } catch {
            seedLog.error("fork seed image_ids decode failed: \(String(describing: error))")
            return ForkDraftSeed(text: text, imageIds: [])
        }
    }
}

/// Fork 输入框种子（纯逻辑不携带 DraftAttachment；图片字节在 VM 加载新会话后异步获取）。
struct ForkDraftSeed: Equatable {
    let text: String
    let imageIds: [String]
}

/// POST /api/conversations/:id/rewind 响应 data。
struct RewindResponse: Decodable, Equatable {
    let status: String
    let conversationId: String
    let messageId: String

    enum CodingKeys: String, CodingKey {
        case status
        case conversationId = "conversation_id"
        case messageId = "message_id"
    }
}
