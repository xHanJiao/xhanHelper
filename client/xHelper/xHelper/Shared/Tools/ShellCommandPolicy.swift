#if os(macOS)
import Foundation

/// 高危 / 授权自动档 / 内置档的分类结果（阶段级）。
nonisolated enum ShellStageClass: String, Sendable, Equatable {
    case builtinAllow
    case builtinL4
    case highRisk
    case authorized
}

nonisolated struct ShellStagePlan: Sendable, Equatable {
    let argv: [String]
    let connector: ShellConnector
    /// 已解析的真实可执行文件绝对路径（执行直接用固定路径，不再按名解析）。
    let executablePath: String
    let classification: ShellStageClass
    /// 授权档条目的 SHA-256（执行前 hash 复验用）。
    let expectedSHA256: String?
}

/// 一次 `client_tool_call` 的不可变执行计划（Sendable；在后台线程用 `Task.detached` 构建）。
/// 确认条展示的路径/分类/风险下限与最终执行使用的是同一份快照。
nonisolated struct ShellCallPlan: Sendable, Equatable {
    let command: String
    let workdir: String
    let scope: ShellScope
    let stages: [ShellStagePlan]
    let blockedReason: String?
    /// 4 = 需确认（内置 l4 / 高危）；2 = 免确认（内置 allow / 授权自动档 / peek）。
    let riskLevel: Int
    /// 仅高危命令为 true（全局完全信任也不能跳过确认）；内置 l4 保持既有全信任语义。
    let mandatory: Bool
    /// 确定性风险下限：内置 l4 = medium；高危命令 = high；uninspected_scripts > 0 = high。
    let riskFloor: ShellRiskLevel
    let scripts: [ShellExplainScript]
    let uninspectedScripts: Int

    var rawStages: [ShellStage] {
        stages.map { ShellStage(argv: $0.argv, connector: $0.connector) }
    }

    var isBlocked: Bool { blockedReason != nil }
    var isHighRisk: Bool { stages.contains { $0.classification == .highRisk } }
    var hasL4Action: Bool { stages.contains { $0.classification == .builtinL4 } }
    var needsConfirmation: Bool { !isBlocked && riskLevel >= 4 }
    var executableForDisplay: String? { stages.first?.executablePath }
    var highRiskExecutables: [String] {
        stages.filter { $0.classification == .highRisk }.map(\.executablePath)
    }

    /// Flash 请求（命令 > 4000 字符时不请求，只显示确认条与确定性解释）。
    var explainRequest: ShellExplainRequest? {
        guard command.unicodeScalars.count <= 4000 else { return nil }
        return ShellExplainRequest(
            command: command,
            workdir: workdir,
            scripts: scripts.isEmpty ? nil : scripts,
            uninspectedScripts: uninspectedScripts
        )
    }

    /// 确认条风险上下文（仅需确认时存在）。
    var riskContext: ShellRiskContext? {
        guard needsConfirmation else { return nil }
        return ShellRiskContext(
            request: explainRequest,
            riskFloor: riskFloor,
            uninspectedScripts: uninspectedScripts
        )
    }
}

