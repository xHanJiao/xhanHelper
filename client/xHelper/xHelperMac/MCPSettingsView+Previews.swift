#if os(macOS) && DEBUG
import SwiftUI

/// 设计预览假数据（Debug only；不进 Release，也不参与 runtime）。
enum MCPSettingsPreviewSamples {
    static let filesystemTools: [MCPToolItem] = [
        MCPToolItem(name: "list_directory", desc: "列出目录内容"),
        MCPToolItem(name: "read_file", desc: "读取文件"),
        MCPToolItem(name: "search_files", desc: "按内容搜索文件"),
        MCPToolItem(name: "write_file", desc: "写入文件"),
    ]

    static let weatherTools: [MCPToolItem] = [
        MCPToolItem(name: "get_forecast", desc: "未来几天天气"),
        MCPToolItem(name: "get_current_weather", desc: "当前天气"),
        MCPToolItem(name: "get_alerts", desc: "天气预警"),
    ]

    static let filesystem = MCPServiceRowData(
        name: "filesystem",
        enabled: true,
        trusted: false,
        descriptionText: "本地知识库",
        command: "npx",
        args: ["-y", "@modelcontextprotocol/server-filesystem", "~/Notes"],
        env: [
            MCPEnvEntry(key: "NODE_OPTIONS", value: "--max-old-space-size=512"),
            MCPEnvEntry(key: "NOTES_TOKEN", value: "not-a-real-token"),
        ],
        state: .ready,
        toolCount: 4,
        tools: filesystemTools,
        toolAllowlist: ["list_directory", "read_file", "search_files"]
    )

    static let weather = MCPServiceRowData(
        name: "weather",
        enabled: true,
        descriptionText: "天气查询",
        command: "uvx",
        args: ["mcp-server-weather"],
        state: .idle,
        toolCount: 3,
        tools: weatherTools
    )

    static let github = MCPServiceRowData(
        name: "github",
        enabled: true,
        descriptionText: "仓库与 Issue",
        command: "npx",
        args: ["-y", "@modelcontextprotocol/server-github"],
        env: [MCPEnvEntry(key: "GITHUB_TOKEN", value: "not-a-real-token")],
        state: .starting,
        toolCount: 0,
        tools: []
    )

    static let browser = MCPServiceRowData(
        name: "browser",
        enabled: true,
        descriptionText: "网页自动化",
        command: "npx",
        args: ["-y", "@playwright/mcp"],
        state: .error,
        toolCount: 0,
        tools: [],
        lastError: "spawn npx ENOENT",
        stderrTail: [
            "[error] failed to start MCP server: spawn npx ENOENT",
            "    at ChildProcess.spawn (node:internal/child_process:421:11)",
            "[info] retry 1/2 in 1s",
            "[error] failed to start MCP server: spawn npx ENOENT",
            "[info] giving up after 2 consecutive failures; cooldown 60s",
        ]
    )

    static let notes = MCPServiceRowData(
        name: "notes",
        enabled: false,
        descriptionText: "旧笔记库",
        command: "node",
        args: ["~/mcp/notes-server/dist/index.js"],
        state: .idle,
        toolCount: 2,
        tools: [
            MCPToolItem(name: "search_notes", desc: "搜索笔记"),
            MCPToolItem(name: "read_note", desc: "读取笔记"),
        ]
    )

    static let mixedServices: [MCPServiceRowData] = [filesystem, weather, github, browser, notes]

    static let profile = MCPServiceRowData(
        name: "profile",
        enabled: true,
        descriptionText: "用户资料",
        command: "uvx",
        args: ["mcp-server-profile"],
        state: .idle,
        toolCount: 1,
        tools: [MCPToolItem(name: "get_profile", desc: "读取资料")]
    )

    static let manyServices: [MCPServiceRowData] = mixedServices + [
        profile,
        MCPServiceRowData(
            name: "calendar",
            enabled: true,
            command: "uvx",
            args: ["mcp-server-calendar"],
            state: .ready,
            toolCount: 2,
            tools: [MCPToolItem(name: "list_events", desc: "列出日程")]
        ),
        MCPServiceRowData(
            name: "database",
            enabled: true,
            command: "uvx",
            args: ["mcp-server-database"],
            state: .idle,
            toolCount: 2
        ),
        MCPServiceRowData(
            name: "memory",
            enabled: true,
            command: "uvx",
            args: ["mcp-server-memory"],
            state: .idle
        ),
        MCPServiceRowData(
            name: "slack",
            enabled: true,
            command: "uvx",
            args: ["mcp-server-slack"],
            state: .error,
            lastError: "cooldown 60s"
        ),
    ]

    static let loadErrorBanner = MCPBannerData(
        kind: .error,
        title: "配置读取失败",
        detail: "servers.json 不是合法 JSON；可用 .bak 恢复上一份可用配置。",
        actionTitle: "用 .bak 恢复"
    )

    static let versionTooHighBanner = MCPBannerData(
        kind: .warning,
        title: "配置由更高版本写入（version 2）",
        detail: "当前版本仅可查看；请升级 App 后再编辑。",
        actionTitle: nil
    )

