#if os(macOS)
import Foundation

/// MCP 元工具网关（namespace `mcp`）：固定 4 元工具 + `result_read_more`。
/// 只做 `LocalToolProvider` 适配与参数形状校验；业务逻辑在 MCPManager / MCPMetaTools。
/// 业务错误一律返回正常 JSON 文本（`{"error":"<code>","message":"…"}`），未知函数名才抛出。
nonisolated final class MCPMetaToolProvider: LocalToolProvider, @unchecked Sendable {
    let namespace = MCPMetaTools.namespace
    private let manager: MCPManager

    init(manager: MCPManager = .shared) {
        self.manager = manager
    }

    var groupDescription: String? { MCPMetaTools.groupDescription }

    /// 仅当配置里至少有一个启用服务时上报 5 条；否则空数组（不上报 `mcp`）。
    func toolSchemas() async -> [LocalToolSchema] {
        let hasEnabled = await manager.hasEnabledServices()
        return hasEnabled ? MCPMetaTools.allToolSchemas : []
    }

    func execute(tool: String, arguments: [String: Any], context: ExecuteContext) async throws -> LocalToolResult {
        do {
            return try await executeValidated(tool: tool, arguments: arguments, context: context)
        } catch let invalid as MCPInvalidArgument {
            return errorResult(invalid.message)
        }
    }

    private func executeValidated(tool: String, arguments: [String: Any], context: ExecuteContext) async throws -> LocalToolResult {
        let output: String
        switch tool {
        case "list_tools":
            let server = try optionalString(arguments, "server")
            let cursor = try optionalString(arguments, "cursor")
            output = await manager.listTools(server: server, cursor: cursor)
        case "search_tools":
            guard let rawQuery = arguments["query"], !(rawQuery is NSNull) else {
                return errorResult("参数 query 必填（字符串；空字符串等价 list_tools）")
            }
            guard let query = rawQuery as? String else {
                return errorResult("参数 query 需为字符串")
            }
            let server = try optionalString(arguments, "server")
            var limit = MCPMetaTools.searchLimitDefault
            if let rawLimit = arguments["limit"], !(rawLimit is NSNull) {
                guard let parsed = MCPMetaTools.intArg(arguments, "limit") else {
                    return errorResult("参数 limit 需为 1–10 的整数")
                }
                limit = parsed
            }
            output = await manager.searchTools(query: query, server: server, limit: limit)
        case "describe_tool":
            let server = try requiredString(arguments, "server")
            let toolName = try requiredString(arguments, "tool")
            output = await manager.describeTool(server: server, tool: toolName)
        case "call_tool":
            let server = try requiredString(arguments, "server")
            let toolName = try requiredString(arguments, "tool")
            var callArgs: [String: Any] = [:]
            if let rawArgs = arguments["arguments"], !(rawArgs is NSNull) {
                guard let dict = rawArgs as? [String: Any] else {
                    return errorResult("参数 arguments 需为 JSON 对象")
                }
                callArgs = dict
            }
            let budget = context.budgetBytes ?? MCPManager.fallbackResultBudgetBytes
            let deadline = context.deadlineSecs ?? MCPDefaults.defaultDeadlineSecs
            output = await manager.callTool(
                server: server, tool: toolName, arguments: callArgs,
                budgetBytes: budget, deadlineSecs: deadline
            )
        case MCPMetaTools.resultReadMoreName:
            output = await manager.readMore(arguments: arguments)
        default:
            let message = "未知工具函数 mcp.\(tool)（可用：list_tools / search_tools / describe_tool / call_tool / result_read_more）"
            MCPLog.error("[MCP] \(message)")
            throw MCPError(message: message)
        }
        return LocalToolResult(serverResult: Data(output.utf8), serverError: nil, clientAction: nil)
    }

    private func errorResult(_ message: String) -> LocalToolResult {
        let json = MCPMetaTools.errorJSON(code: MCPErrorCode.invalidArguments, message: message)
        return LocalToolResult(serverResult: Data(json.utf8), serverError: nil, clientAction: nil)
    }

    private func optionalString(_ args: [String: Any], _ key: String) throws -> String? {
        guard let raw = args[key], !(raw is NSNull) else { return nil }
        guard let s = raw as? String else {
            throw MCPInvalidArgument("参数 \(key) 需为字符串")
        }
        let trimmed = s.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }

    private func requiredString(_ args: [String: Any], _ key: String) throws -> String {
        guard let raw = args[key], !(raw is NSNull), let s = raw as? String else {
            throw MCPInvalidArgument("参数 \(key) 需为非空字符串")
        }
        let trimmed = s.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw MCPInvalidArgument("参数 \(key) 需为非空字符串")
        }
        return trimmed
    }
}

nonisolated struct MCPInvalidArgument: Error {
    let message: String
    init(_ message: String) { self.message = message }
}
#endif
