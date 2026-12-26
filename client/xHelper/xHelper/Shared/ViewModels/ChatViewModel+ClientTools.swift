import Foundation

// 客户端工具（本地 MCP）对接：
// - 发送消息时上报 client_tools（工具 schema）
// - 处理 client_tool_call 事件：本地执行 → POST /api/chat/tool-result 回传
// MCP 进程只在 macOS 存在（Process 在 iOS 不可用），iOS 侧为空实现。
extension ChatViewModel {

    // 收集本地工具 schema，供 /api/chat 请求体 client_tools 字段
    static func collectClientTools() async -> [[String: Any]]? {
        #if os(macOS)
        let tools = await LocalToolRegistry.shared.clientToolsPayload()
        return tools.isEmpty ? nil : tools
        #else
        return nil
        #endif
    }

    // 收集紧凑 MCP 目录（仅 enabled + ready + 已缓存 tools 的服务；不含 env/密钥），供 /api/chat 请求体 mcp_catalog 字段
    static func collectMCPCatalog() async -> [[String: Any]]? {
        #if os(macOS)
        let catalog = await MCPManager.shared.proactiveCatalogPayload()
        return catalog.isEmpty ? nil : catalog
        #else
        return nil
        #endif
    }

    // 收集已授权免确认命令清单，供 /api/chat 请求体 shell_authorizations 字段（主循环模型发现通道）
    static func collectShellAuthorizations() -> [[String: Any]]? {
        #if os(macOS)
        let list = CommandAuthorizationCore.shareList(CommandAuthorizationStore.shared.snapshot())
        return list.isEmpty ? nil : list
        #else
        return nil
        #endif
    }

