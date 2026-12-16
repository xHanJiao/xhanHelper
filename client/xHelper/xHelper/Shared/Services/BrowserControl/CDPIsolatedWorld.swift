import Foundation

/// 管理 CEF 主 frame 的 isolated world：frameId / executionContextId 缓存、导航失效、context 丢失重试一次。
/// 生产 `CefPage.evaluateJS` 直接使用本类；单测注入 fake transport 覆盖生命周期与错误分支。
final class CDPIsolatedWorld {
    private let transport: BrowserCDPTransport
    private let worldName: String
    private var frameId: String?
    private var contextId: Int?

    init(transport: BrowserCDPTransport, worldName: String = "xhan-agent") {
        self.transport = transport
        self.worldName = worldName
    }

    /// 主框架导航后调用：只丢 executionContextId，下次重新建 isolated world。
    func invalidate() {
        contextId = nil
    }

    /// 彻底重置（含 frameId 缓存）。
    func invalidateAll() {
        frameId = nil
        contextId = nil
    }

    /// 在 isolated world 执行 JS 表达式。context 丢失（导航/销毁）时重新建 world 重试一次。
    func evaluate(_ expression: String) async throws -> Any {
        do {
            return try await evaluateOnce(expression)
        } catch let error as BrowserControlError {
            if case .cdpError(let message) = error, Self.isContextLost(message) {
                frameId = nil
                contextId = nil
                return try await evaluateOnce(expression)
            }
            throw error
        }
    }

    private func evaluateOnce(_ expression: String) async throws -> Any {
        let context = try await ensureContextId()
        let result = try await transport.cdpCall(
            method: "Runtime.evaluate",
            params: CDPParams.runtimeEvaluate(expression: expression, contextId: context))
        return try CDPResponseParser.parseEvaluateResult(result)
    }

    private func ensureContextId() async throws -> Int {
        if let contextId { return contextId }
        let frame = try await ensureFrameId()
        let created = try await transport.cdpCall(
            method: "Page.createIsolatedWorld",
            params: CDPParams.createIsolatedWorld(frameId: frame, worldName: worldName))
        guard let raw = created["executionContextId"] else {
            throw BrowserControlError.invalidResult("Page.createIsolatedWorld 缺少 executionContextId")
        }
        guard let context = Self.intValue(raw) else {
            throw BrowserControlError.invalidResult("executionContextId 不是整数")
        }
        contextId = context
        return context
    }

    private func ensureFrameId() async throws -> String {
        if let frameId { return frameId }
        let tree = try await transport.cdpCall(method: "Page.getFrameTree", params: [:])
        guard let frameTree = tree["frameTree"] as? [String: Any],
              let frame = frameTree["frame"] as? [String: Any],
              let id = frame["id"] as? String, !id.isEmpty else {
            throw BrowserControlError.invalidResult("Page.getFrameTree 缺少根 frame id")
        }
        frameId = id
        return id
    }

    private static func intValue(_ raw: Any) -> Int? {
        if let value = raw as? Int { return value }
        if let number = raw as? NSNumber { return number.intValue }
        return nil
    }

    private static func isContextLost(_ message: String) -> Bool {
        let lower = message.lowercased()
        let markers = [
            "cannot find context",
            "cannot find default execution context",
            "execution context was destroyed",
            "cannot find execution context",
            "inspected target navigated",
            "context with specified id",
        ]
        return markers.contains { lower.contains($0) }
    }
}
