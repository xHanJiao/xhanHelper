#if os(macOS)
import Foundation
import CoreFoundation

// MARK: - 错误码（协议形状：{"error":"<code>","message":"…"}）

nonisolated enum MCPErrorCode {
    static let unknownServer = "unknown_server"
    static let toolNotAvailable = "tool_not_available"
    static let serverDisabled = "server_disabled"
    static let serverRemoved = "server_removed"
    static let serverCooldown = "server_cooldown"
    static let serverUnavailable = "server_unavailable"
    static let callTimeout = "call_timeout"
    static let callFailed = "call_failed"
    static let invalidArguments = "invalid_arguments"
    static let invalidCursor = "invalid_cursor"
    static let configurationChanged = "configuration_changed"
}

// MARK: - 元工具契约（Foundation-only 纯逻辑）

nonisolated struct MCPServiceView: Sendable {
    let name: String
    let description: String
    let hasCache: Bool
    /// 已按 allowlist 过滤并按 name 升序（可见工具全集）。
    let tools: [MCPToolDef]

    var visibleToolNames: [String] { tools.map(\.name).sorted() }
}

nonisolated enum MCPMetaTools {
    static let namespace = "mcp"
    static let groupDescription = "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）"
    static let metaToolNames: [String] = ["list_tools", "search_tools", "describe_tool", "call_tool"]
    static let resultReadMoreName = MCPManager.readMoreToolName

    static let listDirectoryPageSize = 50
    static let listToolsPageDefault = 25
    static let listToolsPageMax = 50
    static let listToolsPageByteBudget = 6000
    static let itemDescriptionMaxChars = 80
    static let directoryDescriptionMaxChars = 80
    static let searchLimitDefault = 5
    static let searchLimitMax = 10
    static let describeSchemaMaxBytes = 4096

    static let readMoreDescription = "当上一个工具结果过大被分页（结果中 truncated=true）时，按页继续读取剩余内容。需提供 page_token（首页返回，绑定该次分页）和 cursor（页码）。"

    static let listToolsHint = "传 server 查看该服务的工具；工具很多时用 search_tools 按关键词找"
    static let zeroMatchHint = "换个更宽的关键词重试，或用 list_tools 查看某个服务的全部工具"
    static let uncachedHint = "尚未检测成功，请在面板重新检测"
    static let unknownToolHint = "不确定工具名时先用 list_tools 或 search_tools 查看；调用前可先用 describe_tool 看参数。"

    // MARK: 工具 schema（固定字节，不随配置变化）

    static var toolSchemas: [LocalToolSchema] {
        [
            LocalToolSchema(
                name: "list_tools",
                description: "列出本机 MCP 服务目录（不传 server）或某服务的工具页（传 server，分页，每页≤25条）。只读，不启动进程。不确定工具名时先用它或 search_tools；搜索用英文工具名/描述关键词。",
                inputSchema: [
                    "type": "object",
                    "properties": [
                        "server": ["type": "string", "description": "服务名（如 knowledge-compiler）；省略则返回服务目录"],
                        "cursor": ["type": "string", "description": "分页游标（上一页返回的 next_cursor）；不传从第一页开始"],
                    ],
                ],
                isReadOnly: true
            ),
            LocalToolSchema(
                name: "search_tools",
                description: "按关键词检索本机 MCP 工具（跨服务或指定 server）；用英文工具名/描述关键词（中文≥3 字也可）。空 query 等价 list_tools。只读，不启动进程。不确定工具名时先搜再调用。",
                inputSchema: [
                    "type": "object",
                    "properties": [
                        "query": ["type": "string", "description": "关键词：工具名或描述里的词，如 issue、vault、search；空字符串等价 list_tools"],
                        "server": ["type": "string", "description": "可选：只搜某个服务"],
                        "limit": ["type": "integer", "description": "返回条数 1–10，默认 5"],
                    ],
                    "required": ["query"],
                ],
                isReadOnly: true
            ),
            LocalToolSchema(
                name: "describe_tool",
                description: "查看某个 MCP 工具的参数 schema。调用前可用它确认参数；schema 过大时返回精简版（属性名+类型+required）。只读。（仅当缓存缺 schema 时会触发该服务拉取）",
                inputSchema: [
                    "type": "object",
                    "properties": [
                        "server": ["type": "string", "description": "服务名"],
                        "tool": ["type": "string", "description": "工具名（list_tools / search_tools 返回的 tool）"],
                    ],
                    "required": ["server", "tool"],
                ],
                isReadOnly: true
            ),
            LocalToolSchema(
                name: "call_tool",
                description: "调用某个本机 MCP 工具（先用 describe_tool 看参数）。第三方工具默认每次都需要用户确认（按服务信任开关可免确认）；结果为 JSON，过大时分页（用 result_read_more 续读）。",
                inputSchema: [
                    "type": "object",
                    "properties": [
                        "server": ["type": "string", "description": "服务名"],
                        "tool": ["type": "string", "description": "工具名"],
                        "arguments": ["type": "object", "description": "传给该 MCP 工具的参数对象，按 describe_tool 返回的 input_schema 填"],
                    ],
                    "required": ["server", "tool"],
                ],
                isReadOnly: false
            ),
        ]
    }

    static var readMoreSchema: LocalToolSchema {
        LocalToolSchema(
            name: resultReadMoreName,
            description: readMoreDescription,
            inputSchema: [
                "type": "object",
                "properties": [
                    "cursor": ["type": "integer", "description": "页码，从 2 开始（第 1 页已随原结果返回）"],
                    "page_token": ["type": "string", "description": "分页令牌，与首页 truncated 结果中的 page_token 一致，防止读到已被覆盖的缓存"],
                ],
                "required": ["cursor", "page_token"],
            ],
            isReadOnly: false
        )
    }

    /// 全部上报 schema：4 元工具 + result_read_more（固定顺序）。
    static var allToolSchemas: [LocalToolSchema] {
        toolSchemas + [readMoreSchema]
    }

    // MARK: JSON 编码 / 错误形状

    nonisolated static func encodeJSON(_ obj: Any) -> String {
        guard JSONSerialization.isValidJSONObject(obj) else {
            MCPLog.error("[MCPMetaTools] 响应 JSON 编码失败：包含不支持 JSON 的值")
            return "{\"error\":\"call_failed\",\"message\":\"响应编码失败\"}"
        }
        do {
            let data = try JSONSerialization.data(withJSONObject: obj, options: [.sortedKeys])
            return String(decoding: data, as: UTF8.self)
        } catch {
            MCPLog.error("[MCPMetaTools] 响应 JSON 编码失败：\(error.localizedDescription)")
            return "{\"error\":\"call_failed\",\"message\":\"响应编码失败\"}"
        }
    }

    nonisolated static func errorJSON(code: String, message: String, availableServers: [String]? = nil) -> String {
        var obj: [String: Any] = ["error": code, "message": message]
        if let availableServers {
            obj["available_servers"] = availableServers
        }
        return encodeJSON(obj)
    }

    nonisolated static func normalizeText(_ raw: String) -> String {
        raw.replacingOccurrences(of: "\r\n", with: " ")
            .replacingOccurrences(of: "\n", with: " ")
            .replacingOccurrences(of: "\r", with: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
    }

    nonisolated static func truncatedText(_ raw: String, max: Int) -> String {
        let normalized = normalizeText(raw)
        guard normalized.count > max else { return normalized }
        if max <= 1 { return String(normalized.prefix(max)) }
        return String(normalized.prefix(max - 1)) + "…"
    }

    nonisolated static func itemDescription(_ raw: String) -> String {
        truncatedText(raw, max: itemDescriptionMaxChars)
    }

    nonisolated static func derivedDescription(toolCount: Int, topTools: [String]) -> String {
        let top = topTools.prefix(3)
        if top.isEmpty {
            return "\(toolCount) 个工具"
        }
        return "\(toolCount) 个工具：\(top.joined(separator: ", "))"
    }

    // MARK: 游标

    nonisolated static func parseCursorOffset(_ raw: String?) -> Int? {
        guard let raw else { return 0 }
        guard raw.hasPrefix("v1:") else { return nil }
        let digits = raw.dropFirst(3)
        guard !digits.isEmpty, digits.allSatisfy({ $0.isASCII && $0.isNumber }) else { return nil }
        guard let value = Int(digits), value >= 0 else { return nil }
        return value
    }

    nonisolated static func makeCursor(_ offset: Int) -> String {
        "v1:\(offset)"
    }

    // MARK: list_tools

    nonisolated static func listTools(services: [MCPServiceView], server: String?, cursor: String?) -> String {
        let sortedServices = services.sorted { $0.name < $1.name }
        let hasCursor = cursor != nil
        guard let offset = parseCursorOffset(cursor) else {
            return errorJSON(code: MCPErrorCode.invalidCursor, message: "cursor 非法（应为上一页返回的 next_cursor），请从第一页重新列举")
        }
        if let server {
            guard let svc = sortedServices.first(where: { $0.name == server }) else {
                return errorJSON(code: MCPErrorCode.unknownServer,
                                 message: "未知或未启用的 MCP 服务：\(server)",
                                 availableServers: sortedServices.map(\.name))
            }
            if !svc.hasCache {
                return encodeJSON([
                    "server": svc.name,
                    "total": 0,
                    "tools": [Any](),
                    "uncached": true,
                    "hint": uncachedHint,
                ])
            }
            let tools = svc.tools.sorted { $0.name < $1.name }
            let total = tools.count
            if hasCursor, offset >= total {
                return errorJSON(code: MCPErrorCode.invalidCursor, message: "cursor 越界，请从第一页重新列举")
            }
            if offset > total {
                return errorJSON(code: MCPErrorCode.invalidCursor, message: "cursor 越界，请从第一页重新列举")
            }
            let end = min(total, offset + listToolsPageDefault)
            var items: [[String: Any]] = tools[offset..<end].map { tool in
                ["tool": tool.name, "desc": itemDescription(tool.description)]
            }
            var nextOffset = offset + items.count
            while items.count > 1 {
                let obj: [String: Any] = pageObject(server: svc.name, total: total, items: items,
                                                    nextCursor: nextOffset < total ? makeCursor(nextOffset) : nil)
                if encodeJSON(obj).utf8.count <= listToolsPageByteBudget { break }
                items.removeLast()
                nextOffset = offset + items.count
            }
            let obj = pageObject(server: svc.name, total: total, items: items,
                                 nextCursor: nextOffset < total ? makeCursor(nextOffset) : nil)
            return encodeJSON(obj)
        }

        // 服务目录
        let total = sortedServices.count
        if hasCursor, offset >= total {
            return errorJSON(code: MCPErrorCode.invalidCursor, message: "cursor 越界，请从第一页重新列举")
        }
        let end = min(total, offset + listDirectoryPageSize)
        var items: [[String: Any]] = []
        for svc in sortedServices[offset..<end] {
            let visible = svc.visibleToolNames
            let count = visible.count
            let top = Array(visible.prefix(3))
            let rawDesc = truncateChars(normalizeText(svc.description), max: directoryDescriptionMaxChars)
            let desc = rawDesc.isEmpty ? derivedDescription(toolCount: count, topTools: top) : rawDesc
            var item: [String: Any] = [
                "server": svc.name,
                "desc": desc,
                "tool_count": count,
            ]
            if svc.hasCache {
                item["top_tools"] = top
            } else {
                item["uncached"] = true
            }
            items.append(item)
        }
        var obj: [String: Any] = ["servers": items, "hint": listToolsHint]
        if end < total {
            obj["next_cursor"] = makeCursor(end)
        }
        return encodeJSON(obj)
    }

    nonisolated private static func truncateChars(_ s: String, max: Int) -> String {
        guard s.count > max else { return s }
        if max <= 1 { return String(s.prefix(max)) }
        return String(s.prefix(max - 1)) + "…"
    }

    nonisolated private static func pageObject(server: String, total: Int, items: [[String: Any]], nextCursor: String?) -> [String: Any] {
        var obj: [String: Any] = [
            "server": server,
            "total": total,
            "tools": items,
        ]
        if let nextCursor {
            obj["next_cursor"] = nextCursor
        }
        return obj
    }

    // MARK: search_tools

    nonisolated static func searchTools(index: MCPToolIndex, services: [MCPServiceView], query: String, server: String?, limit: Int) -> String {
        let trimmed = normalizeText(query)
        if !(1...searchLimitMax).contains(limit) {
            return errorJSON(code: MCPErrorCode.invalidArguments, message: "limit 需为 1–\(searchLimitMax) 的整数")
        }
        if trimmed.isEmpty {
            return listTools(services: services, server: server, cursor: nil)
        }
        let sortedServices = services.sorted { $0.name < $1.name }
        if let server, !sortedServices.contains(where: { $0.name == server }) {
            return errorJSON(code: MCPErrorCode.unknownServer,
                             message: "未知或未启用的 MCP 服务：\(server)",
                             availableServers: sortedServices.map(\.name))
        }
        let outcome = index.search(query: trimmed, server: server, limit: limit)
        if outcome.totalMatches == 0 {
            let available: [[String: Any]] = sortedServices.map { svc in
                ["server": svc.name, "tool_count": svc.visibleToolNames.count]
            }
            return encodeJSON([
                "total_matches": 0,
                "tools": [Any](),
                "available_servers": available,
                "hint": zeroMatchHint,
            ])
        }
        let items: [[String: Any]] = outcome.results.map { r in
            ["server": r.server, "tool": r.tool, "desc": itemDescription(r.description)]
        }
        return encodeJSON([
            "total_matches": outcome.totalMatches,
            "tools": items,
        ])
    }

    // MARK: describe_tool

    nonisolated static func describeTool(server: String, tool: String, schema: [String: Any]?) -> String {
        let schemaObj = schema ?? [:]
        let normal: [String: Any] = [
            "server": server,
            "tool": tool,
            "input_schema": schemaObj,
        ]
        let normalJSON = encodeJSON(normal)
        if normalJSON.utf8.count <= describeSchemaMaxBytes {
            return normalJSON
        }
        var required: [String] = []
        if let req = schemaObj["required"] as? [String] {
            required = req
        } else if let reqAny = schemaObj["required"] as? [Any] {
            required = reqAny.compactMap { $0 as? String }
        }
        var properties: [String: String] = [:]
        if let props = schemaObj["properties"] as? [String: Any] {
            for (name, value) in props {
                if let prop = value as? [String: Any] {
                    if let type = prop["type"] as? String {
                        properties[name] = type
                    } else if let types = prop["type"] as? [Any] {
                        properties[name] = types.compactMap { $0 as? String }.joined(separator: "|")
                    } else {
                        properties[name] = "any"
                    }
                } else {
                    properties[name] = "any"
                }
            }
        }
        return encodeJSON([
            "server": server,
            "tool": tool,
            "degraded": true,
            "required": required,
            "properties": properties,
            "hint": "schema 较大，已省略描述/示例；尽量只传必要参数",
        ])
    }

    // MARK: 参数解析（provider 用）

    nonisolated static func intArg(_ args: [String: Any], _ key: String) -> Int? {
        guard let num = args[key] else { return nil }
        if let n = num as? NSNumber {
            // 布尔在 JSONSerialization 里也是 NSNumber；排除 true/false
            if CFGetTypeID(n) == CFBooleanGetTypeID() { return nil }
            let d = n.doubleValue
            guard d == d.rounded(), d >= Double(Int.min), d <= Double(Int.max) else { return nil }
            return n.intValue
        }
        return nil
    }
}

// MARK: - 确认条摘要 / 打码（Foundation-only）

nonisolated enum MCPConfirmSummary {
    static let sensitiveFragments: [String] = [
        "token", "secret", "password", "key", "auth", "bearer", "credential", "cookie", "session",
    ]
    static let maxFieldChars = 80
    static let masked = "•••"

    nonisolated static func title(server: String, tool: String) -> String {
        "MCP · \(server) · \(tool)"
    }

    nonisolated static func isSensitiveKey(_ key: String) -> Bool {
        let lower = key.lowercased()
        return sensitiveFragments.contains { lower.contains($0) }
    }

    nonisolated static func summary(arguments: [String: Any]) -> String {
        guard !arguments.isEmpty else { return "(无参数)" }
        let keys = arguments.keys.sorted()
        return keys.map { key in
            "\(key)=\(fieldValue(arguments[key], key: key))"
        }.joined(separator: ", ")
    }

    nonisolated static func fieldValue(_ value: Any?, key: String) -> String {
        if isSensitiveKey(key) {
            return masked
        }
        guard let value else { return "null" }
        if value is NSNull {
            return "null"
        }
        if let dict = value as? [String: Any] {
            return "object(\(dict.count) keys)"
        }
        if let arr = value as? [Any] {
            return "array(\(arr.count))"
        }
        if let str = value as? String {
            let normalized = MCPMetaTools.normalizeText(str)
            return truncateField(normalized)
        }
        if let num = value as? NSNumber {
            if CFGetTypeID(num) == CFBooleanGetTypeID() {
                return num.boolValue ? "true" : "false"
            }
            return num.stringValue
        }
        return truncateField(MCPMetaTools.normalizeText(String(describing: value)))
    }

    nonisolated private static func truncateField(_ s: String) -> String {
        guard s.count > maxFieldChars else { return s }
        return String(s.prefix(maxFieldChars - 1)) + "…"
    }
}
#endif