    // 处理服务端下发的 client_tool_call 事件。
    // data: {"call_id":"...","tool_name":"serverName__toolName","arguments":{...}}
    func handleClientToolCall(_ data: String) {
        #if os(macOS)
        guard let d = data.data(using: .utf8),
              let obj = (try? JSONSerialization.jsonObject(with: d)) as? [String: Any],
              let callID = obj["call_id"] as? String,
              let toolName = obj["tool_name"] as? String else {
            LogBuffer.shared.error("clientToolCall: bad payload: \(data.prefix(200))")
            return
        }
        let args = (obj["arguments"] as? [String: Any]) ?? [:]
        // 续传会重放本轮 client_tool_call：已处理过的 call_id 直接跳过，
        // 别二次弹审批/二次执行（服务端对已消费的 id 回 404）
        guard markClientToolCallHandled(callID) else {
            LogBuffer.shared.info("clientToolCall: \(toolName) call_id=\(callID) already handled (replay), skip")
            return
        }
        let budgetBytes = (obj["result_budget_bytes"] as? NSNumber)?.intValue
        let timeoutSecs = (obj["timeout_secs"] as? NSNumber)?.doubleValue
        // 服务端预算从下发时刻起算；排队 + 审批耗时必须在执行时扣掉，
        // 否则工具会跑过服务端预算（服务端已放弃、客户端还在跑 → 有副作用的命令重复执行）。
        // 实际执行 deadline 在审批结束后按「剩余」重算，见下方 ExecuteContext 构造处。
        let receivedAt = Date()
        let owner = obj["owner"] as? String
        let conversationID = obj["conversation_id"] as? String
        let api = apiClient

        print("clientToolCall: \(toolName) call_id=\(callID) owner=\(owner ?? "nil") conversation_id=\(conversationID ?? "nil")")
        Task {
            let isBrowser = toolName.hasPrefix("browser__")
            let isFS = toolName.hasPrefix("fs__")
            do {
                // 子任务用户介入（ask_user）：弹 AskUserBar + 系统通知，用户可输入回答或直接已处理/跳过
                if toolName == "ui__ask_user" {
                    let message = (args["message"] as? String) ?? "子任务需要你的帮助"
                    LogBuffer.shared.info("askUser: \(message.prefix(120))")
                    let reply = await self.awaitUserRequest(callID: callID, message: message, timeoutSecs: timeoutSecs, owner: owner)
                    // 手递手收尾：无论完成/跳过/超时，交还标签给 agent 工作区
                    if let owner { BrowserToolProvider.shared.resolveHandoff(owner: owner) }
                    if let reply {
                        var payload: [String: Any] = ["answered": true]
                        if !reply.isEmpty { payload["reply"] = reply }
                        let data = try JSONSerialization.data(withJSONObject: payload)
                        try await api.submitToolResult(callId: callID, resultJSON: data)
                    } else {
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: "用户未处理，已跳过")
                    }
                    return
                }

                if isFS {
                    if let blocked = LocalToolRegistry.shared.fsBlockedPaths(arguments: args) {
                        LogBuffer.shared.warning("clientToolCall: \(toolName) blocked: \(blocked)")
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: blocked)
                        return
                    }
                }

                // 完全信任快照：后面的 shell 计划、用户标签授权、目录判定与确认判定共用同一份。
                let fullTrust = ToolTrustStore.shared.fullTrust

                // shell / shell_peek：单次评估整条命令（后台线程 hash/权限/脚本收集），任一段被拒整条拒（不弹确认）
                let shellScope = ShellToolProvider.scope(forFlatName: toolName)
                let isShell = shellScope != nil
                var shellPlan: ShellCallPlan?
                if isShell {
                    guard let plan = await LocalToolRegistry.shared.shellPlan(
                        flatName: toolName, arguments: args, fullTrust: fullTrust) else {
                        LogBuffer.shared.error("clientToolCall: \(toolName) plan unavailable")
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: "无法评估命令")
                        return
                    }
                    if let blocked = plan.blockedReason {
                        LogBuffer.shared.warning("clientToolCall: \(toolName) blocked: \(blocked)")
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: blocked)
                        return
                    }
                    shellPlan = plan
                }

                // 工具分级：要不要弹确认条由等级决定，规则集中在 `ToolConfirmPolicy`（别在这里加判据）——
                // L4 高危必弹红色（shell 写/执行、browser 写盘与注入系统事件）、fs 的 L3（写文件 / 读未授权路径）必弹，
                // 其余 L3（如 browser open）与 L2 免确认直接执行。
                // S2/G6：交互工具在高敏域或 http 明文页上动态升 L3（防注入诱导自动操作账户）。
                // forcedL3 标记"敏感上下文升的级"，防注入最后一道；完全信任下由 ToolConfirmPolicy 统一跳过。
                var level: Int
                var shellMandatory = false
                if let plan = shellPlan {
                    level = plan.riskLevel
                    shellMandatory = plan.mandatory
                } else {
                    level = LocalToolRegistry.shared.riskLevel(for: toolName, arguments: args)
                }
                var forcedL3 = false
                if level < 3, isBrowser, BrowserToolProvider.shared.shouldElevateToL3(flatName: toolName, arguments: args) {
                    level = 3
                    forcedL3 = true
                    LogBuffer.shared.warning("clientToolCall: \(toolName) elevated to L3 (sensitive/plaintext context)")
                }

                // 用户标签写入授权：agent 写工具命中用户自己的标签且该 (父对话, tabId) 未授权 → 升 L3 弹确认，
                // 允许后记入该 (conversationId, tabId) 授权集合，同对话换新 task 不再弹；换对话/换标签重新确认。
                // 完全信任下也保留这道确认（用户拍板）：页面内容不可信，不能靠全信任静默操作已登录页。
                let needsUserTabGrant = isBrowser
                    && BrowserToolProvider.shared.needsUserTabGrant(
                        tool: toolName, arguments: args, owner: owner, conversationId: conversationID)
                if needsUserTabGrant {
                    level = max(level, 3) // 只升不降：L4 工具不因标签授权被降成普通确认
                    forcedL3 = true
                    LogBuffer.shared.warning("clientToolCall: \(toolName) needs user-tab grant (conv=\(conversationID ?? "nil") tab=\(args["tabId"] as? String ?? "nil"))")
                }

                // 确认条上说明「为什么全信任还弹」。
                var securityNote: String?
                if needsUserTabGrant {
                    securityNote = "⚠ 作用于你自己的标签页；允许后本对话内操作此标签页不再重复确认。"
                }

                // S6：跨域下载在确认信息里标注来源，防下载来源伪装
                var confirmArgs = args
                if needsUserTabGrant {
                    confirmArgs["__user_tab_grant"] = true
                }
                if toolName == "browser__agent_browser_download",
                   let urlStr = args["url"] as? String, let url = URL(string: urlStr),
                   let dlHost = url.host, dlHost != BrowserToolProvider.shared.activeURL?.host {
                    confirmArgs["跨域下载"] = dlHost
                }

                let isFsWrite = toolName == "fs__write" || toolName == "fs__edit"    // 改用户文件：确认条出 diff
                // 完全信任下 isAuthorized 恒 true → 列表为空；非全信任时保留「确认后临时授权 1h」。
                let fsUnauthorizedPaths: [String] = (isFS && level == 3)
                    ? FileSystemToolProvider.extractPaths(flatName: toolName, arguments: args)
                        .filter { !DirectoryAuthorizationManager.shared.isAuthorized($0) }
                    : []

                // 第三方 MCP 工具的确认策略：未信任/解析不出 → mandatory 优先于全局完全信任；
                // 已信任 → L2 免确认（level 由 LocalToolRegistry 经 MCPRiskPolicy 定级）。
                var mcpMandatory = false
                #if os(macOS)
                if toolName == "mcp__call_tool" {
                    let server = args["server"] as? String
                    let trusted: Bool? = server.flatMap { MCPTrustMirror.snapshot[$0] }
                    mcpMandatory = MCPRiskPolicy.requiresMandatory(trusted: trusted)
                }
                #endif

                let need = ToolConfirmPolicy.requirement(
                    level: level,
                    isFileSystemTool: isFS,
                    forcedL3: forcedL3,
                    fullTrust: fullTrust,
                    mandatory: needsUserTabGrant || mcpMandatory || shellMandatory
                )
                if need != .none {
                    // shell：高危命令用固定一行说明（不再走 default「执行：<base> <args>」）；
                    // 内置 l4 保持人话解释。完整命令原文与 Flash 摘要由确认条展示。
                    var shellExplain: String?
                    var shellExecutablePath: String?
                    var shellWorkdir: String?
                    var shellRiskContext: ShellRiskContext?
                    if let plan = shellPlan {
                        shellExecutablePath = plan.executableForDisplay
                        shellWorkdir = plan.workdir
                        shellRiskContext = plan.riskContext
                        if plan.isHighRisk {
                            if let exe = plan.highRiskExecutables.first {
                                shellExplain = ShellCommandDescriber.highRiskExplanation(executablePath: exe)
                            } else {
                                shellExplain = "调用高危程序（经用户确认）"
                            }
                        } else if !plan.rawStages.isEmpty {
                            shellExplain = ShellCommandDescriber.describe(stages: plan.rawStages)
                        }
                    }
                    // fs 写/编辑工具：确认前预演 diff（不落盘），确认条展示。大文件全量读放后台执行。
                    var diffText: String?
                    var additions: Int?
                    var deletions: Int?
                    var fsPath: String?
                    if isFsWrite {
                        let pathArg = args["path"] as? String
                        let contentArg = args["content"] as? String
                        let modeArg = args["mode"] as? String
                        let oldArg = args["old_string"] as? String
                        let newArg = args["new_string"] as? String
                        let replaceAllArg = args["replace_all"] as? Bool
                        let preview = await Task.detached(priority: .userInitiated) {
                            FileSystemToolProvider.previewForTool(tool: toolName, arguments: [
                                "path": pathArg ?? "",
                                "content": contentArg ?? "",
                                "mode": modeArg ?? "overwrite",
                                "old_string": oldArg ?? "",
                                "new_string": newArg ?? "",
                                "replace_all": replaceAllArg ?? false,
                            ])
                        }.value
                        if let preview {
                            diffText = preview.diffText
                            additions = preview.additions
                            deletions = preview.deletions
                            fsPath = preview.filePath
                        }
                    }
                    let confirmed = await self.awaitToolConfirmation(
                        toolName: toolName,
                        arguments: confirmArgs,
                        hardened: need == .hardened,
                        browserArgsSummary: isBrowser,
                        diffText: diffText,
                        additions: additions,
                        deletions: deletions,
                        filePath: fsPath,
                        explanation: shellExplain,
                        securityNote: securityNote,
                        executablePath: shellExecutablePath,
                        workdir: shellWorkdir,
                        shellRiskContext: shellRiskContext
                    )
                    guard confirmed else {
                        LogBuffer.shared.warning("clientToolCall: \(toolName) rejected by user")
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: "用户拒绝执行")
                        return
                    }
                    // 用户标签授权允许 → 记入该 (父对话, tabId) 授权集合
                    if needsUserTabGrant {
                        let tabId = args["tabId"] as? String
                        BrowserToolProvider.shared.grantUserTabOps(
                            conversationId: conversationID, tabId: tabId, fallbackOwner: owner)
                        LogBuffer.shared.info("clientToolCall: user-tab ops granted conv=\(conversationID ?? "nil") tab=\(tabId ?? "nil")")
                    }
                }

                // 确认条已获允许（全信任下无未授权路径，列表为空）→ 临时授权，后续同路径不再问。
                for path in fsUnauthorizedPaths {
                    DirectoryAuthorizationManager.shared.authorize(path, permanent: false)
                }

                // 执行预算按「剩余」算：服务端预算 × 0.9 减去已消耗的排队/审批时间。
                // 服务端未下发 timeout 时保持 nil（各工具回退自身默认：MCP 54s / fs 30s）。
                let execDeadline: TimeInterval?
                if let serverBudget = timeoutSecs {
                    let elapsed = Date().timeIntervalSince(receivedAt)
                    // 已超服务端预算：服务端已放弃并 Unregister，此时执行只会产生副作用 + 回传 404。
                    // 对 shell / fs 写这类有副作用的工具尤其危险（LLM 收到超时可能重试 → 重复执行）。
                    // 直接跳过执行，不落盘、不回传。
                    if elapsed >= serverBudget {
                        LogBuffer.shared.warning("clientToolCall: \(toolName) skipped: elapsed \(Int(elapsed))s >= server budget \(Int(serverBudget))s（服务端已超时）")
                        return
                    }
                    execDeadline = max(5, serverBudget * 0.9 - elapsed)
                } else {
                    execDeadline = nil
                }
                let context = ExecuteContext(
                    budgetBytes: budgetBytes, deadlineSecs: execDeadline, owner: owner,
                    conversationId: conversationID, shellPlan: shellPlan)
                let result = try await LocalToolRegistry.shared.execute(
                    flatName: toolName,
                    arguments: args,
                    context: context
                )

                if let action = result.clientAction {
                    handleClientAction(action)
                }

                if let data = result.serverResult {
                    try await api.submitToolResult(callId: callID, resultJSON: data)
                } else if let error = result.serverError {
                    try await api.submitToolResult(callId: callID, resultJSON: nil, error: error)
                } else {
                    try await api.submitToolResult(callId: callID, resultJSON: Data("{}".utf8))
                }
                LogBuffer.shared.info("clientToolCall: \(toolName) result submitted")
            } catch {
                LogBuffer.shared.error("clientToolCall: \(toolName) failed: \(error.localizedDescription)")
                do {
                    try await api.submitToolResult(callId: callID, resultJSON: nil, error: error.localizedDescription)
                } catch {
                    LogBuffer.shared.error("clientToolCall: submit error result failed: \(error.localizedDescription)")
                }
            }
        }
        #else
        LogBuffer.shared.warning("clientToolCall ignored on iOS")
        #endif
    }

    private func handleClientAction(_ action: ClientAction) {
        switch action.type {
        case "chart":
            guard let cd = try? JSONDecoder().decode(ChartData.self, from: action.payload) else {
                LogBuffer.shared.error("clientAction chart: decode failed")
                return
            }
            insertLocalArtifact(.chart(cd))
        default:
            LogBuffer.shared.warning("clientAction: unknown type \(action.type)")
        }
    }
}
