#if os(macOS)
import XCTest
@testable import FsCore

final class ShellCommandPolicyTests: XCTestCase {

    private var workdir = "/tmp"
    private var oldPermanentDirs: [String] = []
    private var oldTrust: Any?

    override func setUp() {
        super.setUp()
        oldPermanentDirs = DirectoryAuthorizationManager.shared.permanentDirs
        oldTrust = UserDefaults.standard.object(forKey: ToolTrustFlags.defaultsKey)
        UserDefaults.standard.removeObject(forKey: ToolTrustFlags.defaultsKey)
        DirectoryAuthorizationManager.shared.permanentDirs = []

        let dir = NSTemporaryDirectory() + "shellpolicy-\(UUID().uuidString)"
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        workdir = FsPath.resolve(dir)
        DirectoryAuthorizationManager.shared.permanentDirs = [workdir]
    }

    override func tearDown() {
        if let oldTrust {
            UserDefaults.standard.set(oldTrust, forKey: ToolTrustFlags.defaultsKey)
        } else {
            UserDefaults.standard.removeObject(forKey: ToolTrustFlags.defaultsKey)
        }
        DirectoryAuthorizationManager.shared.permanentDirs = oldPermanentDirs
        try? FileManager.default.removeItem(atPath: workdir)
        super.tearDown()
    }

    @discardableResult
    private func makeExecutable(_ name: String, in dir: String? = nil, content: String = "#!/bin/sh\nexit 0\n",
                                mode: Int = 0o755) -> String {
        let path = ((dir ?? workdir) as NSString).appendingPathComponent(name)
        try? FileManager.default.createDirectory(atPath: (path as NSString).deletingLastPathComponent,
                                                 withIntermediateDirectories: true)
        FileManager.default.createFile(atPath: path, contents: Data(content.utf8), attributes: nil)
        try? FileManager.default.setAttributes([.posixPermissions: mode], ofItemAtPath: path)
        return FsPath.resolve(path)
    }

    private func makeEntry(_ path: String, name: String? = nil) -> CommandAuthorizationEntry {
        let sha = (try? CommandAuthorizationCore.sha256Hex(fileAt: path)) ?? String(repeating: "0", count: 64)
        return CommandAuthorizationEntry(
            name: name ?? (path as NSString).lastPathComponent,
            path: path, usage: "", sha256: sha, createdAt: "2026-12-25T00:00:00Z")
    }

    private func plan(
        _ command: String,
        workdir: String? = nil,
        fullTrust: Bool = false,
        snapshot: [CommandAuthorizationEntry] = [],
        scope: ShellScope = .full,
        environment: ShellPlanEnvironment = .live
    ) -> ShellCallPlan {
        ShellCommandPolicy.makePlan(
            command: command, workdir: workdir ?? self.workdir, fullTrust: fullTrust,
            authorizationSnapshot: snapshot, scope: scope, environment: environment)
    }

    // MARK: - 内置 allow / l4