/// 文件系统/校验闭包注入（默认走真实实现；测试可包一层计数/失败注入）。
nonisolated struct ShellPlanEnvironment: Sendable {
    var resolve: @Sendable (String) -> String
    var fileExists: @Sendable (String) -> Bool
    var isDirectory: @Sendable (String) -> Bool
    var isRegularFile: @Sendable (String) -> Bool
    var isExecutableFile: @Sendable (String) -> Bool
    /// 忽略全局全信任的目录授权判定；全信任由 `makePlan(fullTrust:)` 的入参统一决定。
    var isAuthorized: @Sendable (String) -> Bool
    var sensitiveCheck: @Sendable (String) -> String?
    var isHardBlocked: @Sendable (String) -> Bool
    var defaultWorkdir: @Sendable () -> String
    var validateAuthorizedEntry: @Sendable (CommandAuthorizationEntry) -> CommandAuthorizationEntryStatus
    var readFileBounded: @Sendable (String, Int) -> Data?

    static let live = ShellPlanEnvironment(
        resolve: { FsPath.resolve($0) },
        fileExists: { FileManager.default.fileExists(atPath: $0) },
        isDirectory: { path in
            var isDir: ObjCBool = false
            return FileManager.default.fileExists(atPath: path, isDirectory: &isDir) && isDir.boolValue
        },
        isRegularFile: { path in
            guard let attrs = try? FileManager.default.attributesOfItem(atPath: path) else { return false }
            return (attrs[.type] as? FileAttributeType) == .typeRegular
        },
        isExecutableFile: { FileManager.default.isExecutableFile(atPath: $0) },
        isAuthorized: { DirectoryAuthorizationManager.shared.isAuthorizedIgnoringFullTrust($0) },
        sensitiveCheck: { SensitiveFileBlocker.check($0) },
        isHardBlocked: { SensitiveFileBlocker.isHardBlocked($0) },
        defaultWorkdir: {
            AgentWorkspace.ensureExists()
            return AgentWorkspace.rootPath
        },
        validateAuthorizedEntry: { CommandAuthorizationCore.entryStatus($0) },
        readFileBounded: { CommandAuthorizationCore.boundedRead(path: $0, maxBytes: $1) }
    )
}

