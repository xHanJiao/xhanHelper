#if os(macOS)
import XCTest
@testable import FsCore

final class CommandAuthorizationCoreTests: XCTestCase {

    private var root = "/tmp"
    private var storeRoot: URL!

    override func setUp() {
        super.setUp()
        let dir = NSTemporaryDirectory() + "cmdauth-\(UUID().uuidString)"
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        root = FsPath.resolve(dir)
        storeRoot = URL(fileURLWithPath: NSTemporaryDirectory())
            .appendingPathComponent("cmdauth-store-\(UUID().uuidString)", isDirectory: true)
    }

    override func tearDown() {
        try? FileManager.default.removeItem(atPath: root)
        try? FileManager.default.removeItem(at: storeRoot)
        super.tearDown()
    }

    @discardableResult
    private func makeExecutable(_ name: String, content: String = "#!/bin/sh\necho hi\n", mode: Int = 0o755) -> String {
        let path = (root as NSString).appendingPathComponent(name)
        try? FileManager.default.createDirectory(atPath: (path as NSString).deletingLastPathComponent,
                                                 withIntermediateDirectories: true)
        FileManager.default.createFile(atPath: path, contents: Data(content.utf8), attributes: nil)
        try? FileManager.default.setAttributes([.posixPermissions: mode], ofItemAtPath: path)
        return FsPath.resolve(path)
    }

    // MARK: - hash

    func testSHA256KnownVector() {
        XCTAssertEqual(CommandAuthorizationCore.sha256Hex(data: Data("abc".utf8)),
                       "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
        XCTAssertTrue(CommandAuthorizationCore.isValidSHA256(String(repeating: "a", count: 64)))
        XCTAssertFalse(CommandAuthorizationCore.isValidSHA256(String(repeating: "a", count: 63)))
        XCTAssertFalse(CommandAuthorizationCore.isValidSHA256(String(repeating: "z", count: 64)))
    }

    func testSHA256FileMatchesData() throws {
        let path = makeExecutable("tool")
        let content = try Data(contentsOf: URL(fileURLWithPath: path))
        XCTAssertEqual(try CommandAuthorizationCore.sha256Hex(fileAt: path),
                       CommandAuthorizationCore.sha256Hex(data: content))
    }

    // MARK: - 权限校验

    func testExecutablePermissionChecks() {
        let ok = makeExecutable("ok-tool")
        XCTAssertNil(CommandAuthorizationCore.executablePermissionError(ok))
        XCTAssertNotNil(CommandAuthorizationCore.executablePermissionError(root + "/missing-tool"))

        let nonExec = makeExecutable("not-exec", mode: 0o644)
        XCTAssertNotNil(CommandAuthorizationCore.executablePermissionError(nonExec))

        let groupWritable = makeExecutable("group-writable", mode: 0o775)
        XCTAssertNotNil(CommandAuthorizationCore.executablePermissionError(groupWritable))

        let dir = (root as NSString).appendingPathComponent("adir")
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        XCTAssertNotNil(CommandAuthorizationCore.executablePermissionError(dir))
    }

    func testShebangInterpreterPermissions() {
        let interpreter = makeExecutable("interp")
        let script = makeExecutable("script", content: "#!\(interpreter)\necho hi\n")
        XCTAssertNil(CommandAuthorizationCore.shebangError(ofFileAt: script))

        try? FileManager.default.setAttributes([.posixPermissions: 0o775], ofItemAtPath: interpreter)
        XCTAssertNotNil(CommandAuthorizationCore.shebangError(ofFileAt: script))
        try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: interpreter)

        // 解释器缺失
        let badScript = makeExecutable("bad-script", content: "#!/no/such/interpreter\necho hi\n")
        XCTAssertNotNil(CommandAuthorizationCore.shebangError(ofFileAt: badScript))
        // env 解释器缺失 / 空 env：不能 fail-open 跳过解释器校验
        let envMissing = makeExecutable("env-missing", content: "#!/usr/bin/env xhan-no-such-interp\necho hi\n")
        XCTAssertEqual(CommandAuthorizationCore.shebangResolution(ofFileAt: envMissing),
                       .unresolved("无法解析脚本解释器：xhan-no-such-interp"))
        XCTAssertNotNil(CommandAuthorizationCore.shebangError(ofFileAt: envMissing))
        let envSh = makeExecutable("env-sh", content: "#!/usr/bin/env sh\necho hi\n")
        XCTAssertNil(CommandAuthorizationCore.shebangError(ofFileAt: envSh))
        let envEmpty = makeExecutable("env-empty", content: "#!/usr/bin/env\n")
        XCTAssertNotNil(CommandAuthorizationCore.shebangError(ofFileAt: envEmpty))
        // 非 shebang 文件无解释器
        let plain = makeExecutable("plain", content: "echo hi\n")
        XCTAssertNil(CommandAuthorizationCore.shebangError(ofFileAt: plain))
    }

