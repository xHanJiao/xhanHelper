#if os(macOS)
@preconcurrency import Foundation

// JSON-RPC 2.0 编解码。
// 设计决策（见 docs/design/mac-apps/client-side-mcp.md §1.2）：
// payload（params/result/inputSchema）是任意嵌套 JSON，统一用 JSONSerialization 透传，
// 不引入 AnyCodable。注意不能用 Codable + Data 字段——JSONEncoder 会把 Data 编成 base64。

nonisolated enum JSONRPC {
    // 构造一行 newline-delimited 请求
    nonisolated static func requestData(id: Int64, method: String, params: [String: Any]? = nil) throws -> Data {
        var obj: [String: Any] = ["jsonrpc": "2.0", "id": id, "method": method]
        if let p = params { obj["params"] = p }
        var data = try JSONSerialization.data(withJSONObject: obj)
        data.append(0x0A)
        return data
    }

    // 构造一行通知（无 id，不需要响应）
    nonisolated static func notificationData(method: String, params: [String: Any]? = nil) throws -> Data {
        var obj: [String: Any] = ["jsonrpc": "2.0", "method": method]
        if let p = params { obj["params"] = p }
        var data = try JSONSerialization.data(withJSONObject: obj)
        data.append(0x0A)
        return data
    }
}

// JSON-RPC 2.0 响应（解析自 stdout 的一行）
nonisolated struct JSONRPCResponse: @unchecked Sendable {
    let id: Int64?
    nonisolated(unsafe) let result: [String: Any]?
    let errorCode: Int?
    let errorMessage: String?

    nonisolated var isError: Bool { errorCode != nil || errorMessage != nil }

    // 解析一行；非响应消息（服务端通知/请求）返回 nil
    nonisolated static func parse(_ line: Data) -> JSONRPCResponse? {
        guard let obj = (try? JSONSerialization.jsonObject(with: line)) as? [String: Any] else {
            return nil
        }
        return parse(object: obj)
    }

    nonisolated static func parse(object obj: [String: Any]) -> JSONRPCResponse? {
        let id = (obj["id"] as? NSNumber)?.int64Value
        let result = obj["result"] as? [String: Any]
        let error = obj["error"] as? [String: Any]
        if id == nil && result == nil && error == nil {
            return nil // 通知类消息，忽略
        }
        return JSONRPCResponse(
            id: id,
            result: result,
            errorCode: (error?["code"] as? NSNumber)?.intValue,
            errorMessage: error?["message"] as? String
        )
    }
}

// MCP tools/list 返回的工具定义
nonisolated struct MCPToolDef: @unchecked Sendable {
    let name: String
    let description: String
    nonisolated(unsafe) let inputSchema: [String: Any]?

    // 从 tools/list 的 result 中解析
    nonisolated static func parseList(from result: [String: Any]?) -> [MCPToolDef] {
        guard let tools = result?["tools"] as? [[String: Any]] else { return [] }
        return tools.compactMap { t in
            guard let name = t["name"] as? String, !name.isEmpty else { return nil }
            return MCPToolDef(
                name: name,
                description: t["description"] as? String ?? "",
                inputSchema: t["inputSchema"] as? [String: Any]
            )
        }
    }
}

// MCP 协议错误（kind 用于 manager 映射业务错误码）
nonisolated struct MCPError: LocalizedError {
    enum Kind: Equatable, Sendable {
        case generic
        case timeout
        case removed
        case configurationChanged
        case disabled
        case cooldown
        case exited
        case notRunning
    }

    let message: String
    let kind: Kind

    init(message: String, kind: Kind = .generic) {
        self.message = message
        self.kind = kind
    }

    nonisolated var errorDescription: String? { message }
}

// MCP 模块日志转发（默认 stderr/no-op；App 启动注入写 LogBuffer，SwiftPM 测试注入捕获）。
// 严禁写 env/密钥值。
nonisolated enum MCPLog {
    typealias Sink = @Sendable (_ message: String, _ isError: Bool) -> Void

    private nonisolated(unsafe) static var sink: Sink?
    private static let lock = NSLock()

    nonisolated static func setSink(_ newSink: Sink?) {
        lock.withLock { sink = newSink }
    }

    nonisolated static func info(_ msg: String) {
        emit(msg, isError: false)
    }

    nonisolated static func error(_ msg: String) {
        emit(msg, isError: true)
    }

    private nonisolated static func emit(_ msg: String, isError: Bool) {
        let current = lock.withLock { sink }
        if let current {
            current(msg, isError)
        } else if isError {
            FileHandle.standardError.write(Data((msg + "\n").utf8))
        }
    }
}
#endif
