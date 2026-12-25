import XCTest
#if os(macOS)
@testable import MCPCore

final class MCPConfigStoreTests: XCTestCase {
    // MARK: 首次读写 / 默认值 / 权限

    func testFirstLoadEmptyAndSaveCreatesSecureFiles() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        let entries = await store.load()
        XCTAssertTrue(entries.isEmpty)
        let status = await store.loadStatus()
        XCTAssertNil(status.loadError)
        XCTAssertFalse(status.readOnly)
        XCTAssertEqual(status.version, 1)

        let entry = try MCPTestSupport.makeEntry("alpha")
        try await store.save(entries: [entry])
        let loaded = await store.load()
        XCTAssertEqual(loaded, [entry])

        let fm = FileManager.default
        let dirPerms = try fm.attributesOfItem(atPath: root.path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(dirPerms?.intValue, 0o700)
        let filePerms = try fm.attributesOfItem(atPath: root.appendingPathComponent("servers.json").path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(filePerms?.intValue, 0o600)
        XCTAssertFalse(fm.fileExists(atPath: root.appendingPathComponent("servers.json.bak").path))

        // 再保存一次 → .bak 出现且 0600
        let entry2 = try MCPTestSupport.makeEntry("beta")
        try await store.save(entries: [entry, entry2])
        let bak = root.appendingPathComponent("servers.json.bak")
        XCTAssertTrue(fm.fileExists(atPath: bak.path))
        let bakPerms = try fm.attributesOfItem(atPath: bak.path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(bakPerms?.intValue, 0o600)
        let content = try String(contentsOf: bak, encoding: .utf8)
        XCTAssertTrue(content.contains("alpha"))
        XCTAssertFalse(content.contains("beta"))
    }

    // MARK: 名称/描述校验

    func testNameValidationMatrix() {
        XCTAssertEqual(MCPConfigValidation.validateName("filesystem"), nil)
        XCTAssertEqual(MCPConfigValidation.validateName("my-server_1"), nil)
        XCTAssertEqual(MCPConfigValidation.validateName("-edge_"), nil)
        XCTAssertEqual(MCPConfigValidation.validateName(String(repeating: "a", count: 32)), nil)

        for bad in ["", "foo__bar", "中文", "a/b", "..", "a b", String(repeating: "a", count: 33), "mcp", "fs", "shell", "browser", "ui", "calendar", "chart", "shell_peek"] {
            XCTAssertNotNil(MCPConfigValidation.validateName(bad), "应拒绝：\(bad)")
        }
        XCTAssertEqual(MCPConfigValidation.validateName("demo", existing: Set(["demo"])), "已有同名服务，请换一个名称")
        XCTAssertNil(MCPConfigValidation.validateName("demo", existing: Set(["demo"]), allowSelf: true, selfName: "demo"))
    }

    func testDescriptionNormalizationAndTruncation() {
        XCTAssertEqual(MCPConfigValidation.normalizeDescription("  本地\n知识库\r\n "), "本地 知识库")
        XCTAssertEqual(MCPConfigValidation.normalizeDescription(String(repeating: "字", count: 60)).count, 40)
    }

    func testSaveRejectsInvalidEntryAndDoesNotWrite() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        do {
            try await store.save(entries: [MCPServerEntry(name: "foo__bar", command: "/bin/echo")])
            XCTFail("应拒绝非法名称")
        } catch let err as MCPConfigStoreError {
            XCTAssertEqual(err, .invalidEntry(name: "foo__bar", reason: "名称只能包含字母、数字、- 和 _，且不能包含连续 __"))
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: root.appendingPathComponent("servers.json").path))
    }

    // MARK: 未知字段保留 / 单条非法跳过 / 高版本只读

    func testUnknownFieldsPreservedAndInvalidEntrySkipped() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let raw = """
        {
          "version": 1,
          "custom_root": {"keep": true},
          "servers": [
            {"name": "good", "command": "/bin/echo", "args": ["hi"], "future_field": 123, "description": "ok"},
            {"name": "missing_cmd", "args": ["x"]},
            {"name": "good", "command": "/bin/echo"},
            {"name": "中文", "command": "/bin/echo"},
            "not-an-object"
          ]
        }
        """
        try Data(raw.utf8).write(to: root.appendingPathComponent("servers.json"))
        let loaded = await store.load()
        XCTAssertEqual(loaded.map(\.name), ["good"])
        let status = await store.loadStatus()
        XCTAssertNil(status.loadError)
        XCTAssertEqual(status.invalidEntries.count, 4)
        XCTAssertTrue(status.invalidEntries.contains { $0.reason.contains("缺少 command") })

