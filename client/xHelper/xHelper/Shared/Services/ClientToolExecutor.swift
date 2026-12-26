import Foundation

#if os(macOS)
/// 主动任务客户端工具执行核（无 UI）：grant 即授权，不弹确认、不继承聊天信任/shell 授权。
@MainActor
final class ClientToolExecutor {
    static let shared = ClientToolExecutor()

    func executeProactive(
        flatName: String,
        arguments: [String: Any],
        grant: ProactiveGrant,
        owner: String,
        conversationID: String?,
        budgetBytes: Int?,
        timeoutSecs: Double?
    ) async -> LocalToolResult {
        let decision = ProactiveGrantCore.decide(flatName: flatName, arguments: arguments, grant: grant)
        guard decision.allowed else {
            let reason = decision.reason ?? "permission_denied: \(flatName)"
            LogBuffer.shared.info("[Proactive] client tool denied: \(flatName) owner=\(owner)")
            return LocalToolResult(serverResult: nil, serverError: reason, clientAction: nil)
        }
        // 客户端硬安全：fs 敏感路径/未授权目录仍拦截（不借 grant 绕过）
        if flatName.hasPrefix("fs__") {
            if let blocked = LocalToolRegistry.shared.fsBlockedPaths(arguments: arguments) {
                LogBuffer.shared.warning("[Proactive] fs blocked: \(flatName) reason=\(blocked)")
                return LocalToolResult(serverResult: nil, serverError: blocked, clientAction: nil)
            }
        }
        let deadline: TimeInterval? = timeoutSecs.map { max(5, $0 * 0.9) }
        let ctx = ExecuteContext(
            budgetBytes: budgetBytes,
            deadlineSecs: deadline,
            owner: owner,
            conversationId: conversationID)
        do {
            return try await LocalToolRegistry.shared.execute(
                flatName: flatName, arguments: arguments, context: ctx)
        } catch {
            LogBuffer.shared.warning("[Proactive] client tool execute failed: \(flatName) \(error.localizedDescription)")
            return LocalToolResult(serverResult: nil, serverError: error.localizedDescription, clientAction: nil)
        }
    }

    /// 流结束（终态/失败/断线）关闭该主动 run owner 的后台标签（尽力而为）。
    func closeOwnedTabs(owner: String, conversationID: String?) async {
        let ctx = ExecuteContext(budgetBytes: nil, deadlineSecs: 10, owner: owner, conversationId: conversationID)
        do {
            let result = try await LocalToolRegistry.shared.execute(
                flatName: "browser__agent_browser_close", arguments: [:], context: ctx)
            if let err = result.serverError {
                LogBuffer.shared.info("[Proactive] close owned tabs: \(err)")
            }
        } catch {
            LogBuffer.shared.info("[Proactive] close owned tabs skipped: \(error.localizedDescription)")
        }
    }
}
#endif