    // MARK: - makeEntry / 校验

    func testMakeEntryDefaultsAndNormalization() throws {
        let tool = makeExecutable("vault-extract", content: "#!/bin/sh\necho extract\n")
        let entry = try CommandAuthorizationCore.makeEntry(
            path: tool, name: nil, usage: "line1\nline2\tline3", existing: [])
        XCTAssertEqual(entry.path, tool)
        XCTAssertEqual(entry.name, "vault-extract")
        XCTAssertEqual(entry.usage, "line1 line2 line3")
        XCTAssertEqual(entry.sha256, try CommandAuthorizationCore.sha256Hex(fileAt: tool))
        XCTAssertFalse(entry.createdAt.isEmpty)

        let longName = String(repeating: "名", count: 60)
        let longUsage = String(repeating: "用", count: 600)
        let entry2 = try CommandAuthorizationCore.makeEntry(
            path: tool, name: longName, usage: longUsage, existing: [])
        XCTAssertEqual(entry2.name.count, CommandAuthorizationCore.nameMaxRunes)
        XCTAssertEqual(entry2.usage.count, CommandAuthorizationCore.usageMaxRunes)

        // 控制字符 / ANSI 转义不能进入名称或说明（会进模型 schema / notice）
        let entry3 = try CommandAuthorizationCore.makeEntry(
            path: tool, name: "bad\u{1B}[31m\nname\u{1B}[0m", usage: "a\u{1B}[32mb\nc\td\u{07}", existing: [])
        XCTAssertEqual(entry3.name, "bad name")
        XCTAssertEqual(entry3.usage, "ab c d")
        XCTAssertFalse(entry3.name.contains("\u{1B}") || entry3.name.contains("\n"))
        XCTAssertFalse(entry3.usage.contains("\u{1B}") || entry3.usage.contains("\u{07}") || entry3.usage.contains("\n"))
    }

    func testMakeEntryResolvesSymlinkToRealPath() throws {
        let tool = makeExecutable("real-tool")
        let link = (root as NSString).appendingPathComponent("link-tool")
        try FileManager.default.createSymbolicLink(atPath: link, withDestinationPath: tool)
        let entry = try CommandAuthorizationCore.makeEntry(path: link, name: nil, usage: "", existing: [])
        XCTAssertEqual(entry.path, tool)
    }

