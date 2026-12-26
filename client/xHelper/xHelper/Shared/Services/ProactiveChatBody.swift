import Foundation

/// `/api/chat` 请求体能力协商：Swift 客户端固定声明支持服务端确认条，并附紧凑 MCP 目录（不含 env/密钥）。
enum ProactiveChatBody {
    static let supportsToolConfirmKey = "supports_tool_confirm"
    static let mcpCatalogKey = "mcp_catalog"

    static func apply(to body: inout [String: Any], mcpCatalog: [[String: Any]]? = nil) {
        body[supportsToolConfirmKey] = true
        if let catalog = mcpCatalog, !catalog.isEmpty {
            body[mcpCatalogKey] = catalog
        }
    }
}