/// 命令策略入口：单次评估整条命令 → `ShellCallPlan`（不改全局状态，可在任意线程调用）。
nonisolated enum ShellCommandPolicy {

    static func makePlan(
        command: String,
        workdir: String?,
        fullTrust: Bool,
        authorizationSnapshot: [CommandAuthorizationEntry],
        scope: ShellScope = .full,
        environment: ShellPlanEnvironment = .live
    ) -> ShellCallPlan {
        let trimmed = command.trimmingCharacters(in: .whitespacesAndNewlines)
        let baseWorkdir: String
        if let raw = workdir?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty {
            baseWorkdir = environment.resolve(raw)
        } else {
            baseWorkdir = environment.resolve(environment.defaultWorkdir())
        }

        func failed(
            _ reason: String,
            stages: [ShellStagePlan] = [],
            riskFloor: ShellRiskLevel = .medium,
            scripts: [ShellExplainScript] = [],
            uninspected: Int = 0
        ) -> ShellCallPlan {
            ShellCallPlan(
                command: trimmed,
                workdir: baseWorkdir,
                scope: scope,
                stages: stages,
                blockedReason: reason,
                riskLevel: 4,
                mandatory: false,
                riskFloor: riskFloor,
                scripts: scripts,
                uninspectedScripts: uninspected
            )
        }

        guard !trimmed.isEmpty else {
            return failed("缺少 command 参数")
        }
        guard environment.isDirectory(baseWorkdir) else {
            return failed("工作目录不存在或不是目录：\(baseWorkdir)")
        }
        guard !environment.isHardBlocked(baseWorkdir) else {
            return failed("工作目录位于高危路径，已拒绝：\(baseWorkdir)")
        }
        if !fullTrust, !environment.isAuthorized(baseWorkdir) {
            let dirs = DirectoryAuthorizationManager.shared.permanentDirs
            let hint = dirs.isEmpty
                ? "当前没有已授权目录，请先在「设置 → 文件访问授权」添加。"
                : "当前已授权目录：\(dirs.joined(separator: "、"))。请用其中之一作为 workdir。"
            return failed("工作目录未授权：\(baseWorkdir)。\(hint)")
        }

        let rawStages: [ShellStage]
        do {
            rawStages = try ShellCommandParser.split(trimmed)
        } catch let failure as ShellParseFailure {
            return failed(failure.message)
        } catch {
            return failed("命令解析失败")
        }

        var stages: [ShellStagePlan] = []
        stages.reserveCapacity(rawStages.count)

        for stage in rawStages {
            let argv = stage.argv
            guard let rawExec = argv.first, !rawExec.isEmpty else {
                return failed("空命令", stages: stages)
            }
            guard let resolvedInfo = ShellCommandParser.resolveExecutableForPlan(
                rawExec, workdir: baseWorkdir, environment: environment) else {
                if scope == .peek {
                    return failed(ShellCommandParser.peekUnavailableReason(rawExec), stages: stages)
                }
                if rawExec.hasPrefix("/"),
                   let entry = authorizationSnapshot.first(where: { $0.path == environment.resolve(rawExec) }) {
                    return failed(
                        "授权命令已变更或缺失，请在「本地命令授权」重新授权：\(entry.path)",
                        stages: stages)
                }
                return failed(unauthorizedMessage(rawExec), stages: stages)
            }
            let resolved = resolvedInfo.path
            let inTrusted = resolvedInfo.inTrustedDir
            let base = (resolved as NSString).lastPathComponent.lowercased()

            if scope == .peek {
                guard inTrusted else {
                    return failed(ShellCommandParser.peekUnavailableReason(rawExec), stages: stages)
                }
                switch ShellCommandParser.classifyPeek(
                    base: base, argv: argv, workdir: baseWorkdir,
                    fullTrust: fullTrust, environment: environment) {
                case .allow:
                    stages.append(ShellStagePlan(
                        argv: argv, connector: stage.connector,
                        executablePath: resolved, classification: .builtinAllow, expectedSHA256: nil))
                case .deny(let reason):
                    return failed(reason, stages: stages)
                case .l4:
                    return failed(ShellCommandParser.peekUnavailableReason(rawExec), stages: stages)
                }
                continue
            }

            var classification: ShellStageClass?
            var expectedSHA: String?

            if inTrusted {
                if argv.count == 2, argv[1] == "--version" || argv[1] == "-V",
                   ShellCommandParser.isWhitelistedName(base),
                   !ShellCommandParser.isHighRiskBasename(base) {
                    classification = .builtinAllow
                } else if base == "git" {
                    switch ShellCommandParser.classifyGit(
                        Array(argv.dropFirst()), fullTrust: fullTrust, workdir: baseWorkdir) {
                    case .allow:
                        classification = .builtinAllow
                    case .l4:
                        classification = .builtinL4
                    case .deny(let reason):
                        return failed(reason, stages: stages)
                    }
                } else if ShellCommandParser.allowCommands.contains(base) {
                    if let reason = ShellCommandParser.allowFormBlockedReason(base: base, argv: argv) {
                        return failed(reason, stages: stages)
                    }
                    if let reason = ShellCommandParser.pathBlockedReason(
                        argv: argv, workdir: baseWorkdir, forWrite: false,
                        fullTrust: fullTrust, environment: environment) {
                        return failed(reason, stages: stages)
                    }
                    classification = .builtinAllow
                } else if ShellCommandParser.l4Commands.contains(base) {
                    if let reason = ShellCommandParser.l4FormBlockedReason(base: base, argv: argv) {
                        return failed(reason, stages: stages)
                    }
                    let forWrite = !ShellCommandParser.l4ReadOnly.contains(base)
                    if let reason = ShellCommandParser.pathBlockedReason(
                        argv: argv, workdir: baseWorkdir, forWrite: forWrite,
                        fullTrust: fullTrust, environment: environment) {
                        return failed(reason, stages: stages)
                    }
                    classification = .builtinL4
                }
            }

            if classification == nil {
                if ShellCommandParser.isHighRiskBasename(base) {
                    // 高危命令的路径参数按写（保守）校验：未授权父目录/灾难目录/敏感文件都拒
                    if let reason = ShellCommandParser.pathBlockedReason(
                        argv: argv, workdir: baseWorkdir, forWrite: true,
                        fullTrust: fullTrust, environment: environment) {
                        return failed(reason, stages: stages)
                    }
                    classification = .highRisk
                } else if let entry = authorizationSnapshot.first(where: { $0.path == resolved }) {
                    let status = environment.validateAuthorizedEntry(entry)
                    guard status == .valid else {
                        return failed(
                            "授权命令已变更或缺失，请在「本地命令授权」重新授权：\(entry.path)",
                            stages: stages)
                    }
                    if let reason = ShellCommandParser.pathBlockedReason(
                        argv: argv, workdir: baseWorkdir, forWrite: true,
                        fullTrust: fullTrust, environment: environment) {
                        return failed(reason, stages: stages)
                    }
                    classification = .authorized
                    expectedSHA = entry.sha256
                } else {
                    return failed(unauthorizedMessage(resolved), stages: stages)
                }
            }

            stages.append(ShellStagePlan(
                argv: argv,
                connector: stage.connector,
                executablePath: resolved,
                classification: classification!,
                expectedSHA256: expectedSHA
            ))
        }

        guard !stages.isEmpty else {
            return failed("空命令")
        }

        let isHighRisk = stages.contains { $0.classification == .highRisk }
        let hasL4 = stages.contains { $0.classification == .builtinL4 }
        var scripts: [ShellExplainScript] = []
        var uninspected = 0

        if isHighRisk {
            let collection = ShellScriptCollector.collect(
                stages: stages, workdir: baseWorkdir, fullTrust: fullTrust, environment: environment)
            scripts = collection.scripts
            uninspected = collection.uninspectedScripts
            let inline = ShellDangerScanner.inlineCodeArguments(stages: stages.map {
                ShellStage(argv: $0.argv, connector: $0.connector)
            })
            var texts = [trimmed]
            texts.append(contentsOf: inline)
            texts.append(contentsOf: scripts.map(\.content))
            if let danger = ShellDangerScanner.dangerReason(in: texts) {
                return failed(danger, stages: stages, riskFloor: .high, scripts: scripts, uninspected: uninspected)
            }
        }

        var floor: ShellRiskLevel = .low
        if isHighRisk {
            floor = .high
        } else if hasL4 {
            floor = .medium
        }
        if uninspected > 0 { floor = .high }

        return ShellCallPlan(
            command: trimmed,
            workdir: baseWorkdir,
            scope: scope,
            stages: stages,
            blockedReason: nil,
            riskLevel: (isHighRisk || hasL4) ? 4 : 2,
            mandatory: isHighRisk,
            riskFloor: floor,
            scripts: scripts,
            uninspectedScripts: uninspected
        )
    }

    private static func unauthorizedMessage(_ target: String) -> String {
        "未授权命令：\(target)（如需长期使用，请在首页「更多 → 工具 → 本地命令授权」添加该可执行文件）"
    }
}

/// 执行前全 stage 最终复验（存在/属主/权限；授权档重算 hash 并复查 shebang 解释器）。
/// 纯逻辑放这里（FsCore 可测）；`ShellToolProvider.perform` 在启动任何子进程前调用。
nonisolated enum ShellPreflight {
    static func failure(stages: [ShellStagePlan]) -> String? {
        for stage in stages {
            if let err = CommandAuthorizationCore.executablePermissionError(stage.executablePath) {
                return "命令执行前校验失败：\(err)"
            }
            if stage.classification == .authorized {
                guard let expected = stage.expectedSHA256,
                      let actual = try? CommandAuthorizationCore.sha256Hex(fileAt: stage.executablePath) else {
                    return "授权命令已变更或缺失，请在「本地命令授权」重新授权：\(stage.executablePath)"
                }
                if actual.lowercased() != expected.lowercased() {
                    return "授权命令已变更或缺失，请在「本地命令授权」重新授权：\(stage.executablePath)"
                }
                if CommandAuthorizationCore.shebangError(ofFileAt: stage.executablePath) != nil {
                    return "授权命令已变更或缺失，请在「本地命令授权」重新授权：\(stage.executablePath)"
                }
            }
        }
        return nil
    }
}
#endif