    static let formAddSeed = MCPServerFormView.Seed(
        name: "filesystem",
        command: "npx",
        argsText: "-y\n@modelcontextprotocol/server-filesystem\n~/Notes",
        env: [MCPEnvEntry(key: "NODE_OPTIONS", value: "--max-old-space-size=512")],
        summary: "本地知识库",
        tools: filesystemTools,
        toolAllowlist: ["list_directory", "read_file", "search_files"]
    )

    static let formEditSeed = MCPServerFormView.Seed(
        name: "filesystem",
        command: "npx",
        argsText: "-y\n@modelcontextprotocol/server-filesystem\n~/Notes",
        env: [
            MCPEnvEntry(key: "NODE_OPTIONS", value: "--max-old-space-size=512"),
            MCPEnvEntry(key: "NOTES_TOKEN", value: "not-a-real-token"),
        ],
        summary: "本地知识库",
        trusted: true,
        tools: filesystemTools,
        toolAllowlist: ["list_directory", "read_file", "search_files"]
    )

    static let importText = """
    {
      "mcpServers": {
        "filesystem": {
          "command": "npx",
          "args": ["-y", "@modelcontextprotocol/server-filesystem", "~/Notes"]
        },
        "weather": {
          "command": "uvx",
          "args": ["mcp-server-weather"]
        },
        "books": {
          "command": "uvx",
          "args": ["mcp-server-books"]
        },
        "broken": {
          "args": ["missing-command"]
        }
      }
    }
    """

    static let importCandidates: [MCPImportCandidate] = [
        MCPImportCandidate(
            name: "filesystem",
            commandPreview: "npx -y @modelcontextprotocol/server-filesystem ~/Notes",
            status: .importable
        ),
        MCPImportCandidate(
            name: "weather",
            commandPreview: "uvx mcp-server-weather",
            status: .exists
        ),
        MCPImportCandidate(
            name: "books",
            commandPreview: "uvx mcp-server-books",
            status: .importable
        ),
        MCPImportCandidate(
            name: "broken",
            commandPreview: "（缺少 command）",
            status: .invalid("缺少 command 字段，无法启动")
        ),
    ]
}

// MARK: - Previews

#Preview("MCP · 多状态列表") {
    MCPSettingsView(services: MCPSettingsPreviewSamples.mixedServices)
        .frame(width: 620, height: 640)
}

#Preview("MCP · 空态") {
    MCPSettingsView(services: [])
        .frame(width: 620, height: 640)
}

#Preview("MCP · 展开详情（就绪 / 错误）") {
    MCPSettingsView(
        services: [MCPSettingsPreviewSamples.filesystem, MCPSettingsPreviewSamples.weather, MCPSettingsPreviewSamples.browser],
        initiallyExpanded: ["filesystem", "browser"],
        initiallyRevealedEnv: ["filesystem::NODE_OPTIONS"]
    )
    .frame(width: 620, height: 640)
}

#Preview("MCP · 配置损坏横幅") {
    MCPSettingsView(
        services: Array(MCPSettingsPreviewSamples.mixedServices.prefix(2)),
        banner: MCPSettingsPreviewSamples.loadErrorBanner
    )
    .frame(width: 620, height: 640)
}

#Preview("MCP · 版本过高只读") {
    MCPSettingsView(
        services: Array(MCPSettingsPreviewSamples.mixedServices.prefix(2)),
        banner: MCPSettingsPreviewSamples.versionTooHighBanner,
        readOnly: true
    )
    .frame(width: 620, height: 640)
}

#Preview("MCP · 筛选（9+ 服务）") {
    MCPSettingsView(
        services: MCPSettingsPreviewSamples.manyServices,
        initialFilterText: "file"
    )
    .frame(width: 620, height: 640)
}

#Preview("MCP · 添加表单") {
    MCPServerFormView(
        mode: .add,
        seed: MCPSettingsPreviewSamples.formAddSeed,
        result: .success(toolCount: 4),
        onImportJSON: {}
    )
    .frame(width: 520, height: 480)
}

#Preview("MCP · 编辑表单（高级展开 / 失败）") {
    MCPServerFormView(
        mode: .edit,
        seed: MCPSettingsPreviewSamples.formEditSeed,
        result: .failure("spawn npx ENOENT"),
        advancedExpanded: true
    )
    .frame(width: 520, height: 480)
}

#Preview("MCP · 名称校验") {
    MCPServerFormView(
        mode: .add,
        seed: MCPServerFormView.Seed(name: "filesystem", command: "npx"),
        nameError: "已有同名服务，请换一个名称",
        onImportJSON: {}
    )
    .frame(width: 520, height: 480)
}

#Preview("MCP · 粘贴 JSON 配置") {
    MCPImportView(
        initialText: MCPSettingsPreviewSamples.importText,
        initialCandidates: MCPSettingsPreviewSamples.importCandidates
    )
    .frame(width: 520, height: 480)
}

#Preview("MCP · 深色列表") {
    MCPSettingsView(services: MCPSettingsPreviewSamples.mixedServices)
        .frame(width: 620, height: 640)
        .preferredColorScheme(.dark)
}
#endif