    func testMakeEntryRejectsUnsafeOrInvalidTargets() {
        let ok = makeExecutable("mytool")
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: "relative/tool", name: nil, usage: "", existing: [])) { error in
            guard case CommandAuthorizationError.invalidPath = error else { return XCTFail("want invalidPath, got \(error)") }
        }
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: root + "/missing", name: nil, usage: "", existing: []))
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: makeExecutable("nonexec", mode: 0o644), name: nil, usage: "", existing: [])) { error in
            guard case CommandAuthorizationError.notExecutable = error else { return XCTFail("want notExecutable, got \(error)") }
        }
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: makeExecutable("gw", mode: 0o775), name: nil, usage: "", existing: [])) { error in
            guard case CommandAuthorizationError.permissionUnsafe = error else { return XCTFail("want permissionUnsafe, got \(error)") }
        }
        // 高危 / 内置 basename
        let high = makeExecutable("python3.12")
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: high, name: nil, usage: "", existing: [])) { error in
            guard case CommandAuthorizationError.highRiskCommand = error else { return XCTFail("want highRiskCommand, got \(error)") }
        }
        let builtin = makeExecutable("ls")
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: builtin, name: nil, usage: "", existing: [])) { error in
            guard case CommandAuthorizationError.builtinCommand = error else { return XCTFail("want builtinCommand, got \(error)") }
        }
        // 重复路径
        let existing = [CommandAuthorizationEntry(name: "mytool", path: ok, usage: "", sha256: String(repeating: "a", count: 64), createdAt: "t")]
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: ok, name: nil, usage: "", existing: existing)) { error in
            guard case CommandAuthorizationError.duplicate = error else { return XCTFail("want duplicate, got \(error)") }
        }
        // 上限 50
        let full = (0..<50).map {
            CommandAuthorizationEntry(name: "t\($0)", path: "/nonexistent/\($0)", usage: "",
                                      sha256: String(repeating: "a", count: 64), createdAt: "t")
        }
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: makeExecutable("one-more"), name: nil, usage: "", existing: full)) { error in
            guard case CommandAuthorizationError.limitReached = error else { return XCTFail("want limitReached, got \(error)") }
        }
        // 授权配置自身不可作为授权目标（硬拦目录）
        let configTarget = CommandAuthorizationCore.shellDirectoryURL.appendingPathComponent("commands.json").path
        XCTAssertThrowsError(try CommandAuthorizationCore.makeEntry(path: configTarget, name: nil, usage: "", existing: [])) { error in
            guard case CommandAuthorizationError.invalidPath(let msg) = error, msg.contains("硬拦") else {
                return XCTFail("want hard-blocked invalidPath, got \(error)")
            }
        }
    }

    func testLoadedEntrySanitize() {
        let valid = CommandAuthorizationEntry(
            name: " tool\u{1B}[31m\nx ", path: "/tmp/mytool", usage: "a\nb\u{1B}[0m",
            sha256: String(repeating: "A", count: 64), createdAt: "t")
        let sanitized = CommandAuthorizationCore.sanitizeLoadedEntry(valid)
        XCTAssertEqual(sanitized?.name, "tool x")
        XCTAssertEqual(sanitized?.usage, "a b")
        XCTAssertEqual(sanitized?.sha256, String(repeating: "a", count: 64))
        // 路径含控制字符/换行：手工改配置也不能注入
        let badPath = CommandAuthorizationEntry(
            name: "x", path: "/tmp/my\ntool", usage: "",
            sha256: String(repeating: "a", count: 64), createdAt: "t")
        XCTAssertNil(CommandAuthorizationCore.sanitizeLoadedEntry(badPath))

        let high = CommandAuthorizationEntry(
            name: "py", path: "/tmp/python3", usage: "",
            sha256: String(repeating: "a", count: 64), createdAt: "t")
        XCTAssertNil(CommandAuthorizationCore.sanitizeLoadedEntry(high))
        let builtin = CommandAuthorizationEntry(
            name: "ls", path: "/bin/ls", usage: "",
            sha256: String(repeating: "a", count: 64), createdAt: "t")
        XCTAssertNil(CommandAuthorizationCore.sanitizeLoadedEntry(builtin))
        let badHash = CommandAuthorizationEntry(
            name: "x", path: "/tmp/x", usage: "", sha256: "xyz", createdAt: "t")
        XCTAssertNil(CommandAuthorizationCore.sanitizeLoadedEntry(badHash))
    }

    func testEncodeDecodeRoundTripAndDrops() throws {
        let tool = makeExecutable("vault-extract")
        let entry = try CommandAuthorizationCore.makeEntry(path: tool, name: "vault", usage: "extract", existing: [])
        let data = try CommandAuthorizationCore.encode([entry])
        let decoded = try CommandAuthorizationCore.decode(data)
        XCTAssertEqual(decoded.dropped, 0)
        XCTAssertEqual(decoded.entries, [entry])

        let json = """
        {"version":1,"commands":[
          {"name":"ok","path":"\(tool)","usage":"u","sha256":"\(entry.sha256)","created_at":"t"},
          {"name":"py","path":"/tmp/python3","usage":"","sha256":"\(entry.sha256)","created_at":"t"},
          {"name":"dup","path":"\(tool)","usage":"","sha256":"\(entry.sha256)","created_at":"t"}
        ]}
        """
        let drops = try CommandAuthorizationCore.decode(Data(json.utf8))
        XCTAssertEqual(drops.entries.count, 1)
        XCTAssertEqual(drops.dropped, 2)

        XCTAssertThrowsError(try CommandAuthorizationCore.decode(Data("not-json".utf8)))
        XCTAssertThrowsError(try CommandAuthorizationCore.decode(Data(#"{"version":2,"commands":[]}"#.utf8)))
    }

    // MARK: - Store

    func testStoreAddPersistPermissionsAndBackup() throws {
        let store = CommandAuthorizationStore(dataRoot: storeRoot)
        store.load()
        XCTAssertNil(store.loadError)
        XCTAssertTrue(store.snapshot().isEmpty)

        let tool = makeExecutable("vault-extract")
        let first = try store.add(path: tool, name: nil, usage: "extract pdf")
        XCTAssertEqual(store.snapshot(), [first])

        let fm = FileManager.default
        let dirAttrs = try fm.attributesOfItem(atPath: store.configDirectoryURL.path)
        let dirPerms = (dirAttrs[.posixPermissions] as? NSNumber)?.uint16Value ?? 0
        XCTAssertEqual(dirPerms & 0o077, 0, "目录应 0700")
        let fileAttrs = try fm.attributesOfItem(atPath: store.configFileURL.path)
        let filePerms = (fileAttrs[.posixPermissions] as? NSNumber)?.uint16Value ?? 0
        XCTAssertEqual(filePerms & 0o077, 0, "文件应 0600")

        let secondTool = makeExecutable("second-tool")
        let second = try store.add(path: secondTool, name: "second", usage: "")
        XCTAssertEqual(store.snapshot().count, 2)
        XCTAssertTrue(fm.fileExists(atPath: store.backupFileURL.path), "保存时应保留 .bak")
        let backupData = try Data(contentsOf: store.backupFileURL)
        let backupDecoded = try CommandAuthorizationCore.decode(backupData)
        XCTAssertEqual(backupDecoded.entries, [first], "备份应是上一份配置")

        // 新实例 load 读回
        let reloaded = CommandAuthorizationStore(dataRoot: storeRoot)
        reloaded.load()
        XCTAssertNil(reloaded.loadError)
        XCTAssertEqual(reloaded.snapshot(), [first, second])
    }

    func testStoreRejectsHighRiskAndDuplicate() throws {
        let store = CommandAuthorizationStore(dataRoot: storeRoot)
        let high = makeExecutable("python3")
        XCTAssertThrowsError(try store.add(path: high, name: nil, usage: "")) { error in
            guard case CommandAuthorizationError.highRiskCommand = error else { return XCTFail("got \(error)") }
        }
        let tool = makeExecutable("mytool")
        _ = try store.add(path: tool, name: nil, usage: "")
        XCTAssertThrowsError(try store.add(path: tool, name: nil, usage: "")) { error in
            guard case CommandAuthorizationError.duplicate = error else { return XCTFail("got \(error)") }
        }
    }

    func testStoreStatusUpdateAuthorizationAndRemove() throws {
        let store = CommandAuthorizationStore(dataRoot: storeRoot)
        let tool = makeExecutable("mytool", content: "#!/bin/sh\necho v1\n")
        let entry = try store.add(path: tool, name: "mytool", usage: "v1")
        XCTAssertEqual(store.status(for: entry), .valid)

        // 篡改文件 → 状态 changed，执行拒绝
        try Data("#!/bin/sh\necho v2\n".utf8).write(to: URL(fileURLWithPath: tool))
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: tool)
        let changed = store.snapshot()[0]
        XCTAssertEqual(store.status(for: changed), .changed)
        XCTAssertNotNil(CommandAuthorizationCore.executionValidationReason(changed))

        // 更新授权重算 hash → valid
        let refreshed = try store.updateAuthorization(path: tool)
        XCTAssertNotEqual(refreshed.sha256, entry.sha256)
        XCTAssertEqual(store.status(for: refreshed), .valid)
        XCTAssertNil(CommandAuthorizationCore.executionValidationReason(refreshed))

        // 删除文件 → missing，更新报错
        try FileManager.default.removeItem(atPath: tool)
        XCTAssertEqual(store.status(for: refreshed), .missing)
        XCTAssertThrowsError(try store.updateAuthorization(path: tool))

        // 更新说明 + 移除
        let renamed = try store.updateDescription(path: tool, name: "  new name  ", usage: "a\nb")
        XCTAssertEqual(renamed.name, "new name")
        XCTAssertEqual(renamed.usage, "a b")
        XCTAssertTrue(store.remove(path: tool))
        XCTAssertTrue(store.snapshot().isEmpty)
        XCTAssertFalse(store.remove(path: tool))
    }

    func testStoreCorruptFileFailClosedAndRetained() throws {
        let store = CommandAuthorizationStore(dataRoot: storeRoot)
        _ = try store.add(path: makeExecutable("mytool"), name: nil, usage: "")
        try Data("{broken".utf8).write(to: store.configFileURL)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: store.configFileURL.path)

        let reloaded = CommandAuthorizationStore(dataRoot: storeRoot)
        reloaded.load()
        XCTAssertTrue(reloaded.snapshot().isEmpty, "损坏按空表（fail closed）")
        XCTAssertNotNil(reloaded.loadError)
        XCTAssertEqual(try Data(contentsOf: store.configFileURL), Data("{broken".utf8), "损坏文件应保留")
    }

    func testStoreLoosePermissionsFailClosed() throws {
        let store = CommandAuthorizationStore(dataRoot: storeRoot)
        _ = try store.add(path: makeExecutable("mytool"), name: nil, usage: "")
        try FileManager.default.setAttributes([.posixPermissions: 0o644], ofItemAtPath: store.configFileURL.path)

        let reloaded = CommandAuthorizationStore(dataRoot: storeRoot)
        reloaded.load()
        XCTAssertTrue(reloaded.snapshot().isEmpty, "权限过宽必须 fail closed")
        XCTAssertTrue(reloaded.loadError?.contains("权限异常") == true)

        // 目录权限过宽同样 fail closed
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: reloaded.configFileURL.path)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: reloaded.configDirectoryURL.path)
        let reloaded2 = CommandAuthorizationStore(dataRoot: storeRoot)
        reloaded2.load()
        XCTAssertTrue(reloaded2.snapshot().isEmpty)
        XCTAssertTrue(reloaded2.loadError?.contains("权限异常") == true)
    }

    func testStoreLoadDropsResidualHighRiskEntries() throws {
        let fm = FileManager.default
        try fm.createDirectory(at: storeRoot.appendingPathComponent("shell"), withIntermediateDirectories: true,
                               attributes: [.posixPermissions: 0o700])
        try fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: storeRoot.appendingPathComponent("shell").path)
        let python = makeExecutable("python3")
        let okTool = makeExecutable("mytool")
        let sha = try CommandAuthorizationCore.sha256Hex(fileAt: python)
        let json = """
        {"version":1,"commands":[
          {"name":"py","path":"\(python)","usage":"","sha256":"\(sha)","created_at":"t"},
          {"name":"mytool","path":"\(okTool)","usage":"","sha256":"\(sha)","created_at":"t"}
        ]}
        """
        let file = storeRoot.appendingPathComponent("shell/commands.json")
        try Data(json.utf8).write(to: file)
        try fm.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)

        let store = CommandAuthorizationStore(dataRoot: storeRoot)
        store.load()
        XCTAssertEqual(store.snapshot().map(\.name), ["mytool"])
    }

    func testShareListSortedCappedAndShape() {
        let entries = [
            CommandAuthorizationEntry(name: "b", path: "/opt/b", usage: "ub", sha256: String(repeating: "a", count: 64), createdAt: "t"),
            CommandAuthorizationEntry(name: "a", path: "/opt/a", usage: "ua", sha256: String(repeating: "a", count: 64), createdAt: "t"),
        ]
        let list = CommandAuthorizationCore.shareList(entries)
        XCTAssertEqual(list.count, 2)
        XCTAssertEqual(list[0]["path"] as? String, "/opt/a")
        XCTAssertEqual(list[1]["path"] as? String, "/opt/b")
        XCTAssertEqual(list[0]["name"] as? String, "a")
        XCTAssertEqual(list[0]["usage"] as? String, "ua")
        XCTAssertNil(list[0]["sha256"], "上报给服务端的清单不含 hash/本地路径外信息")

        let many = (0..<60).map {
            CommandAuthorizationEntry(name: "t\($0)", path: "/opt/t\(String(format: "%02d", $0))",
                                      usage: "", sha256: String(repeating: "a", count: 64), createdAt: "t")
        }
        XCTAssertEqual(CommandAuthorizationCore.shareList(many).count, CommandAuthorizationCore.maxEntries)
    }

    func testShellRiskModelsDecodeAndEffectiveRisk() throws {
        let json = #"{"summary":"打印数字","risk":"HIGH","reasons":["含网络"]}"#
        let result = try JSONDecoder().decode(ShellExplainResult.self, from: Data(json.utf8))
        XCTAssertEqual(result.risk, .high)
        XCTAssertEqual(result.summary, "打印数字")
        XCTAssertEqual(result.reasons, ["含网络"])
        XCTAssertEqual(ShellRiskHintState.ready(result).effectiveRisk(floor: .medium), .high)

        let low = ShellExplainResult(summary: "只读", risk: .low, reasons: [])
        XCTAssertEqual(ShellRiskHintState.ready(low).effectiveRisk(floor: .medium), .medium)
        XCTAssertEqual(ShellRiskHintState.ready(low).effectiveRisk(floor: .high), .high)
        XCTAssertEqual(ShellRiskHintState.loading.effectiveRisk(floor: .medium), .medium)

        XCTAssertThrowsError(try JSONDecoder().decode(
            ShellExplainResult.self, from: Data(#"{"summary":"s","risk":"safe","reasons":[]}"#.utf8)))

        let req = ShellExplainRequest(command: "python3 a.py", workdir: "/tmp",
                                      scripts: [ShellExplainScript(path: "/tmp/a.py", content: "print(1)")],
                                      uninspectedScripts: 2)
        let obj = req.jsonObject
        XCTAssertEqual(obj["command"] as? String, "python3 a.py")
        XCTAssertEqual(obj["uninspected_scripts"] as? Int, 2)
        XCTAssertEqual((obj["scripts"] as? [[String: String]])?.first?["path"], "/tmp/a.py")
        let empty = ShellExplainRequest(command: "ls", workdir: "/tmp", scripts: [], uninspectedScripts: 0)
        XCTAssertNil(empty.jsonObject["scripts"])
    }

    func testShellRiskLevelOrdering() {
        XCTAssertLessThan(ShellRiskLevel.low, .medium)
        XCTAssertLessThan(ShellRiskLevel.medium, .high)
        XCTAssertEqual(ShellRiskLevel.low.displayName, "低")
        XCTAssertEqual(ShellRiskLevel.medium.displayName, "中")
        XCTAssertEqual(ShellRiskLevel.high.displayName, "高")
    }
}
#endif
