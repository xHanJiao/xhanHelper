import Foundation

/// 用户标签写入授权 key 的纯逻辑（与 SwiftPM 单测共享，生产 app 同源编译）。
///
/// 授权按 (父对话 conversationId, tabId) 缓存：同对话同一用户标签首次确认后，换新 task 不再弹；
/// 换对话 / 换标签 / 重启 App 都需要重新确认。`fallbackOwner#tabId` 只在极端旧 payload 缺
/// conversationId 时兜底；两者都缺返回 nil（调用方按未授权处理，不得放行）。
enum BrowserUserTabGrant {
    static func key(conversationId: String?, tabId: String?, fallbackOwner: String?) -> String? {
        guard let tabId, !tabId.isEmpty else { return nil }
        if let conversationId, !conversationId.isEmpty {
            return "\(conversationId)#\(tabId)"
        }
        if let fallbackOwner, !fallbackOwner.isEmpty {
            return "\(fallbackOwner)#\(tabId)"
        }
        return nil
    }
}