        try await store.save(entries: loaded)
        let written = try Data(contentsOf: root.appendingPathComponent("servers.json"))
        let obj = try XCTUnwrap(JSONSerialization.jsonObject(with: written) as? [String: Any])
        XCTAssertEqual((obj["custom_root"] as? [String: Any])?["keep"] as? Bool, true)
        let servers = try XCTUnwrap(obj["servers"] as? [[String: Any]])
        XCTAssertEqual(servers.count, 1)
        XCTAssertEqual(servers[0]["future_field"] as? Int, 123)
        XCTAssertEqual(servers[0]["name"] as? String, "good")
    }

    func testHigherVersionIsReadOnlyAndRefusesWrites() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let raw = """
        {"version": 99, "servers": [{"name": "kept", "command": "/bin/echo"}]}
        """
        let url = root.appendingPathComponent("servers.json")
        try Data(raw.utf8).write(to: url)
        let loaded = await store.load()
        XCTAssertEqual(loaded.map(\.name), ["kept"])
        let status = await store.loadStatus()
        XCTAssertTrue(status.readOnly)
        XCTAssertEqual(status.version, 99)

        do {
            try await store.save(entries: [])
            XCTFail("高版本应只读")
        } catch let err as MCPConfigStoreError {
            XCTAssertEqual(err, .readOnlyVersion(99))
        }
        XCTAssertEqual(try String(contentsOf: url, encoding: .utf8), raw)
    }

    // MARK: 损坏 / .bak 恢复 / .corrupt

    func testCorruptJSONKeepsFileAndSaveBacksUpBadFile() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        let fm = FileManager.default
        try fm.createDirectory(at: root, withIntermediateDirectories: true)
        let url = root.appendingPathComponent("servers.json")
        let bad = "{\"servers\": [ broken"
        try Data(bad.utf8).write(to: url)

        let loaded = await store.load()
        XCTAssertTrue(loaded.isEmpty)
        var status = await store.loadStatus()
        XCTAssertNotNil(status.loadError)
        XCTAssertEqual(try String(contentsOf: url, encoding: .utf8), bad, "载入失败不得覆盖原文件")

        // 首次保存：无 .bak → 坏文件另存 .bak
        let entry = try MCPTestSupport.makeEntry("recovered")
        try await store.save(entries: [entry])
        let bak = root.appendingPathComponent("servers.json.bak")
        XCTAssertTrue(fm.fileExists(atPath: bak.path))
        XCTAssertEqual(try String(contentsOf: bak, encoding: .utf8), bad)
        let bakPerms = try fm.attributesOfItem(atPath: bak.path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(bakPerms?.intValue, 0o600)
        status = await store.loadStatus()
        XCTAssertNil(status.loadError)

        // 再正常保存一次 → .bak 成为上一份好文件（recovered）
        let entryMid = try MCPTestSupport.makeEntry("before-bad")
        try await store.save(entries: [entry, entryMid])
        XCTAssertTrue(try String(contentsOf: bak, encoding: .utf8).contains("recovered"))

        // 再次写坏 + .bak 已是好文件 → 坏文件另存 .corrupt-<ts>
        let bad2 = "not json at all"
        try Data(bad2.utf8).write(to: url)
        _ = await store.load()
        let entry2 = try MCPTestSupport.makeEntry("second")
        try await store.save(entries: [entry2])
        let corrupts = try fm.contentsOfDirectory(atPath: root.path).filter { $0.hasPrefix("servers.json.corrupt-") }
        XCTAssertEqual(corrupts.count, 1)
        let corruptURL = root.appendingPathComponent(corrupts[0])
        XCTAssertEqual(try String(contentsOf: corruptURL, encoding: .utf8), bad2)
        let corruptPerms = try fm.attributesOfItem(atPath: corruptURL.path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(corruptPerms?.intValue, 0o600)
        // 好 .bak 未被坏文件覆盖
        XCTAssertTrue(try String(contentsOf: bak, encoding: .utf8).contains("recovered"))
    }

    func testRecoverFromBackup() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        let a = try MCPTestSupport.makeEntry("alpha")
        let b = try MCPTestSupport.makeEntry("beta")
        try await store.save(entries: [a])
        try await store.save(entries: [a, b]) // .bak = [a]
        let url = root.appendingPathComponent("servers.json")
        try Data("{oops".utf8).write(to: url)
        _ = await store.load()
        let recovered = try await store.recoverFromBackup()
        XCTAssertEqual(recovered.count, 1)
        XCTAssertEqual(recovered[0].name, "alpha")
        let status = await store.loadStatus()
        XCTAssertNil(status.loadError)
        let now = await store.load()
        XCTAssertEqual(now.map(\.name), ["alpha"])
    }

    func testRecoverFromBackupWithoutBackupThrows() async throws {
        let (store, _) = MCPTestSupport.makeStore()
        do {
            _ = try await store.recoverFromBackup()
            XCTFail("无备份应失败")
        } catch let err as MCPConfigStoreError {
            guard case .backupUnavailable = err else { return XCTFail("错误类型不对：\(err)") }
        }
    }

    // MARK: 导入

    func testParseImportBranches() {
        let text = """
        {"mcpServers": {
          "kc": {"command": "python3", "args": ["mcp.py"], "env": {"A": "1"}, "ignored": true},
          "existing": {"command": "npx", "args": ["-y", "srv"]},
          "broken": {"args": ["x"]},
          "中文": {"command": "x"}
        }}
        """
        let drafts = MCPConfigStore.parseImport(text, existingNames: Set(["existing"]))
        XCTAssertEqual(drafts.map(\.name), ["broken", "existing", "kc", "中文"])
        let kc = drafts.first { $0.name == "kc" }!
        XCTAssertNil(kc.error)
        XCTAssertFalse(kc.alreadyExists)
        XCTAssertEqual(kc.entry?.command, "python3")
        XCTAssertEqual(kc.entry?.args, ["mcp.py"])
        XCTAssertEqual(kc.entry?.env, ["A": "1"])
        XCTAssertFalse(kc.commandPreview.isEmpty)
        let existing = drafts.first { $0.name == "existing" }!
        XCTAssertTrue(existing.alreadyExists)
        XCTAssertNil(existing.error)
        let broken = drafts.first { $0.name == "broken" }!
        XCTAssertNotNil(broken.error)
        XCTAssertTrue(broken.error?.contains("command") == true)
        XCTAssertNil(broken.entry)
        let chinese = drafts.first { $0.name == "中文" }!
        XCTAssertNotNil(chinese.error)

        // 单 server 对象
        let single = MCPConfigStore.parseImport(#"{"name":"solo","command":"uvx","args":["srv"]}"#, existingNames: [])
        XCTAssertEqual(single.map(\.name), ["solo"])
        XCTAssertEqual(single.first?.entry?.name, "solo")
        // 无 name 的单对象
        let noName = MCPConfigStore.parseImport(#"{"command":"uvx"}"#, existingNames: [])
        XCTAssertEqual(noName.first?.error, "单个服务对象需要 name 字段")
        // 映射形式
        let map = MCPConfigStore.parseImport(#"{"a":{"command":"x"},"b":{"command":"y"}}"#, existingNames: [])
        XCTAssertEqual(map.map(\.name), ["a", "b"])
        // 错误分支
        XCTAssertNotNil(MCPConfigStore.parseImport("not json", existingNames: []).first?.error)
        XCTAssertNotNil(MCPConfigStore.parseImport("", existingNames: []).first?.error)
        XCTAssertNotNil(MCPConfigStore.parseImport("[1,2]", existingNames: []).first?.error)
        XCTAssertNotNil(MCPConfigStore.parseImport(#"{"mcpServers":[]}"#, existingNames: []).first?.error)
        XCTAssertNotNil(MCPConfigStore.parseImport(#"{"mcpServers":{}}"#, existingNames: []).first?.error)
    }

    func testImportEntriesWritesOnlyAfterConfirm() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        let existing = try MCPTestSupport.makeEntry("existing")
        try await store.save(entries: [existing])
        let text = """
        {"mcpServers": {"fresh": {"command": "/bin/echo"}, "existing": {"command": "/bin/echo"}, "bad": {}}}
        """
        let drafts = MCPConfigStore.parseImport(text, existingNames: Set(["existing"]))
        XCTAssertFalse(FileManager.default.fileExists(atPath: root.appendingPathComponent("servers.json.bak").path), "解析不应写盘")
        let importable = drafts.compactMap(\.entry)
        let added = try await store.importEntries(importable)
        XCTAssertEqual(added.map(\.name), ["fresh"])
        let names = (await store.load()).map(\.name).sorted()
        XCTAssertEqual(names, ["existing", "fresh"])
    }

    // MARK: 变更

    func testSetEnabledRemoveUpsertAndMirror() async throws {
        let (store, _) = MCPTestSupport.makeStore()
        let a = try MCPTestSupport.makeEntry("alpha")
        let b = try MCPTestSupport.makeEntry("beta", trusted: true)
        try await store.save(entries: [a, b])
        let trustBefore = await store.currentTrustSnapshot()
        XCTAssertEqual(trustBefore, ["alpha": false, "beta": true])

        var list = try await store.setEnabled("alpha", false)
        XCTAssertEqual(list.first { $0.name == "alpha" }?.enabled, false)
        list = try await store.remove("beta")
        XCTAssertEqual(list.map(\.name), ["alpha"])
        let trustAfter = await store.currentTrustSnapshot()
        XCTAssertEqual(trustAfter, ["alpha": false])

        let edited = MCPServerEntry(name: "alpha", command: "/bin/echo", args: ["new"], trusted: true)
        try await store.upsert(edited, originalName: "alpha")
        let reloaded = await store.load()
        XCTAssertEqual(reloaded.first?.trusted, true)
        XCTAssertEqual(reloaded.first?.args, ["new"])

        // 镜像（由 manager/调用方更新；此处验证 store 的异步更新最终生效）
        let mirrorOK = await MCPTestSupport.waitUntil {
            await MainActor.run { MCPTrustMirror.snapshot["alpha"] == true }
        }
        XCTAssertTrue(mirrorOK)
    }

    // MARK: 缓存

    func testCacheSaveLoadCorruptAndOrphanCleanup() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        let a = try MCPTestSupport.makeEntry("alpha")
        try await store.save(entries: [a])
        let tools = [
            MCPToolDef(name: "echo", description: "Echo", inputSchema: ["type": "object", "properties": ["text": ["type": "string"]]]),
            MCPToolDef(name: "sum", description: "Add", inputSchema: nil),
        ]
        let cache = try await store.saveCache(name: "alpha", tools: tools)
        XCTAssertFalse(cache.schemasOmitted)
        XCTAssertEqual(cache.tools.map(\.name), ["echo", "sum"])
        let cacheURL = root.appendingPathComponent("cache/alpha.json")
        let perms = try FileManager.default.attributesOfItem(atPath: cacheURL.path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(perms?.intValue, 0o600)

        // 损坏单个缓存 → 只跳过它
        let other = try await store.saveCache(name: "beta", tools: [MCPToolDef(name: "ping", description: "p", inputSchema: nil)])
        XCTAssertEqual(other.name, "beta")
        try Data("garbage".utf8).write(to: cacheURL)
        let loaded = await store.loadCaches()
        XCTAssertNil(loaded["alpha"])
        XCTAssertEqual(loaded["beta"]?.tools.map(\.name), ["ping"])

        // 孤儿缓存：保存时清理不在配置中的缓存文件
        let orphanURL = root.appendingPathComponent("cache/orphan.json")
        try Data("{}".utf8).write(to: orphanURL)
        try await store.save(entries: [a])
        XCTAssertFalse(FileManager.default.fileExists(atPath: orphanURL.path))
    }

    func testCacheOversizeBoundaryDegradesToNamesAndDescriptions() async throws {
        let (store, _) = MCPTestSupport.makeStore()
        // 先测一个空描述的基础大小（含 fetched_at 等字段）
        let baseTool = MCPToolDef(name: "t", description: "", inputSchema: ["type": "object"])
        _ = try await store.saveCache(name: "boundary", tools: [baseTool])
        let baseURL = URL(fileURLWithPath: store.rootDirectory.appendingPathComponent("cache/boundary.json").path)
        let baseSize = try Data(contentsOf: baseURL).count
        let limit = 1_048_576
        let exactLen = limit - baseSize // 同名服务：描述 "d"*N 使紧凑 JSON 文件大小 = baseSize + N
        XCTAssertGreaterThan(exactLen, 0)

        let exactTool = MCPToolDef(name: "t", description: String(repeating: "d", count: exactLen), inputSchema: ["type": "object"])
        let exactCache = try await store.saveCache(name: "boundary", tools: [exactTool])
        XCTAssertFalse(exactCache.schemasOmitted, "恰好 1MB 不应降级")
        XCTAssertEqual(try Data(contentsOf: baseURL).count, limit)

        let overTool = MCPToolDef(name: "t", description: String(repeating: "d", count: exactLen + 1), inputSchema: ["type": "object"])
        let overCache = try await store.saveCache(name: "boundary", tools: [overTool])
        XCTAssertTrue(overCache.schemasOmitted, "超过 1MB 应降级")
        XCTAssertNil(overCache.tools[0].inputSchema)
        let reloaded = await store.loadCaches()
        XCTAssertEqual(reloaded["boundary"]?.schemasOmitted, true)
        XCTAssertNil(reloaded["boundary"]?.tools[0].inputSchema)
        XCTAssertEqual(reloaded["boundary"]?.tools[0].name, "t")
        XCTAssertEqual(reloaded["boundary"]?.tools[0].description.count, exactLen + 1)
    }
    func testValidationErrorBranchesAndUtilities() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        // 重名 / 空命令 / 换行命令 / 空环境变量键
        for (entries, want) in [
            ([MCPServerEntry(name: "a", command: "x"), MCPServerEntry(name: "a", command: "y")], "名称重复"),
            ([MCPServerEntry(name: "a", command: "  ")], "命令必填"),
            ([MCPServerEntry(name: "a", command: "x\ny")], "命令不能包含换行"),
            ([MCPServerEntry(name: "a", command: "x", env: ["": "v"])], "环境变量键不能为空"),
        ] {
            do {
                try await store.save(entries: entries)
                XCTFail("应拒绝：\(want)")
            } catch let err as MCPConfigStoreError {
                XCTAssertTrue(err.errorDescription?.contains(want) == true, "got \(err)")
            }
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: root.appendingPathComponent("servers.json").path))

        // upsert 替换 / 追加 / originalName；setEnabled 幂等与未找到；remove 未找到
        let a = MCPServerEntry(name: "a", command: "echo", args: ["1"])
        var list = try await store.upsert(a)
        XCTAssertEqual(list.map(\.name), ["a"])
        list = try await store.upsert(MCPServerEntry(name: "a", command: "echo", args: ["2"]))
        XCTAssertEqual(list.first?.args, ["2"])
        list = try await store.upsert(MCPServerEntry(name: "b", command: "echo", trusted: true))
        XCTAssertEqual(list.map(\.name), ["a", "b"])
        list = try await store.upsert(MCPServerEntry(name: "a", command: "echo", args: ["3"]), originalName: "a")
        XCTAssertEqual(list.first?.args, ["3"])
        list = try await store.upsert(MCPServerEntry(name: "c", command: "echo"), originalName: "missing")
        XCTAssertEqual(list.map(\.name), ["a", "b", "c"])
        let same = try await store.setEnabled("a", true)
        XCTAssertEqual(same.map(\.name), ["a", "b", "c"])
        do {
            _ = try await store.setEnabled("nope", false)
            XCTFail("应 notFound")
        } catch let err as MCPConfigStoreError {
            XCTAssertEqual(err, .notFound("nope"))
            XCTAssertTrue(err.errorDescription?.contains("未找到") == true)
        }
        do {
            _ = try await store.remove("nope")
            XCTFail("应 notFound")
        } catch let err as MCPConfigStoreError {
            XCTAssertEqual(err, .notFound("nope"))
        }
        XCTAssertEqual(MCPConfigStore.describe(MCPConfigStoreError.io("x")), "配置读写失败：x")
        XCTAssertEqual(MCPConfigStore.describe(NSError(domain: "d", code: 1, userInfo: [NSLocalizedDescriptionKey: "plain"])), "plain")
        XCTAssertEqual(MCPConfigStoreError.readOnlyVersion(2).errorDescription?.contains("version 2"), true)
        XCTAssertEqual(MCPConfigStoreError.backupUnavailable("why").errorDescription, "无法用 .bak 恢复：why")
    }

    func testRawConfigErrorBranchesAndAllowlistParsing() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let url = root.appendingPathComponent("servers.json")
        for (raw, want) in [
            ("[]", "顶层必须是 JSON 对象"),
            (#"{"servers":{}}"#, "servers 必须是数组"),
            (#"{"version":0,"servers":[]}"#, "version 非法"),
            (#"{"version":"1","servers":[]}"#, "version 必须是正整数"),
        ] {
            try Data(raw.utf8).write(to: url)
            _ = await store.load()
            let status = await store.loadStatus()
            XCTAssertTrue(status.loadError?.contains(want) == true, "raw=\(raw) err=\(status.loadError ?? "nil")")
        }
        // 单条非法：缺 name / 空命令 / 换行命令 / allowlist 非字符串数组；合法 allowlist 保留
        let raw = """
        {"version":1,"servers":[
          {"command":"x"},
          {"name":"empty_cmd","command":"  "},
          {"name":"nl_cmd","command":"x\\ny"},
          {"name":"bad_allow","command":"x","tool_allowlist":"echo"},
          {"name":"bad_allow2","command":"x","tool_allowlist":[1,2]},
          {"name":"good_allow","command":"x","tool_allowlist":["b","a"]},
          {"name":"good_env","command":"x","env":{"K":"V"}}
        ]}
        """
        try Data(raw.utf8).write(to: url)
        let entries = await store.load()
        XCTAssertEqual(entries.map(\.name), ["good_allow", "good_env"])
        let current = await store.currentEntries()
        XCTAssertEqual(current.map(\.name), ["good_allow", "good_env"])
        XCTAssertEqual(entries[0].toolAllowlist, Set(["a", "b"]))
        let status = await store.loadStatus()
        XCTAssertEqual(status.invalidEntries.count, 5)
    }

    func testRecoverBackupErrorBranchesAndCorruptCollision() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let bak = root.appendingPathComponent("servers.json.bak")
        try Data("not-json".utf8).write(to: bak)
        do {
            _ = try await store.recoverFromBackup()
            XCTFail("坏 .bak 应失败")
        } catch let err as MCPConfigStoreError {
            guard case .backupUnavailable(let reason) = err else { return XCTFail("\(err)") }
            XCTAssertTrue(reason.contains("JSON"))
        }
        try Data(#"{"version":99,"servers":[]}"#.utf8).write(to: bak)
        do {
            _ = try await store.recoverFromBackup()
            XCTFail("高版本 .bak 应失败")
        } catch let err as MCPConfigStoreError {
            guard case .backupUnavailable(let reason) = err else { return XCTFail("\(err)") }
            XCTAssertTrue(reason.contains("更高版本"))
        }

        // 已有 .bak + 连续两次坏文件保存 → corrupt 冲突追加 -2
        try await store.save(entries: [try MCPTestSupport.makeEntry("a")])
        try await store.save(entries: [try MCPTestSupport.makeEntry("b")])
        let url = root.appendingPathComponent("servers.json")
        try Data("bad-one".utf8).write(to: url)
        _ = await store.load()
        try await store.save(entries: [try MCPTestSupport.makeEntry("c")])
        try Data("bad-two".utf8).write(to: url)
        _ = await store.load()
        try await store.save(entries: [try MCPTestSupport.makeEntry("d")])
        let corrupts = try FileManager.default.contentsOfDirectory(atPath: root.path).filter { $0.hasPrefix("servers.json.corrupt-") }.sorted()
        XCTAssertEqual(corrupts.count, 2, "\(corrupts)")
    }

    func testImportEntriesReadOnlyAndImportDraftErrorBranches() async throws {
        // parseImport 其它错误分支
        let notObjServer = MCPConfigStore.parseImport(#"{"mcpServers":{"x":123}}"#, existingNames: [])
        XCTAssertEqual(notObjServer.first?.error, "服务配置必须是 JSON 对象")
        let unclassifiable = MCPConfigStore.parseImport(#"{"foo":1}"#, existingNames: [])
        XCTAssertTrue(unclassifiable.first?.error?.contains("无法识别") == true)

        // 只读版本拒绝 importEntries
        let (store, root) = MCPTestSupport.makeStore()
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        try Data(#"{"version":99,"servers":[]}"#.utf8).write(to: root.appendingPathComponent("servers.json"))
        _ = await store.load()
        do {
            _ = try await store.importEntries([MCPServerEntry(name: "x", command: "echo")])
            XCTFail("readOnly 应拒绝导入")
        } catch let err as MCPConfigStoreError {
            XCTAssertEqual(err, .readOnlyVersion(99))
        }
    }

    func testCacheErrorBranches() async throws {
        let (store, root) = MCPTestSupport.makeStore()
        try FileManager.default.createDirectory(at: root.appendingPathComponent("cache"), withIntermediateDirectories: true)
        let c = root.appendingPathComponent("cache")
        try Data("[]".utf8).write(to: c.appendingPathComponent("top.json"))
        try Data(#"{"name":"notools"}"#.utf8).write(to: c.appendingPathComponent("notools.json"))
        try Data(#"{"name":"ok","tools":[{"name":"t","description":"d","input_schema":{}}],"schemas_omitted":false}"#.utf8).write(to: c.appendingPathComponent("ok.json"))
        let loaded = await store.loadCaches()
        XCTAssertEqual(Set(loaded.keys), ["ok"])

        // 缓存目录是文件 → saveCache 建目录失败
        let (store2, root2) = MCPTestSupport.makeStore()
        try FileManager.default.createDirectory(at: root2, withIntermediateDirectories: true)
        try Data("not-a-dir".utf8).write(to: root2.appendingPathComponent("cache"))
        do {
            _ = try await store2.saveCache(name: "x", tools: [])
            XCTFail("缓存目录不可创建应抛错")
        } catch let err as MCPConfigStoreError {
            XCTAssertTrue(err.errorDescription?.contains("缓存目录") == true)
        }
    }
    func testRootPathIsFileReportsLoadErrorAndSaveFails() async throws {
        let tmp = URL(fileURLWithPath: MCPTestSupport.tempPath("root-file"))
        try FileManager.default.createDirectory(at: tmp, withIntermediateDirectories: true)
        let rootFile = tmp.appendingPathComponent("not-a-directory")
        try Data("x".utf8).write(to: rootFile)
        let store = MCPConfigStore(rootDirectory: rootFile)
        let loaded = await store.load()
        XCTAssertTrue(loaded.isEmpty)
        let status = await store.loadStatus()
        XCTAssertTrue(status.loadError?.contains("不是目录") == true, "\(status.loadError ?? "nil")")
        do {
            try await store.save(entries: [try MCPTestSupport.makeEntry("a")])
            XCTFail("根路径是文件应保存失败")
        } catch let err as MCPConfigStoreError {
            XCTAssertTrue(err.errorDescription?.contains("创建配置目录失败") == true, "\(err)")
        }
        let caches = await store.loadCaches()
        XCTAssertTrue(caches.isEmpty)
    }

    func testSaveCacheSkipsWriteWhenRevisionNoLongerCurrent() async throws {
        let (store, _) = MCPTestSupport.makeStore()
        let tools = [MCPToolDef(name: "t", description: "d", inputSchema: ["type": "object"])]
        let cache = try await store.saveCache(name: "stale", tools: tools, isCurrent: { false })
        XCTAssertEqual(cache.tools.map(\.name), ["t"])
        let loaded = await store.loadCaches()
        XCTAssertNil(loaded["stale"], "过期缓存不应落盘")
        _ = try await store.saveCache(name: "fresh", tools: tools, isCurrent: { true })
        let loadedFresh = await store.loadCaches()
        XCTAssertEqual(loadedFresh["fresh"]?.tools.map(\.name), ["t"])
    }

}
#endif
