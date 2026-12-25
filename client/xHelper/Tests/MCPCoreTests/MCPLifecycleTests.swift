import XCTest
#if os(macOS)
@testable import MCPCore

final class MCPLifecycleTests: XCTestCase {
    private func errorCode(_ text: String) -> String? {
        MCPTestSupport.jsonObject(text)["error"] as? String
    }

    private func snapshot(_ manager: MCPManager, _ name: String) async -> MCPServiceSnapshot? {
        await manager.snapshots().first { $0.name == name }
    }

    private func contentText(_ text: String) -> String? {
        let obj = MCPTestSupport.jsonObject(text)
        let content = obj["content"] as? [[String: Any]]
        return content?.first?["text"] as? String
    }

    // MARK: UC-01 / UC-23 默认值、配置冷启动、缓存跨重启

    func testDefaultsAndColdStartThenRestartUsesCacheWithoutSpawning() async throws {
        XCTAssertEqual(MCPManagerConfig.default.maxConcurrent, 3)
        XCTAssertEqual(MCPDefaults.idleTimeoutSecs, 300)
        let rec = MCPTestSupport.tempPath("cold")
        let entry = try MCPTestSupport.makeEntry("alpha", record: rec)
        let (store, root, manager, clock) = try await MCPTestSupport.makeLoadedManager(entries: [entry])
        XCTAssertTrue(MCPTestSupport.spawnPids(rec).isEmpty, "configure 不得预热/启动进程")

        let provider = MCPMetaToolProvider(manager: manager)
        let schemas = await provider.toolSchemas()
        XCTAssertEqual(schemas.count, 5, "有启用服务即上报 4 元工具 + result_read_more")

        var r = try await MCPTestSupport.execProvider(provider, "list_tools", [:])
        var servers = r.object["servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(servers.count, 1)
        XCTAssertEqual(servers.first?["uncached"] as? Bool, true)
        XCTAssertEqual(servers.first?["tool_count"] as? Int, 0)

        r = try await MCPTestSupport.execProvider(provider, "list_tools", ["server": "alpha"])
        XCTAssertEqual(r.object["uncached"] as? Bool, true)
        XCTAssertEqual(r.object["total"] as? Int, 0)

        r = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "echo"])
        XCTAssertEqual(r.object["total_matches"] as? Int, 0)