    func testBuiltinAllowAndL4KeepSemantics() {
        let allow = plan("ls -la")
        XCTAssertNil(allow.blockedReason)
        XCTAssertEqual(allow.riskLevel, 2)
        XCTAssertFalse(allow.mandatory)
        XCTAssertEqual(allow.riskFloor, .low)
        XCTAssertEqual(allow.stages.first?.classification, .builtinAllow)
        XCTAssertNil(allow.riskContext, "免确认命令不请求 Flash")

        let l4 = plan("rm -rf build")
        XCTAssertNil(l4.blockedReason)
        XCTAssertEqual(l4.riskLevel, 4)
        XCTAssertFalse(l4.mandatory, "内置 l4 不是 mandatory（保持全信任跳过语义）")
        XCTAssertEqual(l4.riskFloor, .medium)
        XCTAssertEqual(l4.stages.first?.classification, .builtinL4)
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: l4.riskLevel, isFileSystemTool: false,
                                                     fullTrust: false, mandatory: l4.mandatory), .hardened)

        let l4Trusted = plan("rm -rf build", fullTrust: true)
        XCTAssertNil(l4Trusted.blockedReason)
        XCTAssertFalse(l4Trusted.mandatory)
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: l4Trusted.riskLevel, isFileSystemTool: false,
                                                     fullTrust: true, mandatory: l4Trusted.mandatory), .none)

        XCTAssertNil(plan("ls --version").blockedReason)
        XCTAssertNil(plan("git --version").blockedReason)
        let gitWrite = plan("git commit -m x")
        XCTAssertNil(gitWrite.blockedReason)
        XCTAssertEqual(gitWrite.riskLevel, 4)
        XCTAssertFalse(gitWrite.mandatory)
        XCTAssertEqual(gitWrite.riskFloor, .medium)
    }

    // MARK: - 高危命令

    func testHighRiskClassificationAndMandatory() {
        let py = makeExecutable("python3")
        let p = plan("\(py) -c \"print(123)\"")
        XCTAssertNil(p.blockedReason)
        XCTAssertEqual(p.riskLevel, 4)
        XCTAssertTrue(p.mandatory)
        XCTAssertEqual(p.riskFloor, .high)
        XCTAssertEqual(p.stages.first?.classification, .highRisk)
        XCTAssertEqual(p.stages.first?.executablePath, py)
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: p.riskLevel, isFileSystemTool: false,
                                                     fullTrust: true, mandatory: p.mandatory), .hardened)
        XCTAssertNotNil(p.riskContext)
        XCTAssertEqual(p.explainRequest?.command, "\(py) -c \"print(123)\"")

        let py312 = makeExecutable("python3.12")
        XCTAssertEqual(plan("\(py312) --version").stages.first?.classification, .highRisk)

        for name in ["node", "npx", "uv", "uvx", "curl", "sh", "bash", "osascript",
                     "docker", "gh", "sqlite3", "tar", "vim"] {
            let path = makeExecutable(name)
            let pl = plan("\(path) --version")
            XCTAssertNil(pl.blockedReason, "\(name) 应可进入确认而不是拒绝")
            XCTAssertEqual(pl.riskLevel, 4, "\(name)")
            XCTAssertTrue(pl.mandatory, "\(name)")
            XCTAssertEqual(pl.stages.first?.classification, .highRisk, "\(name)")
        }

        // symlink 解析到真实文件名后判高危
        let link = (workdir as NSString).appendingPathComponent("mylink")
        try? FileManager.default.createSymbolicLink(atPath: link, withDestinationPath: py)
        let linked = plan("\(link) --version")
        XCTAssertEqual(linked.stages.first?.executablePath, py)
        XCTAssertEqual(linked.stages.first?.classification, .highRisk)

        // /bin/rm 是内置 l4 而不是高危
        let rm = plan("/bin/rm -rf build")
        XCTAssertNil(rm.blockedReason)
        XCTAssertFalse(rm.mandatory)
        XCTAssertEqual(rm.stages.first?.classification, .builtinL4)
    }

    func testUnauthorizedAndExternalPathsNotBuiltin() {
        let fakeLS = makeExecutable("ls")
        let p1 = plan("\(fakeLS) -la")
        XCTAssertNotNil(p1.blockedReason)
        XCTAssertTrue(p1.blockedReason?.contains("未授权命令") == true)
        XCTAssertTrue(p1.blockedReason?.contains("本地命令授权") == true)

        let fakeRM = makeExecutable("rm")
        XCTAssertTrue(plan("\(fakeRM) -rf x").blockedReason?.contains("未授权命令") == true)

        let fakeGit = makeExecutable("git")
        XCTAssertTrue(plan("\(fakeGit) status").blockedReason?.contains("未授权命令") == true)

        XCTAssertNotNil(plan("./ls").blockedReason)
        let unknown = makeExecutable("some-normal-tool")
        XCTAssertTrue(plan("\(unknown) --help").blockedReason?.contains("未授权命令") == true)
        XCTAssertNotNil(plan("nonexistent-command-xyz").blockedReason)
    }

    // MARK: - 授权自动档

    func testAuthorizedAutoTierAndValidation() throws {
        let tool = makeExecutable("vault-extract", content: "#!/bin/sh\necho extract\n")
        _ = makeExecutable("input.pdf", content: "pdf-bytes")
        let entry = makeEntry(tool)
        let p = plan("\(tool) input.pdf", snapshot: [entry])
        XCTAssertNil(p.blockedReason)
        XCTAssertEqual(p.riskLevel, 2)
        XCTAssertFalse(p.mandatory)
        XCTAssertEqual(p.stages.first?.classification, .authorized)
        XCTAssertEqual(p.stages.first?.expectedSHA256, entry.sha256)
        XCTAssertNil(p.riskContext, "授权自动档免确认、不请求 Flash")

        // 同 basename 不同目录（未授权精确匹配）→ 拒绝
        let otherDir = NSTemporaryDirectory() + "other-\(UUID().uuidString)"
        try FileManager.default.createDirectory(atPath: otherDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: otherDir) }
        let other = makeExecutable("vault-extract", in: otherDir)
        XCTAssertTrue(plan("\(other) input.pdf", snapshot: [entry]).blockedReason?.contains("未授权命令") == true)

        // 同目录前缀不同 basename → 未授权
        let suffix = makeExecutable("vault-extract2")
        XCTAssertTrue(plan("\(suffix) input.pdf", snapshot: [entry]).blockedReason?.contains("未授权命令") == true)

        // hash 变更 → 拒绝并提示重新授权
        try Data("#!/bin/sh\necho tampered\n".utf8).write(to: URL(fileURLWithPath: tool))
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: tool)
        let changed = plan("\(tool) input.pdf", snapshot: [entry])
        XCTAssertTrue(changed.blockedReason?.contains("授权命令已变更或缺失") == true)
        XCTAssertTrue(changed.blockedReason?.contains("重新授权") == true)

        // 权限异常（group 可写）
        let refreshed = makeEntry(tool)
        try FileManager.default.setAttributes([.posixPermissions: 0o775], ofItemAtPath: tool)
        XCTAssertTrue(plan("\(tool) input.pdf", snapshot: [refreshed]).blockedReason?.contains("重新授权") == true)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: tool)

        // 缺失
        let missingTool = makeExecutable("gone-tool")
        let missingEntry = makeEntry(missingTool)
        try FileManager.default.removeItem(atPath: missingTool)
        XCTAssertTrue(plan("\(missingTool)", snapshot: [missingEntry]).blockedReason?.contains("重新授权") == true)

        // 路径参数（forWrite 保守校验）：授权目录外已存在路径拒
        let outside = (NSTemporaryDirectory() as NSString).appendingPathComponent("outside-\(UUID().uuidString)")
        FileManager.default.createFile(atPath: outside, contents: Data("x".utf8))
        defer { try? FileManager.default.removeItem(atPath: outside) }
        XCTAssertTrue(plan("\(tool) \(outside)", snapshot: [refreshed]).blockedReason?.contains("不在已授权目录") == true)
        // 不存在的目标父目录未授权/系统目录 → 拒
        XCTAssertNotNil(plan("\(tool) /etc/newfile-\(UUID().uuidString)", snapshot: [refreshed]).blockedReason)
    }

    func testHighRiskTakesPriorityOverResidualAuthorization() {
        let py = makeExecutable("python3")
        let residual = makeEntry(py)
        let p = plan("\(py) -c \"print(123)\"", snapshot: [residual])
        XCTAssertNil(p.blockedReason)
        XCTAssertEqual(p.stages.first?.classification, .highRisk)
        XCTAssertTrue(p.mandatory)
        XCTAssertNil(p.stages.first?.expectedSHA256)
    }

    // MARK: - 多段 / 全信任 / 风险下限

    func testMultiStageAggregation() {
        let py = makeExecutable("python3")
        let mixed = plan("ls | \(py) -c \"print(1)\"")
        XCTAssertNil(mixed.blockedReason)
        XCTAssertEqual(mixed.riskLevel, 4)
        XCTAssertTrue(mixed.mandatory)
        XCTAssertEqual(mixed.riskFloor, .high)
        XCTAssertEqual(mixed.stages.count, 2)

        let unknown = makeExecutable("some-normal-tool")
        let denied = plan("ls && \(unknown)")
        XCTAssertNotNil(denied.blockedReason, "任一段被拒 → 整条拒")

        let l4 = plan("rm -rf build && ls")
        XCTAssertNil(l4.blockedReason)
        XCTAssertEqual(l4.riskLevel, 4)
        XCTAssertFalse(l4.mandatory)
        XCTAssertEqual(l4.riskFloor, .medium)
    }

    func testHighRiskMandatoryUnderFullTrustAndScanRejects() {
        let py = makeExecutable("python3")
        let p = plan("\(py) -c \"print(1)\"", fullTrust: true)
        XCTAssertNil(p.blockedReason)
        XCTAssertTrue(p.mandatory)
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: p.riskLevel, isFileSystemTool: false,
                                                     fullTrust: true, mandatory: p.mandatory), .hardened)

        let danger = plan("\(py) -c \"import shutil; shutil.rmtree('/')\"")
        XCTAssertNotNil(danger.blockedReason, "灾难脚本模式直接拒绝（不弹确认）")
        XCTAssertTrue(danger.blockedReason?.contains("灾难脚本模式") == true)

        let shellDanger = plan("sh -c 'rm -rf /'")
        XCTAssertNotNil(shellDanger.blockedReason)
        XCTAssertTrue(shellDanger.blockedReason?.contains("灾难脚本模式") == true)
    }

    func testRiskFloorAndHintState() {
        let py = makeExecutable("python3")
        let withoutScript = plan("\(py) -c \"print(1)\"")
        XCTAssertEqual(withoutScript.riskFloor, .high)

        let withMissingScript = plan("\(py) missing-script.py")
        XCTAssertNil(withMissingScript.blockedReason)
        XCTAssertEqual(withMissingScript.uninspectedScripts, 1)
        XCTAssertEqual(withMissingScript.riskFloor, .high)
        XCTAssertEqual(withMissingScript.explainRequest?.uninspectedScripts, 1)

        let l4 = plan("rm -rf build")
        XCTAssertEqual(l4.riskFloor, .medium)

        let highResult = ShellExplainResult(summary: "s", risk: .high, reasons: ["r"])
        let lowResult = ShellExplainResult(summary: "s", risk: .low, reasons: [])
        XCTAssertEqual(ShellRiskHintState.ready(highResult).effectiveRisk(floor: .medium), .high)
        XCTAssertEqual(ShellRiskHintState.ready(lowResult).effectiveRisk(floor: .high), .high)
        XCTAssertEqual(ShellRiskHintState.ready(lowResult).effectiveRisk(floor: .medium), .medium)
        XCTAssertEqual(ShellRiskHintState.loading.effectiveRisk(floor: .medium), .medium)
        XCTAssertEqual(ShellRiskHintState.failed.effectiveRisk(floor: .high), .high)

        // 超过 4000 字符不请求 Flash（但确认条仍有风险下限）
        let longCommand = "\(py) -c \"print(1)\" " + String(repeating: "a", count: 4000)
        let long = plan(longCommand)
        XCTAssertNil(long.explainRequest)
        XCTAssertEqual(long.riskContext?.request, nil)
        XCTAssertEqual(long.riskContext?.riskFloor, .high)
    }

    // MARK: - 路径 / 灾难守卫 / 敏感硬拦

    func testCatastrophicPathGuardAlwaysOnWithoutFullTrust() {
        let home = NSHomeDirectory()
        DirectoryAuthorizationManager.shared.permanentDirs = [workdir, "/", home, home + "/Documents"]

        let root = plan("rm -rf /", fullTrust: false)
        XCTAssertNotNil(root.blockedReason, "授权了 / 也不能 rm -rf /（不需全信任）")
        let homePlan = plan("rm -rf ~", fullTrust: false)
        XCTAssertNotNil(homePlan.blockedReason, "授权了 ~ 也不能 rm -rf ~")
        XCTAssertNotNil(plan("rm -rf ~/Documents", fullTrust: false).blockedReason)

        // git 写灾难 workdir 无条件拒绝（fullTrust=false）
        let gitClean = plan("git clean -fdx", workdir: home, fullTrust: false)
        XCTAssertTrue(gitClean.blockedReason?.contains("git 写操作已拒绝") == true)
        XCTAssertNil(plan("git status", workdir: home, fullTrust: false).blockedReason)

        // cp 单文件进 ~/Documents 仍允许
        _ = makeExecutable("file.txt", content: "x")
        let cp = plan("cp file.txt ~/Documents", fullTrust: false)
        XCTAssertNil(cp.blockedReason)
        XCTAssertEqual(cp.riskLevel, 4)
        XCTAssertFalse(cp.mandatory)

        // 高危命令指向不存在的 LaunchAgents 目标：硬拒
        let py = makeExecutable("python3")
        let launch = plan("\(py) -c \"x\" ~/Library/LaunchAgents/x.plist", fullTrust: false)
        XCTAssertNotNil(launch.blockedReason)
        XCTAssertTrue(launch.blockedReason?.contains("BLOCKED") == true
                      || launch.blockedReason?.contains("硬性拦截") == true)

        // SensitiveFileBlocker 硬拦 shell/mcp 数据根与 LaunchAgents/LaunchDaemons
        let shellDir = CommandAuthorizationCore.shellDirectoryURL.path
        let dataRoot = CommandAuthorizationCore.dataRootURL.path
        XCTAssertTrue(SensitiveFileBlocker.isHardBlocked(shellDir))
        XCTAssertTrue(SensitiveFileBlocker.isHardBlocked(shellDir + "/commands.json"))
        XCTAssertTrue(SensitiveFileBlocker.isHardBlocked(dataRoot + "/mcp/servers.json"))
        XCTAssertTrue(SensitiveFileBlocker.isHardBlocked(home + "/Library/LaunchAgents/x.plist"))
        XCTAssertTrue(SensitiveFileBlocker.isHardBlocked(home + "/Library/LaunchDaemons/x.plist"))
        XCTAssertTrue(SensitiveFileBlocker.isProtectedWriteTarget(shellDir + "/commands.json"))
        XCTAssertFalse(SensitiveFileBlocker.hardBlockedDisplayPaths.contains { $0.contains("/shell") || $0.contains("/mcp") })
    }

    func testPeekScopeTrustedOnlyAndNoHighRiskOrAuthorizedEscape() {
        XCTAssertNil(plan("ls -la", scope: .peek).blockedReason)
        XCTAssertEqual(plan("ls -la", scope: .peek).riskLevel, 2)

        let fakeLS = makeExecutable("ls")
        XCTAssertNotNil(plan("\(fakeLS) -la", scope: .peek).blockedReason, "trusted 外同名程序不能冒充 peek")
        XCTAssertNotNil(plan("\(fakeLS) --version", scope: .peek).blockedReason)

        let py = makeExecutable("python3")
        XCTAssertNotNil(plan("\(py) --version", scope: .peek).blockedReason, "peek 不走高危确认，直接拒")
        let tool = makeExecutable("vault-extract")
        let entry = makeEntry(tool)
        XCTAssertNotNil(plan("\(tool)", snapshot: [entry], scope: .peek).blockedReason, "授权命令不可通过 peek 执行")

        XCTAssertNil(plan("git status", scope: .peek).blockedReason)
        XCTAssertNotNil(plan("git commit -m x", scope: .peek).blockedReason)
    }

    func testPlanSnapshotDoesNotReevaluate() {
        final class Counter: @unchecked Sendable {
            private let lock = NSLock()
            private var n = 0
            func bump() { lock.lock(); n += 1; lock.unlock() }
            var value: Int { lock.lock(); defer { lock.unlock() }; return n }
        }
        let counter = Counter()
        var env = ShellPlanEnvironment.live
        let baseResolve = env.resolve
        env.resolve = { path in
            counter.bump()
            return baseResolve(path)
        }
        let p = ShellCommandPolicy.makePlan(
            command: "ls && pwd", workdir: workdir, fullTrust: false,
            authorizationSnapshot: [], scope: .full, environment: env)
        XCTAssertNil(p.blockedReason)
        let afterBuild = counter.value
        XCTAssertGreaterThan(afterBuild, 0)
        for _ in 0..<10 {
            _ = p.blockedReason
            _ = p.riskLevel
            _ = p.mandatory
            _ = p.riskFloor
            _ = p.needsConfirmation
            _ = p.isHighRisk
            _ = p.explainRequest
            _ = p.riskContext
            _ = p.rawStages
        }
        XCTAssertEqual(counter.value, afterBuild, "读 plan 字段不应再次解析/评估")
    }

    // MARK: - 执行前复验（ShellPreflight）

    func testPreflightValidAuthorizedStagePasses() throws {
        let tool = makeExecutable("vault-extract", content: "#!/bin/sh\necho v1\n")
        let entry = makeEntry(tool)
        let plan = plan("\(tool) --help", snapshot: [entry])
        XCTAssertNil(plan.blockedReason)
        XCTAssertNil(ShellPreflight.failure(stages: plan.stages))

        // 防护：执行前文件被篡改 → 任一失败整条拒（调用方在 spawn 之前返回，不会启动任何 stage）
        try Data("#!/bin/sh\necho tampered\n".utf8).write(to: URL(fileURLWithPath: tool))
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: tool)
        let failure = ShellPreflight.failure(stages: plan.stages)
        XCTAssertTrue(failure?.contains("授权命令已变更或缺失") == true, "got \(failure ?? "nil")")
        XCTAssertTrue(failure?.contains("重新授权") == true)
    }

    func testPreflightMissingExpectedHashAndPermissionUnsafeFail() {
        let tool = makeExecutable("vault-extract")
        // 缺少 expectedSHA256（构造异常/旧计划）必须拒，不能跳过 hash 校验
        let noHash = ShellCallPlan(
            command: tool, workdir: workdir, scope: .full,
            stages: [ShellStagePlan(argv: [tool], connector: .first, executablePath: tool,
                                    classification: .authorized, expectedSHA256: nil)],
            blockedReason: nil, riskLevel: 2, mandatory: false, riskFloor: .low,
            scripts: [], uninspectedScripts: 0)
        XCTAssertTrue(ShellPreflight.failure(stages: noHash.stages)?.contains("授权命令已变更或缺失") == true)

        // group/other 可写（权限不安全）→ 拒
        let entry = makeEntry(tool)
        let validStage = ShellStagePlan(argv: [tool], connector: .first, executablePath: tool,
                                        classification: .authorized, expectedSHA256: entry.sha256)
        XCTAssertNil(ShellPreflight.failure(stages: [validStage]))
        try? FileManager.default.setAttributes([.posixPermissions: 0o775], ofItemAtPath: tool)
        XCTAssertTrue(ShellPreflight.failure(stages: [validStage])?.contains("命令执行前校验失败") == true)
        try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: tool)

        // 多阶段：首段正常、第二段授权文件变更 → 整条拒（启动前统一复验）
        let second = makeExecutable("second-tool", content: "#!/bin/sh\necho s\n")
        let secondEntry = makeEntry(second)
        let firstStage = ShellStagePlan(argv: [tool], connector: .first, executablePath: tool,
                                        classification: .authorized, expectedSHA256: entry.sha256)
        let secondStage = ShellStagePlan(argv: [second], connector: .and, executablePath: second,
                                         classification: .authorized, expectedSHA256: secondEntry.sha256)
        XCTAssertNil(ShellPreflight.failure(stages: [firstStage, secondStage]))
        try? Data("#!/bin/sh\necho changed\n".utf8).write(to: URL(fileURLWithPath: second))
        try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: second)
        let multiFailure = ShellPreflight.failure(stages: [firstStage, secondStage])
        XCTAssertTrue(multiFailure?.contains(second) == true, "应定位到第二段：\(multiFailure ?? "nil")")
    }

    func testSingleEvaluationAuthorizedValidationCountedOnce() {
        final class Counter: @unchecked Sendable {
            private let lock = NSLock()
            private var n = 0
            func bump() { lock.lock(); n += 1; lock.unlock() }
            var value: Int { lock.lock(); defer { lock.unlock() }; return n }
        }
        let counter = Counter()
        let tool = makeExecutable("vault-extract")
        let entry = makeEntry(tool)
        var env = ShellPlanEnvironment.live
        let baseValidate = env.validateAuthorizedEntry
        env.validateAuthorizedEntry = { entry in
            counter.bump()
            return baseValidate(entry)
        }
        let p = ShellCommandPolicy.makePlan(
            command: "\(tool) && \(tool)", workdir: workdir, fullTrust: false,
            authorizationSnapshot: [entry], scope: .full, environment: env)
        XCTAssertNil(p.blockedReason)
        XCTAssertEqual(counter.value, 2, "两段各校验一次")
        for _ in 0..<10 {
            _ = p.blockedReason
            _ = p.riskLevel
            _ = p.riskContext
            _ = p.rawStages
        }
        XCTAssertEqual(counter.value, 2, "读取计划字段不应重新评估/重新校验")
    }

    func testDirectoryAuthorizationComponentBoundaryAndSymlink() throws {
        let base = NSTemporaryDirectory() + "dirauth-\(UUID().uuidString)"
        let docs = (base as NSString).appendingPathComponent("Documents")
        let evil = (base as NSString).appendingPathComponent("Documents-evil")
        try FileManager.default.createDirectory(atPath: docs, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(atPath: evil, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: base) }

        DirectoryAuthorizationManager.shared.permanentDirs = [FsPath.resolve(docs)]
        let docsResolved = FsPath.resolve(docs)
        XCTAssertTrue(DirectoryAuthorizationManager.shared.isAuthorized(docsResolved + "/file.txt"))
        XCTAssertFalse(DirectoryAuthorizationManager.shared.isAuthorized(FsPath.resolve(evil) + "/file.txt"),
                       "兄弟前缀目录不能因字符串前缀被放行")

        let link = (FsPath.resolve(base) as NSString).appendingPathComponent("link")
        try FileManager.default.createSymbolicLink(atPath: link, withDestinationPath: evil)
        XCTAssertFalse(DirectoryAuthorizationManager.shared.isAuthorized(link + "/file.txt"),
                       "symlink 跳出授权目录必须拒绝")
    }
}
#endif
