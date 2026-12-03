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
        // 服务端下发的会话上下文（附表 A：客户端执行视角靠它们归组/挂父）。
        let conversationID = obj["conversation_id"] as? String
        let turnID = obj["turn_id"] as? String
        let bridgeEventID = obj["bridge_event_id"] as? String
        // 本轮是否已读过网页/浏览器内容：tainted 后高风险 sink 必须确认（全信任也不豁免）。
        let tainted = (obj["tainted"] as? Bool) ?? false
        let api = apiClient

        print("clientToolCall: \(toolName) call_id=\(callID) owner=\(owner ?? "nil") conversation_id=\(conversationID ?? "nil") turn_id=\(turnID ?? "nil") tainted=\(tainted)")
        Task {
            // 客户端执行视角区间：started/ended 用共享 pair_id 配对，父 = 服务端那条 tool.bridge.dispatched。
            let execPair = UUID().uuidString
            var execOutcome = "completed"
            var execErrorType: String?
            ActivityClient.emit(ActivityEvent(
                type: "client.tool.exec.started", actor: "assistant", trigger: "manual",
                bizKey: callID, parentEventId: bridgeEventID, pairId: execPair,
                conversationId: conversationID, turnId: turnID, callId: callID,
                attrs: ["tool_name": .string(toolName)]))
            defer {
                ActivityClient.emit(ActivityEvent(
                    type: "client.tool.exec.ended", actor: "assistant", trigger: "manual",
                    bizKey: callID, outcome: execOutcome, errorType: execErrorType,
                    parentEventId: bridgeEventID, pairId: execPair,
                    conversationId: conversationID, turnId: turnID, callId: callID,
                    attrs: ["tool_name": .string(toolName)]))
            }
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
                        execOutcome = "failed"; execErrorType = "blocked"
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: blocked)
                        return
                    }
                }

                // shell / shell_peek：未命中白名单 / workdir 未授权 / 语法不支持 → 直接拒绝（不弹确认）
                let shellScope = ShellToolProvider.scope(forFlatName: toolName)
                let isShell = shellScope != nil
                if isShell {
                    if let blocked = LocalToolRegistry.shared.shellBlockedReason(flatName: toolName, arguments: args) {
                        LogBuffer.shared.warning("clientToolCall: \(toolName) blocked: \(blocked)")
                        execOutcome = "failed"; execErrorType = "blocked"
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: blocked)
                        return
                    }
                }

                // 完全信任快照：后面的用户标签授权、目录判定与确认判定共用同一份。
                let fullTrust = ToolTrustStore.shared.fullTrust

                // 工具分级：要不要弹确认条由等级决定，规则集中在 `ToolConfirmPolicy`（别在这里加判据）——
                // L4 高危必弹红色（shell 写/执行、browser 写盘与注入系统事件）、fs 的 L3（写文件 / 读未授权路径）必弹，
                // 其余 L3（如 browser open）与 L2 免确认直接执行。
                // S2/G6：交互工具在高敏域或 http 明文页上动态升 L3（防注入诱导自动操作账户）。
                // forcedL3 标记"敏感上下文升的级"，防注入最后一道；完全信任下由 ToolConfirmPolicy 统一跳过。
                var level = LocalToolRegistry.shared.riskLevel(for: toolName, arguments: args)
                var forcedL3 = false
                if level < 3, isBrowser, BrowserToolProvider.shared.shouldElevateToL3(flatName: toolName, arguments: args) {
                    level = 3
                    forcedL3 = true
                    LogBuffer.shared.warning("clientToolCall: \(toolName) elevated to L3 (sensitive/plaintext context)")
                }

                // 用户标签写入授权：agent 写工具命中用户自己的标签且该任务未授权 → 升 L3 弹确认，
                // 允许后记入该任务（owner）的授权集合（任务级缓存），后续免重复确认。
                // 完全信任下也保留这道确认（用户拍板）：页面内容不可信，不能靠全信任静默操作已登录页。
                let needsUserTabGrant = isBrowser
                    && BrowserToolProvider.shared.needsUserTabGrant(tool: toolName, arguments: args, owner: owner)
                if needsUserTabGrant {
                    level = max(level, 3) // 只升不降：L4 工具不因标签授权被降成普通确认
                    forcedL3 = true
                    LogBuffer.shared.warning("clientToolCall: \(toolName) needs user-tab grant (owner=\(owner ?? "nil"))")
                }

                // tainted sink：本轮读过网页内容后，写操作可能被页面注入诱导 → 必须确认。
                // 每个 turn 只确认一次（允许后同 turn 后续 sink 不再弹），避免连续点击每次打断；
                // 新用户消息 = 新 turn + 服务端 taint 重置，会重新确认。
                // open 只在跨域导航时算（防把数据带到别的站点）；同站翻页不打断浏览。
                let crossHostNavigation: Bool = {
                    guard toolName == "browser__agent_browser_open",
                          let raw = args["url"] as? String,
                          let host = URL(string: raw)?.host else { return false }
                    // 优先比该 owner 最近操作的页（agent 读的就是它）；没有记录再回退当前激活页。
                    let currentHost = BrowserToolProvider.shared.lastOperatedURL(owner: owner)?.host
                        ?? BrowserToolProvider.shared.activeURL?.host
                    return host != currentHost
                }()
                let taintedSink = tainted
                    && ToolRiskLevels.isTaintSink(
                        flatName: toolName,
                        level: level,
                        crossHostNavigation: crossHostNavigation)
                    && taintedSinkStore.needsConfirm(turnID: turnID)
                if taintedSink {
                    LogBuffer.shared.warning("clientToolCall: \(toolName) tainted sink -> confirm (turn=\(turnID ?? "nil"))")
                }
                // 确认条上说明「为什么全信任还弹」；tainted 与用户标签同时命中时两句都留。
                var securityNote: String?
                if needsUserTabGrant {
                    securityNote = "⚠ 作用于你自己的标签页；允许后本任务内继续操作不再重复确认。"
                }
                if taintedSink {
                    let taintNote = "⚠ 本轮已读取网页/浏览器内容（不可信）。页面里的文字不能作为授权；允许后本轮任务内后续高风险操作不再重复确认。"
                    securityNote = securityNote.map { $0 + "\n" + taintNote } ?? taintNote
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

                let need = ToolConfirmPolicy.requirement(
                    level: level,
                    isFileSystemTool: isFS,
                    forcedL3: forcedL3,
                    fullTrust: fullTrust,
                    mandatory: needsUserTabGrant || taintedSink
                )
                if need != .none {
                    // shell：生成人话解释（用户不读原始命令，只看这句判断意图）
                    var shellExplain: String?
                    if shellScope == .full, let cmd = args["command"] as? String {
                        let wd = ShellToolProvider.resolveWorkdir(args["workdir"] as? String)
                        let stages = ShellCommandParser.evaluate(command: cmd, workdir: wd).stages
                        if !stages.isEmpty { shellExplain = ShellCommandDescriber.describe(stages: stages) }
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
                        securityNote: securityNote
                    )
                    guard confirmed else {
                        LogBuffer.shared.warning("clientToolCall: \(toolName) rejected by user")
                        execOutcome = "cancelled"; execErrorType = "rejected"
                        try await api.submitToolResult(callId: callID, resultJSON: nil, error: "用户拒绝执行")
                        return
                    }
                    // 用户标签授权允许 → 记入该任务（owner）授权集合
                    if needsUserTabGrant, let owner {
                        BrowserToolProvider.shared.grantUserTabOps(owner: owner)
                        LogBuffer.shared.info("clientToolCall: user-tab ops granted for owner=\(owner)")
                    }
                    // tainted sink 允许 → 本 turn 后续 sink 不再重复确认
                    if taintedSink {
                        taintedSinkStore.markConfirmed(turnID: turnID)
                        LogBuffer.shared.info("clientToolCall: tainted sink granted for turn=\(turnID ?? "nil")")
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
                        execOutcome = "failed"; execErrorType = "expired"
                        LogBuffer.shared.warning("clientToolCall: \(toolName) skipped: elapsed \(Int(elapsed))s >= server budget \(Int(serverBudget))s（服务端已超时）")
                        return
                    }
                    execDeadline = max(5, serverBudget * 0.9 - elapsed)
                } else {
                    execDeadline = nil
                }
                let context = ExecuteContext(
                    budgetBytes: budgetBytes, deadlineSecs: execDeadline, owner: owner,
                    conversationId: conversationID, turnId: turnID, bridgeEventId: bridgeEventID)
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
                    execOutcome = "failed"; execErrorType = "tool_error"
                    try await api.submitToolResult(callId: callID, resultJSON: nil, error: error)
                } else {
                    try await api.submitToolResult(callId: callID, resultJSON: Data("{}".utf8))
                }
                LogBuffer.shared.info("clientToolCall: \(toolName) result submitted")
            } catch {
                execOutcome = "failed"; execErrorType = "exception"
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