        // 缓存缺失 → describe 走 ensureCatalog live 拉取（允许懒启动）
        r = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "alpha", "tool": "sum"])
        XCTAssertNil(r.object["error"])
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 1)
        XCTAssertTrue(FileManager.default.fileExists(atPath: root.appendingPathComponent("cache/alpha.json").path))
        await manager.shutdown()

        // 重启：新 manager + 同 store → 不 spawn 即可 list/search/describe 并上报 5 条
        let manager2 = MCPManager(
            now: clock.now,
            sleep: { _ in try await Task.sleep(nanoseconds: 3_600_000_000_000) },
            startTimeout: 2.0,
            killGrace: 0.2
        )
        await manager2.configure(store: store)
        let provider2 = MCPMetaToolProvider(manager: manager2)
        let schemas2 = await provider2.toolSchemas()
        XCTAssertEqual(schemas2.count, 5)
        let spawnsBefore = MCPTestSupport.spawnPids(rec).count

        r = try await MCPTestSupport.execProvider(provider2, "list_tools", [:])
        servers = r.object["servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(servers.first?["tool_count"] as? Int, 5)
        XCTAssertNil(servers.first?["uncached"])
        r = try await MCPTestSupport.execProvider(provider2, "search_tools", ["query": "echo"])
        XCTAssertGreaterThan(r.object["total_matches"] as? Int ?? 0, 0)
        r = try await MCPTestSupport.execProvider(provider2, "describe_tool", ["server": "alpha", "tool": "sum"])
        XCTAssertNil(r.object["error"])
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsBefore, "缓存有 schema 时重启后不 spawn")
        await manager2.shutdown()
    }

    // MARK: UC-01 探测→空闲→懒启动→空闲回收

    func testReloadProbesLazyCallAndIdleReap() async throws {
        let rec = MCPTestSupport.tempPath("lazy")
        let entry = try MCPTestSupport.makeEntry("alpha", record: rec)
        let (store, root, manager, clock) = await MCPTestSupport.makeManager(idleTimeoutSecs: 0.05)
        let outcomes = await manager.reload(entries: [entry])
        XCTAssertEqual(outcomes["alpha"], MCPProbeOutcome.success(toolCount: 5))
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 1)
        let probePid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).first)
        let probeGone = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(probePid) }
        XCTAssertTrue(probeGone, "探测临时实例必须停止")
        var snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.state, .idle)
        XCTAssertEqual(snap?.toolCount, 5)
        XCTAssertEqual(snap?.hasCache, true)
        XCTAssertTrue(FileManager.default.fileExists(atPath: root.appendingPathComponent("cache/alpha.json").path))

        let provider = MCPMetaToolProvider(manager: manager)
        let schemas = await provider.toolSchemas()
        XCTAssertEqual(schemas.map(\.name), ["list_tools", "search_tools", "describe_tool", "call_tool", "result_read_more"])
        let listResult = try await MCPTestSupport.execProvider(provider, "list_tools", [:])
        let servers = listResult.object["servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(servers.first?["tool_count"] as? Int, 5)
        let searchResult = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "echo"])
        XCTAssertEqual((searchResult.object["tools"] as? [[String: Any]])?.first?["tool"] as? String, "echo")
        let describeResult = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertNil(describeResult.object["error"])
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 1, "list/search/describe 缓存命中不启动进程")

        let call = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "hi"],
        ])
        XCTAssertNil(call.object["error"])
        XCTAssertEqual(contentText(call.text), "echo:hi")
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 2, "首次 call 才懒启动")
        let runningPid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        XCTAssertTrue(MCPTestSupport.isAlive(runningPid))
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.state, .ready)

        // 空闲回收：注入时钟推进 + 直接调 reapIdle
        clock.advance(0.06)
        await manager.reapIdle()
        let gone = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(runningPid) }
        XCTAssertTrue(gone)
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.state, .idle)
        XCTAssertEqual(snap?.toolCount, 5)
        XCTAssertTrue(FileManager.default.fileExists(atPath: root.appendingPathComponent("cache/alpha.json").path), "缓存保留")
        await manager.shutdown()
    }

    // MARK: UC-03 停用 / 启用

    func testDisableEnableKeepsCacheAndDoesNotPrefetch() async throws {
        let rec = MCPTestSupport.tempPath("toggle")
        let entry = try MCPTestSupport.makeEntry("alpha", record: rec)
        let (store, root, manager, _) = await MCPTestSupport.makeManager()
        try await store.save(entries: [entry])
        _ = await manager.reload(entries: [entry])
        let provider = MCPMetaToolProvider(manager: manager)
        let call1 = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "a"],
        ])
        XCTAssertNil(call1.object["error"])
        let spawnsAfterCall = MCPTestSupport.spawnPids(rec).count
        XCTAssertEqual(spawnsAfterCall, 2)
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        XCTAssertTrue(MCPTestSupport.isAlive(pid))

        let disabledEntries = try await store.setEnabled("alpha", false)
        _ = await manager.reload(entries: disabledEntries)
        let dead = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(pid) }
        XCTAssertTrue(dead, "停用应停进程")
        XCTAssertTrue(FileManager.default.fileExists(atPath: root.appendingPathComponent("cache/alpha.json").path), "停用保留缓存")
        let snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.enabled, false)
        XCTAssertEqual(snap?.state, .disabled)

        let listDir = try await MCPTestSupport.execProvider(provider, "list_tools", [:])
        XCTAssertEqual((listDir.object["servers"] as? [[String: Any]])?.count, 0)
        let listServer = try await MCPTestSupport.execProvider(provider, "list_tools", ["server": "alpha"])
        XCTAssertEqual(listServer.object["error"] as? String, "unknown_server")
        let search = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "echo"])
        XCTAssertEqual(search.object["total_matches"] as? Int, 0)
        let describe = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertEqual(describe.object["error"] as? String, "server_disabled")
        let callDisabled = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertEqual(callDisabled.object["error"] as? String, "server_disabled")
        let schemasDisabled = await provider.toolSchemas()
        XCTAssertTrue(schemasDisabled.isEmpty, "全部停用不上报 mcp")
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsAfterCall, "停用后不 spawn")

        let enabledEntries = try await store.setEnabled("alpha", true)
        _ = await manager.reload(entries: enabledEntries)
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsAfterCall, "重新启用不立即启动")
        let afterEnable = await snapshot(manager, "alpha")
        XCTAssertEqual(afterEnable?.state, .idle)
        XCTAssertEqual(afterEnable?.toolCount, 5)
        let schemasEnabled = await provider.toolSchemas()
        XCTAssertEqual(schemasEnabled.count, 5)
        let call2 = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "b"],
        ])
        XCTAssertEqual(contentText(call2.text), "echo:b")
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsAfterCall + 1, "重新启用后首次调用才启动")
        await manager.shutdown()
    }

    // MARK: UC-04 编辑配置 → 重检测覆盖缓存与索引

    func testEditConfigReprobesOverwritesCacheAndIndex() async throws {
        let rec = MCPTestSupport.tempPath("edit")
        let normal = try MCPTestSupport.makeEntry("alpha", record: rec)
        let (store, root, manager, _) = await MCPTestSupport.makeManager()
        _ = await manager.reload(entries: [normal])
        let provider = MCPMetaToolProvider(manager: manager)
        let call = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "old"],
        ])
        XCTAssertNil(call.object["error"])
        let oldPid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        XCTAssertTrue(MCPTestSupport.isAlive(oldPid))
        let spawnsBefore = MCPTestSupport.spawnPids(rec).count

        let v2 = try MCPTestSupport.makeEntry("alpha", mode: "tools-v2", record: rec)
        try await store.save(entries: [v2])
        let outcomes = await manager.reload(entries: [v2])
        XCTAssertEqual(outcomes["alpha"], MCPProbeOutcome.success(toolCount: 2))
        let oldDead = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(oldPid) }
        XCTAssertTrue(oldDead, "旧实例应停止")
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsBefore + 1, "编辑后独立探测一次")
        let probePid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        let probeDead = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(probePid) }
        XCTAssertTrue(probeDead, "探测临时实例退出")

        let snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.state, .idle)
        XCTAssertEqual(snap?.toolCount, 2)
        let cacheText = try String(contentsOf: root.appendingPathComponent("cache/alpha.json"), encoding: .utf8)
        XCTAssertTrue(cacheText.contains("ping_v2"))
        XCTAssertFalse(cacheText.contains("\"echo\""))

        let oldSearch = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "echo"])
        XCTAssertEqual(oldSearch.object["total_matches"] as? Int, 0)
        let newSearch = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "ping_v2"])
        XCTAssertEqual((newSearch.object["tools"] as? [[String: Any]])?.first?["tool"] as? String, "ping_v2")
        await manager.shutdown()
    }

    // MARK: UC-05 并发首调单飞

    func testConcurrentFirstCallsSingleFlight() async throws {
        let rec = MCPTestSupport.tempPath("singleflight")
        let entry = try MCPTestSupport.makeEntry("alpha", extraArgs: ["--init-delay-ms", "150"], record: rec)
        let (_, _, manager, _) = await MCPTestSupport.makeManager()
        _ = await manager.reload(entries: [entry])
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 1)
        let provider = MCPMetaToolProvider(manager: manager)
        let spawnsBefore = MCPTestSupport.spawnPids(rec).count

        let results: [String] = await withTaskGroup(of: String.self) { group in
            for i in 0..<3 {
                group.addTask {
                    let r = try? await MCPTestSupport.execProvider(provider, "call_tool", [
                        "server": "alpha", "tool": "echo", "arguments": ["text": "\(i)"],
                    ])
                    return r?.text ?? "ERR"
                }
            }
            var out: [String] = []
            for await text in group { out.append(text) }
            return out
        }
        XCTAssertEqual(results.count, 3)
        for text in results {
            XCTAssertNil(MCPTestSupport.jsonObject(text)["error"], "单飞并发调用不应出错：\(text.prefix(200))")
        }
        let texts = Set(results.compactMap { contentText($0) })
        XCTAssertEqual(texts, Set(["echo:0", "echo:1", "echo:2"]))
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsBefore + 1, "并发首调只 spawn 一次")
        XCTAssertEqual(MCPTestSupport.callRecords(rec).count, 3)
        await manager.shutdown()
    }

    // MARK: UC-07 删除服务

    func testRemoveStopsProcessDeletesCacheAndRejectsLaterCalls() async throws {
        let rec = MCPTestSupport.tempPath("remove")
        let entry = try MCPTestSupport.makeEntry("alpha", record: rec)
        let (store, root, manager, _) = await MCPTestSupport.makeManager()
        try await store.save(entries: [entry])
        _ = await manager.reload(entries: [entry])
        let provider = MCPMetaToolProvider(manager: manager)
        let call = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "x"],
        ])
        XCTAssertNil(call.object["error"])
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        XCTAssertTrue(MCPTestSupport.isAlive(pid))
        let cacheURL = root.appendingPathComponent("cache/alpha.json")
        XCTAssertTrue(FileManager.default.fileExists(atPath: cacheURL.path))

        let remaining = try await store.remove("alpha")
        XCTAssertTrue(remaining.isEmpty)
        _ = await manager.reload(entries: remaining)
        let dead = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(pid) }
        XCTAssertTrue(dead)
        XCTAssertFalse(FileManager.default.fileExists(atPath: cacheURL.path), "删除清理缓存")
        let schemas = await provider.toolSchemas()
        XCTAssertTrue(schemas.isEmpty)
        let later = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertEqual(later.object["error"] as? String, "unknown_server")
        let saved = await store.load()
        XCTAssertTrue(saved.isEmpty)
        await manager.shutdown()
    }

    // MARK: UC-08 探测失败不计冷却 / 修复后恢复

    func testProbeFailureDoesNotCountOrCooldownThenFixSucceeds() async throws {
        let rec = MCPTestSupport.tempPath("probefail")
        let hang = try MCPTestSupport.makeEntry("alpha", mode: "hang-handshake", record: rec)
        let (store, _, manager, _) = await MCPTestSupport.makeManager(startTimeout: 0.3)
        let outcomes = await manager.reload(entries: [hang])
        guard case .failure(let reason)? = outcomes["alpha"] else {
            return XCTFail("hang-handshake 探测应失败")
        }
        XCTAssertTrue(reason.contains("超时"))
        var snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.state, .error)
        XCTAssertEqual(snap?.consecutiveFailures, 0, "探测失败不累计失败")
        XCTAssertNil(snap?.cooldownUntil, "探测失败不触发冷却")
        XCTAssertNotNil(snap?.lastError)
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 1)

        // 重新检测同样不计失败/冷却
        let second = await manager.redetect("alpha")
        guard case .failure = second else { return XCTFail("redetect 应失败") }
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.consecutiveFailures, 0)
        XCTAssertNil(snap?.cooldownUntil)
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 2)

        // 修好命令/参数 → 保存探测成功
        let fixed = try MCPTestSupport.makeEntry("alpha", mode: "normal", record: rec)
        try await store.save(entries: [fixed])
        let fixedOutcomes = await manager.reload(entries: [fixed])
        XCTAssertEqual(fixedOutcomes["alpha"], MCPProbeOutcome.success(toolCount: 5))
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.state, .idle)
        XCTAssertNil(snap?.lastError)
        XCTAssertEqual(snap?.toolCount, 5)
        await manager.shutdown()
    }

    // MARK: UC-09 外部 kill → pending 立即失败 → 下次自愈

    func testExternalKillFailsPendingAndNextCallSelfHeals() async throws {
        let rec = MCPTestSupport.tempPath("kill")
        let gate = MCPTestSupport.tempPath("kill-gate")
        let entry = try MCPTestSupport.makeEntry("alpha", mode: "gate-call", record: rec)
        let (_, _, manager, _) = await MCPTestSupport.makeManager()
        _ = await manager.reload(entries: [entry])
        let provider = MCPMetaToolProvider(manager: manager)
        let spawnsBefore = MCPTestSupport.spawnPids(rec).count

        // 先启动服务并让其 ready（一次快速 call 不阻塞：提前建 gate）
        try Data().write(to: URL(fileURLWithPath: gate))
        let warm = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "warm", "gate": gate],
        ])
        XCTAssertNil(warm.object["error"])
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        XCTAssertTrue(MCPTestSupport.isAlive(pid))

        // 删除 gate 文件让下一次 call 阻塞；再 kill -9 进程
        try FileManager.default.removeItem(atPath: gate)
        let pendingTask = Task {
            try? await MCPTestSupport.execProvider(provider, "call_tool", [
                "server": "alpha", "tool": "echo", "arguments": ["text": "blocked", "gate": gate],
            ], deadline: 5)
        }
        let callSeen = await MCPTestSupport.waitUntil {
            MCPTestSupport.callRecords(rec).contains { ($0["tool"] as? String) == "echo" }
        }
        XCTAssertTrue(callSeen)
        // 等第二个 call 记录出现（warm + blocked）
        let secondCallSeen = await MCPTestSupport.waitUntil {
            MCPTestSupport.callRecords(rec).count >= 2
        }
        XCTAssertTrue(secondCallSeen)
        kill(pid, SIGKILL)
        let pendingResult = await pendingTask.value
        let pendingText = pendingResult?.text ?? ""
        XCTAssertEqual(errorCode(pendingText), "server_unavailable", "pending 应立即失败：\(pendingText.prefix(200))")
        let errSnap = await snapshot(manager, "alpha")
        XCTAssertEqual(errSnap?.state, .error)
        XCTAssertNotNil(errSnap?.lastError)
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsBefore + 1)

        // 下次调用自动重启（gate 已建 → 成功）
        try Data().write(to: URL(fileURLWithPath: gate))
        let healed = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "heal", "gate": gate],
        ], deadline: 3)
        XCTAssertNil(healed.object["error"], "\(healed.text.prefix(200))")
        XCTAssertTrue((contentText(healed.text) ?? "").contains("heal"))
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsBefore + 2)
        let readySnap = await snapshot(manager, "alpha")
        XCTAssertEqual(readySnap?.state, .ready)
        await manager.shutdown()
    }

    // MARK: UC-10 握手超时 → 失败计数 → 60s 冷却 → 解除

    func testHandshakeTimeoutCountsFailuresCooldownAndResetPaths() async throws {
        let rec = MCPTestSupport.tempPath("cooldown")
        let hang = try MCPTestSupport.makeEntry("alpha", mode: "hang-handshake", record: rec)
        let (store, _, manager, clock) = try await MCPTestSupport.makeLoadedManager(entries: [hang], startTimeout: 0.3)
        _ = store
        let provider = MCPMetaToolProvider(manager: manager)

        // 第一次 ensureRunning 失败
        var r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertEqual(r.object["error"] as? String, "server_unavailable")
        var snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.consecutiveFailures, 1)
        XCTAssertNil(snap?.cooldownUntil)
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 1)

        // 第二次失败 → 进入 60s 冷却
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertEqual(r.object["error"] as? String, "server_unavailable")
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.consecutiveFailures, 2)
        let expectedCooldown = clock.now().addingTimeInterval(60)
        XCTAssertEqual(snap?.cooldownUntil, expectedCooldown)
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 2)

        // 冷却内：快速返回 server_cooldown + 上次原因，不 spawn
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertEqual(r.object["error"] as? String, "server_cooldown")
        XCTAssertTrue((r.object["message"] as? String ?? "").contains("上次失败原因"))
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 2)

        // 推进 60.1s → 允许重新 spawn
        clock.advance(60.1)
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertEqual(r.object["error"] as? String, "server_unavailable")
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 3)
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.cooldownUntil, clock.now().addingTimeInterval(60))

        // 开关/编辑/重新检测立即清冷却与失败计数
        _ = await manager.setEnabled("alpha", false)
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.consecutiveFailures, 0)
        XCTAssertNil(snap?.cooldownUntil)
        _ = await manager.setEnabled("alpha", true)
        let redetect = await manager.redetect("alpha")
        guard case .failure = redetect else { return XCTFail("redetect 应失败") }
        snap = await snapshot(manager, "alpha")
        XCTAssertEqual(snap?.consecutiveFailures, 0)
        XCTAssertNil(snap?.cooldownUntil)
        await manager.shutdown()
    }

    // MARK: UC-11 调用超时 → 杀实例 → 下轮重启成功

    func testCallTimeoutKillsInstanceAndNextCallRestarts() async throws {
        let rec = MCPTestSupport.tempPath("calltimeout")
        let gate = MCPTestSupport.tempPath("calltimeout-gate")
        let entry = try MCPTestSupport.makeEntry("alpha", mode: "gate-call", record: rec)
        let (_, _, manager, _) = await MCPTestSupport.makeManager(startTimeout: 2.0, killGrace: 0.2)
        _ = await manager.reload(entries: [entry])
        let provider = MCPMetaToolProvider(manager: manager)
        let spawnsBefore = MCPTestSupport.spawnPids(rec).count

        let timed = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "never", "gate": gate],
        ], deadline: 0.4)
        XCTAssertEqual(timed.object["error"] as? String, "call_timeout")
        XCTAssertTrue((timed.object["message"] as? String ?? "").contains("超时"))
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        let dead = await MCPTestSupport.waitUntil(timeout: 2) { !MCPTestSupport.isAlive(pid) }
        XCTAssertTrue(dead, "超时应杀死实例")
        let firstCallPidIndex = MCPTestSupport.spawnPids(rec).count
        XCTAssertEqual(firstCallPidIndex, spawnsBefore + 1)
        let afterTimeout = await snapshot(manager, "alpha")
        XCTAssertNotEqual(afterTimeout?.state, .ready)
        XCTAssertEqual(afterTimeout?.hasCache, true)

        // 下次调用自动重启成功（建 gate）
        try Data().write(to: URL(fileURLWithPath: gate))
        let ok = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "alpha", "tool": "echo", "arguments": ["text": "next", "gate": gate],
        ], deadline: 3)
        XCTAssertNil(ok.object["error"], "\(ok.text.prefix(200))")
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, spawnsBefore + 2)
        await manager.shutdown()
    }

    // MARK: UC-12 250KB 结果分页

    func testBigResultPaginationRoundTripAndTokenBinding() async throws {
        let rec = MCPTestSupport.tempPath("bigresult")
        let entry = try MCPTestSupport.makeEntry("big", mode: "big-result", record: rec)
        let (_, _, manager, _) = await MCPTestSupport.makeManager()
        _ = await manager.reload(entries: [entry])
        let provider = MCPMetaToolProvider(manager: manager)
        let first = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "big", "tool": "echo", "arguments": ["text": "x"],
        ], budget: 20000, deadline: 3)
        let firstObj = first.object
        XCTAssertEqual(firstObj["truncated"] as? Bool, true)
        let token = try XCTUnwrap(firstObj["page_token"] as? String)
        let chunk = firstObj["chunk"] as? String ?? ""
        let total = Int(chunk.split(separator: "/").last ?? "") ?? 0
        XCTAssertGreaterThan(total, 1)
        XCTAssertEqual(chunk, "1/\(total)")
        XCTAssertLessThanOrEqual((firstObj["content"] as? String)?.utf8.count ?? 0, 20000 * 80 / 100)

        // 错 token / 缺参数 / 越界被拒
        var bad = try await MCPTestSupport.execProvider(provider, "result_read_more", ["cursor": 2, "page_token": "bogus"])
        XCTAssertEqual(bad.object["error"] as? String, "invalid_arguments")
        bad = try await MCPTestSupport.execProvider(provider, "result_read_more", ["cursor": total + 5, "page_token": token])
        XCTAssertEqual(bad.object["error"] as? String, "invalid_arguments")
        bad = try await MCPTestSupport.execProvider(provider, "result_read_more", ["cursor": 2])
        XCTAssertEqual(bad.object["error"] as? String, "invalid_arguments")

        // 逐页拼回 = 首页 content + cursor 2..total
        var pieces: [String] = [try XCTUnwrap(firstObj["content"] as? String)]
        if total >= 2 {
            for cursor in 2...total {
                let page = try await MCPTestSupport.execProvider(provider, "result_read_more", ["cursor": cursor, "page_token": token])
                XCTAssertNil(page.object["error"], "cursor \(cursor): \(page.text.prefix(200))")
                XCTAssertEqual(page.object["chunk"] as? String, "\(cursor)/\(total)")
                XCTAssertEqual(page.object["has_more"] as? Bool, cursor < total)
                pieces.append(try XCTUnwrap(page.object["content"] as? String))
            }
        }
        let rebuilt = pieces.joined()
        let parsed = try JSONSerialization.jsonObject(with: Data(rebuilt.utf8)) as? [String: Any]
        let content = parsed?["content"] as? [[String: Any]]
        let text = try XCTUnwrap(content?.first?["text"] as? String)
        XCTAssertEqual(text.count, 250 * 1024)
        XCTAssertTrue(text.allSatisfy { $0 == "A" })

        // 被覆盖 token：发起新调用后旧 token 失效
        let second = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "big", "tool": "echo", "arguments": ["text": "y"],
        ], budget: 20000, deadline: 3)
        let token2 = try XCTUnwrap(second.object["page_token"] as? String)
        XCTAssertNotEqual(token, token2)
        let stale = try await MCPTestSupport.execProvider(provider, "result_read_more", ["cursor": 2, "page_token": token])
        XCTAssertEqual(stale.object["error"] as? String, "invalid_arguments")
        await manager.shutdown()
    }

    // MARK: UC-13 畸形 stdout / stderr 环 / 超长行

    func testMalformedStdoutStderrRingAndHugeLineIsolation() async throws {
        let recBad = MCPTestSupport.tempPath("malformed")
        let recHuge = MCPTestSupport.tempPath("hugeline")
        let recNormal = MCPTestSupport.tempPath("normal")
        let malformed = try MCPTestSupport.makeEntry("malformed", mode: "malformed-stdout", record: recBad)
        let huge = try MCPTestSupport.makeEntry("huge", mode: "huge-line", record: recHuge)
        let normal = try MCPTestSupport.makeEntry("normal", mode: "normal", record: recNormal)
        let (_, _, manager, _) = await MCPTestSupport.makeManager(startTimeout: 2.0, killGrace: 0.2)
        let outcomes = await manager.reload(entries: [malformed, huge, normal])
        XCTAssertEqual(outcomes["malformed"], MCPProbeOutcome.success(toolCount: 5))
        XCTAssertEqual(outcomes["huge"], MCPProbeOutcome.success(toolCount: 5))
        XCTAssertEqual(outcomes["normal"], MCPProbeOutcome.success(toolCount: 5))
        let provider = MCPMetaToolProvider(manager: manager)

        let malCall = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "malformed", "tool": "echo", "arguments": ["text": "ok"],
        ], deadline: 3)
        XCTAssertNil(malCall.object["error"], "\(malCall.text.prefix(200))")
        XCTAssertEqual(contentText(malCall.text), "echo:ok")
        let malSnap = await snapshot(manager, "malformed")
        XCTAssertGreaterThanOrEqual(malSnap?.invalidLines ?? 0, 5)
        let tail = malSnap?.stderrTail ?? []
        XCTAssertEqual(tail.count, 20, "stderr 环形只保留最后 20 行")
        XCTAssertEqual(tail.first, "err-line-11")
        XCTAssertEqual(tail.last?.count, 500, "单行截断 500 字节")
        XCTAssertEqual(tail.last, String(repeating: "E", count: 500))
        XCTAssertTrue(tail.allSatisfy { $0.utf8.count <= 500 })

        // >1MB 单行：丢弃并记 invalidLines，不 OOM；不挂起
        let hugeCall = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "huge", "tool": "echo", "arguments": ["text": "h"],
        ], deadline: 0.5)
        XCTAssertEqual(hugeCall.object["error"] as? String, "call_timeout")
        let hugeSnap = await snapshot(manager, "huge")
        XCTAssertGreaterThan(hugeSnap?.invalidLines ?? 0, 0, "超长行丢弃并记录")

        // 同一 manager 下另一个服务不受影响
        let normalCall = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "normal", "tool": "echo", "arguments": ["text": "fine"],
        ], deadline: 3)
        XCTAssertEqual(contentText(normalCall.text), "echo:fine")

        // exit-on-call：调用中退出 → 可读错误 + 下次自动重试
        let recExit = MCPTestSupport.tempPath("exitcall")
        let exitEntry = try MCPTestSupport.makeEntry("exiter", mode: "exit-on-call", record: recExit)
        let loaded = try await MCPTestSupport.makeLoadedManager(entries: [exitEntry])
        _ = await loaded.manager.reload(entries: [exitEntry])
        let exitProvider = MCPMetaToolProvider(manager: loaded.manager)
        let exitCall = try await MCPTestSupport.execProvider(exitProvider, "call_tool", [
            "server": "exiter", "tool": "echo", "arguments": ["text": "x"],
        ], deadline: 3)
        XCTAssertEqual(exitCall.object["error"] as? String, "server_unavailable")
        let exitSnap = await snapshot(loaded.manager, "exiter")
        XCTAssertEqual(exitSnap?.state, .error)
        let spawnsAfterExit = MCPTestSupport.spawnPids(recExit).count
        _ = try await MCPTestSupport.execProvider(exitProvider, "call_tool", [
            "server": "exiter", "tool": "echo", "arguments": ["text": "y"],
        ], deadline: 3)
        XCTAssertEqual(MCPTestSupport.spawnPids(recExit).count, spawnsAfterExit + 1, "下次调用自动重启重试")
        await loaded.manager.shutdown()
        await manager.shutdown()
    }

    // MARK: UC-15 运行中编辑 / 删除

    func testEditAndRemoveDuringInFlightGateCall() async throws {
        let gateEdit = MCPTestSupport.tempPath("gate-edit")
        let recEdit = MCPTestSupport.tempPath("inflight-edit")
        let gate = try MCPTestSupport.makeEntry("editable", mode: "gate-call", record: recEdit)
        let (store, _, manager, _) = await MCPTestSupport.makeManager(startTimeout: 2.0, killGrace: 0.2)
        _ = await manager.reload(entries: [gate])
        let provider = MCPMetaToolProvider(manager: manager)
        let editTask = Task {
            try? await MCPTestSupport.execProvider(provider, "call_tool", [
                "server": "editable", "tool": "echo", "arguments": ["text": "blocked", "gate": gateEdit],
            ], deadline: 5)
        }
        let seen = await MCPTestSupport.waitUntil { MCPTestSupport.callRecords(recEdit).count >= 1 }
        XCTAssertTrue(seen)
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(recEdit).last)
        XCTAssertTrue(MCPTestSupport.isAlive(pid))
        let v2 = try MCPTestSupport.makeEntry("editable", mode: "tools-v2", record: recEdit)
        try await store.save(entries: [v2])
        let editOutcomes = await manager.reload(entries: [v2])
        XCTAssertEqual(editOutcomes["editable"], MCPProbeOutcome.success(toolCount: 2))
        let editResult = await editTask.value
        let editText = editResult?.text ?? ""
        XCTAssertEqual(errorCode(editText), "configuration_changed", "in-flight 编辑应以 configuration_changed 失败：\(editText.prefix(200))")
        let dead = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(pid) }
        XCTAssertTrue(dead, "运行中编辑应停止旧实例")
        let search = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "ping_v2"])
        XCTAssertEqual((search.object["tools"] as? [[String: Any]])?.first?["tool"] as? String, "ping_v2")
        await manager.shutdown()

        // 运行中删除 → server_removed；之后新调用 unknown_server
        let recDel = MCPTestSupport.tempPath("inflight-del")
        let gateDel = MCPTestSupport.tempPath("gate-del")
        let delEntry = try MCPTestSupport.makeEntry("removable", mode: "gate-call", record: recDel)
        let manager2 = MCPManager(startTimeout: 2.0, killGrace: 0.2)
        let store2 = MCPConfigStore(rootDirectory: URL(fileURLWithPath: MCPTestSupport.tempPath("inflight-del-store")))
        _ = await manager2.configure(store: store2)
        try await store2.save(entries: [delEntry])
        _ = await manager2.reload(entries: [delEntry])
        let provider2 = MCPMetaToolProvider(manager: manager2)
        let delTask = Task {
            try? await MCPTestSupport.execProvider(provider2, "call_tool", [
                "server": "removable", "tool": "echo", "arguments": ["text": "blocked", "gate": gateDel],
            ], deadline: 5)
        }
        let seen2 = await MCPTestSupport.waitUntil { MCPTestSupport.callRecords(recDel).count >= 1 }
        XCTAssertTrue(seen2)
        let pid2 = try XCTUnwrap(MCPTestSupport.spawnPids(recDel).last)
        XCTAssertTrue(MCPTestSupport.isAlive(pid2))
        let remaining = try await store2.remove("removable")
        _ = await manager2.reload(entries: remaining)
        let delResult = await delTask.value
        let delText = delResult?.text ?? ""
        XCTAssertEqual(errorCode(delText), "server_removed", "in-flight 删除应以 server_removed 失败：\(delText.prefix(200))")
        let dead2 = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(pid2) }
        XCTAssertTrue(dead2)
        let after = try await MCPTestSupport.execProvider(provider2, "call_tool", ["server": "removable", "tool": "echo"])
        XCTAssertEqual(after.object["error"] as? String, "unknown_server")
        await manager2.shutdown()
    }

    // MARK: UC-16 / 探针 P1 退出清理与孤儿进程

    func testShutdownKillsAllProcessesIncludingChildSpawnerChild() async throws {
        let recNormal = MCPTestSupport.tempPath("shutdown-normal")
        let recChild = MCPTestSupport.tempPath("shutdown-child")
        let normal = try MCPTestSupport.makeEntry("normal", mode: "normal", record: recNormal)
        let child = try MCPTestSupport.makeEntry("child", mode: "child-spawner", record: recChild)
        let (_, _, manager, _) = await MCPTestSupport.makeManager(startTimeout: 2.0, killGrace: 0.2)
        let outcomes = await manager.reload(entries: [normal, child])
        XCTAssertEqual(outcomes["normal"], MCPProbeOutcome.success(toolCount: 5))
        XCTAssertEqual(outcomes["child"], MCPProbeOutcome.success(toolCount: 5))
        let provider = MCPMetaToolProvider(manager: manager)
        let c1 = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "normal", "tool": "echo", "arguments": ["text": "1"],
        ], deadline: 3)
        let c2 = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "child", "tool": "echo", "arguments": ["text": "2"],
        ], deadline: 3)
        XCTAssertNil(c1.object["error"])
        XCTAssertNil(c2.object["error"])
        let runningNormalPid = try XCTUnwrap(MCPTestSupport.spawnPids(recNormal).last)
        let runningChildPid = try XCTUnwrap(MCPTestSupport.spawnPids(recChild).last)
        let childPids = MCPTestSupport.childPids(recChild)
        let lastChildPid = try XCTUnwrap(childPids.last)
        XCTAssertTrue(MCPTestSupport.isAlive(runningNormalPid))
        XCTAssertTrue(MCPTestSupport.isAlive(runningChildPid))
        XCTAssertTrue(MCPTestSupport.isAlive(lastChildPid), "child-spawner 应派生长期子进程")

        await manager.shutdown()
        await manager.shutdown() // 幂等
        let allPids = MCPTestSupport.spawnPids(recNormal) + MCPTestSupport.spawnPids(recChild) + childPids
        let allGone = await MCPTestSupport.waitUntil(timeout: 3) {
            allPids.allSatisfy { !MCPTestSupport.isAlive($0) }
        }
        let alivePids = allPids.filter { MCPTestSupport.isAlive($0) }
        XCTAssertTrue(allGone, "退出后仍有残留进程：\(alivePids)")
    }

    // MARK: LRU（maxConcurrent=3）与并发已满

    func testLRUEvictsOldestIdleReadyAndReportsWhenAllBusy() async throws {
        let rec = MCPTestSupport.tempPath("lru")
        let entries = try ["a", "b", "c", "d"].map { try MCPTestSupport.makeEntry($0, record: rec) }
        let (_, _, manager, clock) = await MCPTestSupport.makeManager(maxConcurrent: 3)
        _ = await manager.reload(entries: entries)
        let provider = MCPMetaToolProvider(manager: manager)
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 4, "4 个探测临时实例")

        for (i, name) in ["a", "b", "c"].enumerated() {
            clock.advance(Double(i))
            let r = try await MCPTestSupport.execProvider(provider, "call_tool", [
                "server": name, "tool": "echo", "arguments": ["text": name],
            ], deadline: 3)
            XCTAssertNil(r.object["error"], "\(name): \(r.text.prefix(120))")
        }
        clock.advance(1)
        let dResult = try await MCPTestSupport.execProvider(provider, "call_tool", [
            "server": "d", "tool": "echo", "arguments": ["text": "d"],
        ], deadline: 3)
        XCTAssertNil(dResult.object["error"], "\(dResult.text.prefix(120))")
        XCTAssertEqual(MCPTestSupport.spawnPids(rec).count, 8)
        let aSnap = await snapshot(manager, "a")
        let dSnap = await snapshot(manager, "d")
        XCTAssertEqual(aSnap?.state, .idle, "最久未用的空闲实例 a 被淘汰")
        XCTAssertEqual(dSnap?.state, .ready)
        await manager.shutdown()

        // 全部在忙（maxConcurrent=1）：返回可读并发已满错误，不误杀 in-flight
        let gateA = MCPTestSupport.tempPath("busy-gate-a")
        let gateB = MCPTestSupport.tempPath("busy-gate-b")
        let entryA = try MCPTestSupport.makeEntry("ga", mode: "gate-call")
        let entryB = try MCPTestSupport.makeEntry("gb", mode: "gate-call")
        let busy = MCPManager(maxConcurrent: 1, startTimeout: 2.0, killGrace: 0.2)
        _ = await busy.configure(store: MCPConfigStore(rootDirectory: URL(fileURLWithPath: MCPTestSupport.tempPath("busy-store"))))
        _ = await busy.reload(entries: [entryA, entryB])
        let busyProvider = MCPMetaToolProvider(manager: busy)
        let callA = Task {
            try? await MCPTestSupport.execProvider(busyProvider, "call_tool", [
                "server": "ga", "tool": "echo", "arguments": ["text": "a", "gate": gateA],
            ], deadline: 5)
        }
        try? await Task.sleep(nanoseconds: 150_000_000)
        let callB = try await MCPTestSupport.execProvider(busyProvider, "call_tool", [
            "server": "gb", "tool": "echo", "arguments": ["text": "b", "gate": gateB],
        ], deadline: 2)
        XCTAssertEqual(callB.object["error"] as? String, "server_unavailable")
        XCTAssertTrue((callB.object["message"] as? String ?? "").contains("并发已满"), "\(callB.text.prefix(200))")

        try Data().write(to: URL(fileURLWithPath: gateA))
        let aResult = await callA.value
        XCTAssertNil(aResult?.object["error"], "in-flight 不应被误杀：\(aResult?.text.prefix(120) ?? "")")
        try Data().write(to: URL(fileURLWithPath: gateB))
        let bResult = try await MCPTestSupport.execProvider(busyProvider, "call_tool", [
            "server": "gb", "tool": "echo", "arguments": ["text": "b", "gate": gateB],
        ], deadline: 3)
        XCTAssertNil(bResult.object["error"], "\(bResult.text.prefix(200))")
        await busy.shutdown()
    }

    // MARK: UC-27 缓存损坏 / 孤儿 / 边界

    func testCacheCorruptionIsolationOrphanCleanupAndEnsureCatalogCooldown() async throws {
        let recA = MCPTestSupport.tempPath("cache-a")
        let recB = MCPTestSupport.tempPath("cache-b")
        let a = try MCPTestSupport.makeEntry("alpha", record: recA)
        let b = try MCPTestSupport.makeEntry("beta", record: recB)
        let (store, root, manager, _) = await MCPTestSupport.makeManager()
        try await store.save(entries: [a, b])
        _ = await manager.reload(entries: [a, b])
        XCTAssertTrue(FileManager.default.fileExists(atPath: root.appendingPathComponent("cache/alpha.json").path))
        await manager.shutdown()

        // 损坏 alpha 缓存 + 放一个孤儿缓存
        try Data("garbage".utf8).write(to: root.appendingPathComponent("cache/alpha.json"))
        let orphanURL = root.appendingPathComponent("cache/orphan.json")
        try Data(#"{"version":1,"name":"orphan","tools":[],"fetched_at":"x"}"#.utf8).write(to: orphanURL)
        let spawnsBefore = MCPTestSupport.spawnPids(recA).count

        let manager2 = MCPManager(startTimeout: 2.0, killGrace: 0.2)
        await manager2.configure(store: store)
        let provider = MCPMetaToolProvider(manager: manager2)
        let r = try await MCPTestSupport.execProvider(provider, "list_tools", [:])
        let servers = r.object["servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(servers.map { $0["server"] as? String }, ["alpha", "beta"])
        XCTAssertEqual(servers[0]["uncached"] as? Bool, true)
        XCTAssertEqual(servers[0]["tool_count"] as? Int, 0)
        XCTAssertEqual(servers[1]["tool_count"] as? Int, 5)
        XCTAssertEqual(MCPTestSupport.spawnPids(recA).count, spawnsBefore, "损坏缓存不 spawn")

        // 后续保存清理孤儿缓存
        try await store.save(entries: [a, b])
        XCTAssertFalse(FileManager.default.fileExists(atPath: orphanURL.path), "保存清理孤儿缓存")

        // describe 无缓存 → ensureCatalog live 拉取修复
        let desc = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "alpha", "tool": "sum"])
        XCTAssertNil(desc.object["error"])
        XCTAssertEqual(MCPTestSupport.spawnPids(recA).count, spawnsBefore + 1)
        await manager2.shutdown()

        // ensureCatalog 连续失败 2 次 → 冷却；冷却内不再 spawn（server_cooldown）
        let recCrash = MCPTestSupport.tempPath("crash")
        let crash = try MCPTestSupport.makeEntry("crashy", mode: "crash-on-start", record: recCrash)
        let (store3, _, manager3, _) = await MCPTestSupport.makeManager(cooldownSecs: 60, startTimeout: 0.3)
        let probeOutcomes = await manager3.reload(entries: [crash])
        guard case .failure? = probeOutcomes["crashy"] else { return XCTFail("crash-on-start 探测应失败") }
        let snapAfterProbe = await snapshot(manager3, "crashy")
        XCTAssertEqual(snapAfterProbe?.consecutiveFailures, 0)
        XCTAssertNil(snapAfterProbe?.cooldownUntil)
        let provider3 = MCPMetaToolProvider(manager: manager3)
        let spawnCountAfterProbe = MCPTestSupport.spawnPids(recCrash).count

        let d1 = try await MCPTestSupport.execProvider(provider3, "describe_tool", ["server": "crashy", "tool": "x"])
        XCTAssertEqual(d1.object["error"] as? String, "server_unavailable")
        let d2 = try await MCPTestSupport.execProvider(provider3, "describe_tool", ["server": "crashy", "tool": "x"])
        XCTAssertEqual(d2.object["error"] as? String, "server_unavailable")
        let snapCooldown = await snapshot(manager3, "crashy")
        XCTAssertEqual(snapCooldown?.consecutiveFailures, 2)
        XCTAssertNotNil(snapCooldown?.cooldownUntil)
        let spawnsAtCooldown = MCPTestSupport.spawnPids(recCrash).count
        XCTAssertEqual(spawnsAtCooldown, spawnCountAfterProbe + 2)
        let d3 = try await MCPTestSupport.execProvider(provider3, "describe_tool", ["server": "crashy", "tool": "x"])
        XCTAssertEqual(d3.object["error"] as? String, "server_cooldown")
        XCTAssertTrue((d3.object["message"] as? String ?? "").contains("上次失败原因"))
        XCTAssertEqual(MCPTestSupport.spawnPids(recCrash).count, spawnsAtCooldown, "冷却内不再 spawn")
        await manager3.shutdown()
        _ = store3
    }

    // MARK: UC-21 / UC-27 big-schema 降级、oversize 缓存降级 + live 拉取

    func testBigSchemaDegradesAndOversizeCatalogCacheIsOmittedThenLiveDescribe() async throws {
        let recBig = MCPTestSupport.tempPath("bigschema")
        let bigSchema = try MCPTestSupport.makeEntry("bigschema", mode: "big-schema", record: recBig)
        let (_, _, manager, _) = await MCPTestSupport.makeManager()
        let outcomes = await manager.reload(entries: [bigSchema])
        XCTAssertEqual(outcomes["bigschema"], MCPProbeOutcome.success(toolCount: 2))
        let provider = MCPMetaToolProvider(manager: manager)
        let spawnsBefore = MCPTestSupport.spawnPids(recBig).count
        let desc = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "bigschema", "tool": "big_schema_tool"])
        XCTAssertEqual(desc.object["degraded"] as? Bool, true)
        XCTAssertEqual(desc.object["required"] as? [String], ["field_000"])
        let props = desc.object["properties"] as? [String: String]
        XCTAssertEqual(props?["field_000"], "string")
        XCTAssertEqual(MCPTestSupport.spawnPids(recBig).count, spawnsBefore, "缓存有 schema 时 describe 不 spawn")
        await manager.shutdown()

        let recOver = MCPTestSupport.tempPath("oversize")
        let oversize = try MCPTestSupport.makeEntry("oversize", mode: "oversize-catalog", record: recOver)
        let (store2, root2, manager2, _) = await MCPTestSupport.makeManager()
        let overOutcomes = await manager2.reload(entries: [oversize])
        XCTAssertEqual(overOutcomes["oversize"], MCPProbeOutcome.success(toolCount: 20))
        let snap = await snapshot(manager2, "oversize")
        XCTAssertEqual(snap?.schemasOmitted, true)
        XCTAssertEqual(snap?.toolCount, 20)
        XCTAssertEqual(snap?.hasCache, true)

        // 磁盘缓存为降级形态（工具只存名字+描述）
        let cacheData = try Data(contentsOf: root2.appendingPathComponent("cache/oversize.json"))
        let cacheObj = MCPTestSupport.jsonObject(cacheData)
        XCTAssertEqual(cacheObj["schemas_omitted"] as? Bool, true)
        let cachedTools = cacheObj["tools"] as? [[String: Any]] ?? []
        XCTAssertEqual(cachedTools.count, 20)
        XCTAssertNil(cachedTools.first?["input_schema"])

        // describe 触发 ensureCatalog live 拉取（新 spawn）
        let provider2 = MCPMetaToolProvider(manager: manager2)
        let spawnsBeforeLive = MCPTestSupport.spawnPids(recOver).count
        let live = try await MCPTestSupport.execProvider(provider2, "describe_tool", ["server": "oversize", "tool": "big_00"])
        XCTAssertNil(live.object["error"], "\(live.text.prefix(200))")
        let liveSchema = live.object["input_schema"] as? [String: Any]
        let liveProps = liveSchema?["properties"] as? [String: Any]
        XCTAssertNotNil(liveProps?["arg_00"], "live 拉取应拿到完整 schema")
        XCTAssertEqual(MCPTestSupport.spawnPids(recOver).count, spawnsBeforeLive + 1, "降级缓存 describe 走 live 拉取")
        // 再 describe 一次：服务已在跑，不再 spawn
        let again = try await MCPTestSupport.execProvider(provider2, "describe_tool", ["server": "oversize", "tool": "big_00"])
        XCTAssertNil(again.object["error"])
        XCTAssertEqual(MCPTestSupport.spawnPids(recOver).count, spawnsBeforeLive + 1)

        // 保存清理孤儿缓存文件
        let orphan = root2.appendingPathComponent("cache/ghost.json")
        try Data("{}".utf8).write(to: orphan)
        try await store2.save(entries: [oversize])
        XCTAssertFalse(FileManager.default.fileExists(atPath: orphan.path))
        await manager2.shutdown()
    }
    // MARK: 补充：配置快照 / manager 直接 API / 无 store 路径 / 启动失败

    func testManagerDirectAPIsAndConfigSnapshotAndSpawnFailure() async throws {
        // config.servers 初值快照（configure 后被 store 空配置覆盖）
        let rec = MCPTestSupport.tempPath("manager-direct")
        let entry = try MCPTestSupport.makeEntry("alpha", record: rec, description: "d")
        let cfgServer = entry.toRuntimeConfig()
        let withConfig = MCPManager(config: MCPManagerConfig(maxConcurrent: 3, servers: [cfgServer]))
        var snap = await withConfig.snapshots()
        XCTAssertEqual(snap.first?.name, "alpha")
        XCTAssertEqual(snap.first?.command, entry.command)
        let (emptyStore, _) = MCPTestSupport.makeStore()
        await withConfig.configure(store: emptyStore)
        let current = await withConfig.currentEntries()
        XCTAssertTrue(current.isEmpty)
        let missingRemoved = await withConfig.remove("missing")
        XCTAssertFalse(missingRemoved)
        await withConfig.shutdown()

        // 无 store 的 manager：reload → probe（persistCatalog 无 store 分支）→ 调用
        let bare = MCPManager(startTimeout: 2.0, killGrace: 0.2)
        let bareEntry = try MCPTestSupport.makeEntry("bare", extraArgs: ["--mode", "normal"], record: rec)
        _ = await bare.reload(entries: [bareEntry])
        let bareResult = await bare.callTool(server: "bare", tool: "echo", arguments: ["text": "x"], deadlineSecs: 3)
        XCTAssertNil(MCPTestSupport.jsonObject(bareResult)["error"], "\(bareResult.prefix(200))")
        let removed = await bare.remove("bare")
        XCTAssertTrue(removed)
        let removedAgain = await bare.remove("bare")
        XCTAssertFalse(removedAgain)
        let afterRemove = await bare.callTool(server: "bare", tool: "echo", arguments: [:])
        XCTAssertEqual(MCPTestSupport.jsonObject(afterRemove)["error"] as? String, "unknown_server")
        await bare.shutdown()

        // redetect 未知 / 停用
        let (_, _, mgr, _) = await MCPTestSupport.makeManager()
        let unknownOutcome = await mgr.redetect("nope")
        guard case .failure(let reason) = unknownOutcome else { return XCTFail("未知服务应失败") }
        XCTAssertTrue(reason.contains("未找到"))
        let disabled = try MCPTestSupport.makeEntry("off", enabled: false)
        _ = await mgr.reload(entries: [disabled])
        let disabledOutcome = await mgr.redetect("off")
        guard case .failure(let reason2) = disabledOutcome else { return XCTFail("停用服务应失败") }
        XCTAssertEqual(reason2, "服务已停用")
        // reload 配置变更（停用状态）清缓存 + 无探测；启用后状态 idle uncached
        let (store2, _, mgr2, _) = await MCPTestSupport.makeManager()
        let e1 = try MCPTestSupport.makeEntry("alpha")
        _ = await mgr2.reload(entries: [e1])
        let disabledChanged = MCPServerEntry(name: "alpha", command: e1.command, args: e1.args + ["--init-delay-ms", "1"], enabled: false)
        _ = await mgr2.reload(entries: [disabledChanged])
        let reEnabled = MCPServerEntry(name: "alpha", command: disabledChanged.command, args: disabledChanged.args + ["--tool-desc-len", "0"], enabled: true)
        _ = await mgr2.reload(entries: [reEnabled])
        let reSnap = await snapshot(mgr2, "alpha")
        XCTAssertEqual(reSnap?.state, .idle)
        XCTAssertEqual(reSnap?.hasCache, false, "运行期配置变更后缓存作废，重新启用不自动探测")
        // describe 时 ensureCatalog 走懒启动成功；缓存已有后不存在的工具 → tool_not_available
        let described = try await MCPTestSupport.execProvider(MCPMetaToolProvider(manager: mgr2), "describe_tool", ["server": "alpha", "tool": "echo"])
        XCTAssertNil(described.object["error"], "\(described.text.prefix(200))")
        XCTAssertNotNil(described.object["input_schema"])
        let missing = try await MCPTestSupport.execProvider(MCPMetaToolProvider(manager: mgr2), "describe_tool", ["server": "alpha", "tool": "no_such_tool"])
        XCTAssertEqual(missing.object["error"] as? String, "tool_not_available")
        await mgr2.shutdown()
        _ = store2

        // 命令不存在 → /usr/bin/env 立即退出，握手失败可读错误 + lastError 原因
        let (_, _, badMgr, _) = await MCPTestSupport.makeManager(startTimeout: 0.5)
        let bad = MCPServerEntry(name: "badcmd", command: "/nonexistent/definitely-missing-cmd-xyz", args: [])
        let badOutcomes = await badMgr.reload(entries: [bad])
        guard case .failure(let badReason)? = badOutcomes["badcmd"] else { return XCTFail("不存在的命令应失败") }
        XCTAssertFalse(badReason.isEmpty)
        let badSnap = await snapshot(badMgr, "badcmd")
        XCTAssertEqual(badSnap?.state, .error)
        XCTAssertEqual(badSnap?.lastError?.isEmpty, false)
        let badCall = await badMgr.callTool(server: "badcmd", tool: "echo", arguments: [:], deadlineSecs: 0.5)
        XCTAssertEqual(MCPTestSupport.jsonObject(badCall)["error"] as? String, "server_unavailable")
        await badMgr.shutdown()
    }

    func testMCPServerDirectLifecycleBranches() async throws {
        let rec = MCPTestSupport.tempPath("server-direct")
        let entry = try MCPTestSupport.makeEntry("direct", record: rec)
        let base = entry.toRuntimeConfig()
        let runtime = MCPServerConfig(
            name: base.name, command: "/nonexistent/definitely-missing-cmd-xyz", args: [], env: ["EXTRA_FLAG": "1"],
            idleTimeoutSecs: base.idleTimeoutSecs, description: base.description,
            toolAllowlist: base.toolAllowlist, cleanupCommand: nil, externalResourceName: nil,
            recoverPatterns: [], resultNoiseKeys: [], schemaNoiseParams: [], pageTextSource: .rawJSON,
            clearActivityTools: []
        )
        let server = MCPServer(config: runtime, startTimeout: 0.5, killGrace: 0.2)
        // 未启动时 call → 进程未运行（notRunning 分支）
        do {
            _ = try await server.call(method: "initialize", timeoutSecs: 0.1)
            XCTFail("未启动应报错")
        } catch let err as MCPError {
            XCTAssertEqual(err.kind, .notRunning)
        }
        server.stop() // 未启动 stop 幂等
        do {
            try await server.start()
            XCTFail("不存在的命令应启动失败")
        } catch let err as MCPError {
            XCTAssertFalse(err.message.isEmpty)
        }
        XCTAssertEqual(server.state, MCPServerState.error)
        server.stop()
        server.stop()
        XCTAssertEqual(MCPServer.formatSeconds(2.0), "2s")
        XCTAssertEqual(MCPServer.formatSeconds(0.4), "0.4s")

        let good = MCPServer(config: entry.toRuntimeConfig(), startTimeout: 2.0, killGrace: 0.2)
        try await good.start()
        XCTAssertEqual(good.state, .ready)
        let data = try await good.callTool(name: "echo", args: ["text": "hi"], timeoutSecs: 2)
        XCTAssertTrue(String(decoding: data, as: UTF8.self).contains("echo:hi"))
        good.stop()
        good.stop() // 幂等
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        let dead = await MCPTestSupport.waitUntil { !MCPTestSupport.isAlive(pid) }
        XCTAssertTrue(dead)
    }
    // MARK: 评审修复（P1 SIGKILL 兜底 / P2 env 白名单 / P2 过期探测 / UC-25 日志脱敏）

    func testIgnoreSigtermProcessIsForceKilledAfterGrace() async throws {
        let rec = MCPTestSupport.tempPath("ignore-term")
        let entry = try MCPTestSupport.makeEntry("stubborn", mode: "ignore-term", record: rec)
        let (_, _, mgr, _) = await MCPTestSupport.makeManager(killGrace: 0.3)
        let outcomes = await mgr.reload(entries: [entry])
        guard case .success? = outcomes["stubborn"] else {
            return XCTFail("ignore-term 探测应成功：\(String(describing: outcomes["stubborn"]))")
        }
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)
        let dead = await MCPTestSupport.waitUntil(timeout: 3) { !MCPTestSupport.isAlive(pid) }
        XCTAssertTrue(dead, "忽略 SIGTERM 的进程应在 killGrace 后被 SIGKILL 清理")
        await mgr.shutdown()
    }

    func testEnvironmentWhitelistHidesHostSecretsAndKeepsCustomEnv() async throws {
        setenv("XHAN_MCP_SECRET_SENTINEL", "top-secret-host-value", 1)
        defer { unsetenv("XHAN_MCP_SECRET_SENTINEL") }
        let rec = MCPTestSupport.tempPath("env-probe")
        let base = try MCPTestSupport.makeEntry("envprobe", mode: "env-probe", record: rec)
        let entry = MCPServerEntry(name: base.name, command: base.command, args: base.args,
                                   env: ["CUSTOM_VAR": "custom-value"])
        let (_, _, mgr, _) = await MCPTestSupport.makeManager()
        _ = await mgr.reload(entries: [entry])

        let hidden = await mgr.callTool(server: "envprobe", tool: "getenv",
                                        arguments: ["key": "XHAN_MCP_SECRET_SENTINEL"], deadlineSecs: 3)
        XCTAssertTrue(hidden.contains("<nil>"), "宿主密钥环境变量不应泄露给子进程：\(hidden)")
        let visible = await mgr.callTool(server: "envprobe", tool: "getenv",
                                         arguments: ["key": "CUSTOM_VAR"], deadlineSecs: 3)
        XCTAssertTrue(visible.contains("custom-value"), "显式配置的 env 应传入子进程：\(visible)")
        await mgr.shutdown()
    }

    func testLogsAndErrorsNeverContainEnvValuesOrToolArgs() async throws {
        var captured: [String] = []
        let captureLock = NSLock()
        MCPLog.setSink { msg, _ in captureLock.withLock { captured.append(msg) } }
        defer { MCPLog.setSink(nil) }

        let secret = "sk-mcp-secret-\(UUID().uuidString)"
        let argSecret = "arg-secret-\(UUID().uuidString)"
        let rec = MCPTestSupport.tempPath("log-redact")
        let base = try MCPTestSupport.makeEntry("leaky", mode: "normal", record: rec)
        let entry = MCPServerEntry(name: base.name, command: base.command, args: base.args, env: ["API_KEY": secret])
        let (_, _, mgr, _) = await MCPTestSupport.makeManager()
        _ = await mgr.reload(entries: [entry])
        _ = await mgr.callTool(server: "leaky", tool: "echo", arguments: ["text": argSecret], deadlineSecs: 3)
        let bad = MCPServerEntry(name: "bad", command: "/nonexistent/definitely-missing-cmd-xyz",
                                 env: ["API_KEY": secret])
        _ = await mgr.reload(entries: [entry, bad])
        let snaps = await mgr.snapshots()
        let errors = snaps.compactMap(\.lastError).joined(separator: "\n")
        let blob = captureLock.withLock { captured.joined(separator: "\n") } + "\n" + errors
        XCTAssertFalse(blob.contains(secret), "日志/错误消息不能出现 env 值")
        XCTAssertFalse(blob.contains(argSecret), "日志/错误消息不能出现工具参数敏感值")
        await mgr.shutdown()
    }

    func testStaleProbeResultDoesNotOverwriteNewerConfig() async throws {
        let recOld = MCPTestSupport.tempPath("stale-old")
        let recNew = MCPTestSupport.tempPath("stale-new")
        let (_, _, mgr, _) = await MCPTestSupport.makeManager(startTimeout: 2.0, killGrace: 0.2)
        let old = try MCPTestSupport.makeEntry("alpha", extraArgs: ["--init-delay-ms", "300"], record: recOld)
        let new = try MCPTestSupport.makeEntry("alpha", mode: "big-tools", record: recNew)
        let oldTask = Task { await mgr.reload(entries: [old]) }
        let spawned = await MCPTestSupport.waitUntil(timeout: 2) { !MCPTestSupport.spawnPids(recOld).isEmpty }
        XCTAssertTrue(spawned)

        let newOutcomes = await mgr.reload(entries: [new])
        guard case .success(let count)? = newOutcomes["alpha"] else {
            return XCTFail("新配置探测应成功")
        }
        XCTAssertEqual(count, 120)
        let oldOutcome = await oldTask.value["alpha"]
        if case .failure? = oldOutcome {
            // 过期探测结果被丢弃
        } else {
            XCTFail("旧探测应被判定过期：\(String(describing: oldOutcome))")
        }
        let snap = await snapshot(mgr, "alpha")
        XCTAssertEqual(snap?.toolCount, 120, "旧探测结果不能覆盖新配置的工具数")
        XCTAssertTrue(snap?.tools.map(\.name).contains("tool_000") == true)
        await mgr.shutdown()
    }

    func testConcurrentLargeToolCallsDoNotInterleaveJsonLines() async throws {
        let (_, _, mgr, _) = await MCPTestSupport.makeManager()
        let entry = try MCPTestSupport.makeEntry("bigcall")
        _ = await mgr.reload(entries: [entry])
        let aText = String(repeating: "A", count: 90_000)
        let bText = String(repeating: "B", count: 90_000)
        async let ra = mgr.callTool(server: "bigcall", tool: "echo", arguments: ["text": aText], deadlineSecs: 5)
        async let rb = mgr.callTool(server: "bigcall", tool: "echo", arguments: ["text": bText], deadlineSecs: 5)
        let results = await [ra, rb]
        XCTAssertFalse(results[0].contains("\"error\""), "\(results[0].prefix(200))")
        XCTAssertFalse(results[1].contains("\"error\""), "\(results[1].prefix(200))")
        XCTAssertTrue(results[0].contains(aText), "A 的响应不应被并发写撕裂")
        XCTAssertTrue(results[1].contains(bText), "B 的响应不应被并发写撕裂")
        await mgr.shutdown()
    }

    func testPaginationTinyBudgetMakesProgressWithMultibyteText() async throws {
        let (_, _, mgr, _) = await MCPTestSupport.makeManager()
        let entry = try MCPTestSupport.makeEntry("tiny")
        _ = await mgr.reload(entries: [entry])
        let emoji = String(repeating: "😀", count: 70_000) // > 200KB, 4 字节/字符
        let out = await mgr.callTool(server: "tiny", tool: "echo", arguments: ["text": emoji],
                                     budgetBytes: 1, deadlineSecs: 5)
        let obj = MCPTestSupport.jsonObject(out)
        XCTAssertNil(obj["error"], "\(out.prefix(200))")
        XCTAssertEqual(obj["truncated"] as? Bool, true)
        XCTAssertTrue((obj["content"] as? String)?.isEmpty == false, "极小预算应至少推进一个完整字符")
        await mgr.shutdown()
    }

    func testBlockedStdinWriteTimeoutAndStopReturnBoundedAndKillProcess() async throws {
        let rec = MCPTestSupport.tempPath("blocked-write")
        let gate = MCPTestSupport.tempPath("blocked-gate")
        let entry = try MCPTestSupport.makeEntry("blocked", mode: "gate-call",
                                                 extraArgs: ["--gate", gate], record: rec)
        let (_, _, mgr, _) = await MCPTestSupport.makeManager()
        _ = await mgr.reload(entries: [entry])

        let first = Task {
            await mgr.callTool(server: "blocked", tool: "echo", arguments: ["gate": gate], deadlineSecs: 10)
        }
        let entered = await MCPTestSupport.waitUntil(timeout: 3) { !MCPTestSupport.callRecords(rec).isEmpty }
        XCTAssertTrue(entered, "第一个调用应进入 gate 阻塞态（子进程不再读 stdin）")
        let pid = try XCTUnwrap(MCPTestSupport.spawnPids(rec).last)

        // 大参数超过管道容量，子进程不读 stdin → 写入阻塞；超时/停止必须有界返回并杀掉进程。
        let big = String(repeating: "X", count: 200_000)
        let started = Date()
        let second = await mgr.callTool(server: "blocked", tool: "echo", arguments: ["text": big], deadlineSecs: 0.4)
        let elapsed = Date().timeIntervalSince(started)
        XCTAssertLessThan(elapsed, 3.0, "阻塞写不能让 callTool/stop 挂死：\(second.prefix(200))")
        XCTAssertTrue(second.contains("call_timeout") || second.contains("超时") || second.contains("error"),
                      "\(second.prefix(200))")
        let dead = await MCPTestSupport.waitUntil(timeout: 3) { !MCPTestSupport.isAlive(pid) }
        XCTAssertTrue(dead, "超时后应杀掉阻塞的 MCP 进程")
        let firstResult = await first.value
        XCTAssertFalse(firstResult.isEmpty)
        await mgr.shutdown()
    }

}
#endif
