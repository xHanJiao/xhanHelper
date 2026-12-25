#if os(macOS)
@preconcurrency import Foundation

// 单条结果分页时文本提取策略：不同 MCP server 结果格式不同，
// 页内容取法由 server 维度配置，不在通用路径假设结构。
nonisolated enum PageTextSource: String, Sendable {
    case rawJSON          // 默认：不假设结构，直接以原始 JSON 字符串分页
    case mcpContentText   // 取 content[].text 拼接为分页文本（如 agent-browser）
}

// 单条用户配置的服务条目（servers.json 的 `servers[]`；运行期默认值不入盘）。
nonisolated struct MCPServerEntry: Equatable, Sendable {
    let name: String
    let command: String
    let args: [String]
    let env: [String: String]
    let description: String
    let enabled: Bool
    let trusted: Bool
    let toolAllowlist: Set<String>?

    init(
        name: String,
        command: String,
        args: [String] = [],
        env: [String: String] = [:],
        description: String = "",
        enabled: Bool = true,
        trusted: Bool = false,
        toolAllowlist: Set<String>? = nil
    ) {
        self.name = name
        self.command = command
        self.args = args
        self.env = env
        self.description = description
        self.enabled = enabled
        self.trusted = trusted
        self.toolAllowlist = toolAllowlist
    }

    /// 生命周期相关字段是否相同（只有这些变化才需要停止旧实例并重新探测）。
    func sameRuntimeConfig(as other: MCPServerEntry) -> Bool {
        command == other.command && args == other.args && env == other.env
    }

    func toRuntimeConfig(idleTimeoutSecs: TimeInterval = MCPDefaults.idleTimeoutSecs) -> MCPServerConfig {
        MCPServerConfig(
            name: name,
            command: command,
            args: args,
            env: env.isEmpty ? nil : env,
            idleTimeoutSecs: idleTimeoutSecs,
            description: description,
            toolAllowlist: toolAllowlist,
            cleanupCommand: nil,
            externalResourceName: nil,
            recoverPatterns: [],
            resultNoiseKeys: [],
            schemaNoiseParams: [],
            pageTextSource: .rawJSON,
            clearActivityTools: []
        )
    }
}

// 单个 MCP server 的运行期配置（用户配置 + 程序默认值）。
nonisolated struct MCPServerConfig: Sendable {
    let name: String              // server_name（禁止含 "__"）
    let command: String           // 可执行文件名或绝对路径
    let args: [String]
    let env: [String: String]?
    let idleTimeoutSecs: TimeInterval // 空闲回收阈值，默认 300
    let description: String
    let toolAllowlist: Set<String>?   // 上报/执行的工具白名单，nil = 不过滤
    let cleanupCommand: [String]?     // 退出/自愈时的清理命令（保留字段，默认 nil）
    let externalResourceName: String? // 保留字段，用户 MCP 恒 nil
    let recoverPatterns: [String]
    let resultNoiseKeys: [String]
    let schemaNoiseParams: [String]
    let pageTextSource: PageTextSource
    let clearActivityTools: Set<String>
}

nonisolated enum MCPDefaults {
    static let maxConcurrent = 3
    static let idleTimeoutSecs: TimeInterval = 300
    static let startTimeout: TimeInterval = 15
    static let killGrace: TimeInterval = 5
    static let cooldownSecs: TimeInterval = 60
    static let reaperInterval: TimeInterval = 30
    static let callTimeoutCap: TimeInterval = 55
    static let defaultDeadlineSecs: TimeInterval = 54
}

// MCPManager 的配置
nonisolated struct MCPManagerConfig: Sendable {
    let maxConcurrent: Int        // 同时运行的 MCP server 上限
    let servers: [MCPServerConfig]

    nonisolated static let `default` = MCPManagerConfig(
        maxConcurrent: MCPDefaults.maxConcurrent,
        servers: []
    )
}
#endif
