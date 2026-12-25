import XCTest
#if os(macOS)
@testable import MCPCore

final class MCPMetaToolProviderTests: XCTestCase {
    private func schemaBytes(_ schemas: [LocalToolSchema]) -> Data {
        let arr: [[String: Any]] = schemas.map { s in
            var obj: [String: Any] = [
                "name": s.name,
                "description": s.description,
                "isReadOnly": s.isReadOnly,
            ]
            if let input = s.inputSchema { obj["inputSchema"] = input }
            return obj
        }
        return (try? JSONSerialization.data(withJSONObject: arr, options: [.sortedKeys])) ?? Data()
    }

    func testSchemasEmptyWithoutEnabledServiceAndFixedBytesWithEnabled() async throws {
        let (_, _, manager, _) = await MCPTestSupport.makeManager()
        let provider = MCPMetaToolProvider(manager: manager)
        XCTAssertEqual(provider.namespace, "mcp")
        XCTAssertEqual(provider.groupDescription, "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）")
        var schemas = await provider.toolSchemas()
        XCTAssertTrue(schemas.isEmpty)

        let entry = try MCPTestSupport.makeEntry("alpha", enabled: true)
        let disabled = try MCPTestSupport.makeEntry("beta", enabled: false)
        let loaded = try await MCPTestSupport.makeLoadedManager(entries: [entry, disabled])
        let provider2 = MCPMetaToolProvider(manager: loaded.manager)
        schemas = await provider2.toolSchemas()
        XCTAssertEqual(schemas.map(\.name), ["list_tools", "search_tools", "describe_tool", "call_tool", "result_read_more"])
        XCTAssertEqual(schemas.map(\.isReadOnly), [true, true, true, false, false])
        let bytes1 = schemaBytes(schemas)
        let schemasAgain = await provider2.toolSchemas()
        XCTAssertEqual(bytes1, schemaBytes(schemasAgain), "schema 字节须固定")
        await loaded.manager.shutdown()
    }

    func testSchemasDropWhenAllServicesDisabledAndReturnWhenEnabled() async throws {
        let (_, _, manager, _) = await MCPTestSupport.makeManager()
        let provider = MCPMetaToolProvider(manager: manager)
        let a = try MCPTestSupport.makeEntry("alpha")
        let b = try MCPTestSupport.makeEntry("beta", allowlist: ["echo"])
        _ = await manager.reload(entries: [a, b])
        var schemas = await provider.toolSchemas()
        XCTAssertEqual(schemas.count, 5)
        let off1 = await manager.setEnabled("alpha", false)
        XCTAssertTrue(off1)
        schemas = await provider.toolSchemas()
        XCTAssertEqual(schemas.count, 5, "beta 仍启用")
        let off2 = await manager.setEnabled("beta", false)
        XCTAssertTrue(off2)
        schemas = await provider.toolSchemas()
        XCTAssertTrue(schemas.isEmpty)
        let on1 = await manager.setEnabled("alpha", true)
        XCTAssertTrue(on1)
        schemas = await provider.toolSchemas()
        XCTAssertEqual(schemas.count, 5)
        await manager.shutdown()
    }

    func testUnknownToolFunctionThrowsWithoutTouchingMCPProcess() async throws {
        let rec = MCPTestSupport.tempPath("unknown-fn")
        let entry = try MCPTestSupport.makeEntry("alpha", record: rec)
        let (_, _, manager, _) = try await MCPTestSupport.makeLoadedManager(entries: [entry])
        let provider = MCPMetaToolProvider(manager: manager)
        do {
            _ = try await MCPTestSupport.execProvider(provider, "eval", ["code": "1"])
            XCTFail("未知函数应抛错")
        } catch let err as MCPError {
            XCTAssertTrue(err.message.contains("未知工具函数 mcp.eval"))
        }
        XCTAssertTrue(MCPTestSupport.readRecords(rec).filter { ($0["event"] as? String) == "spawn" }.isEmpty)
    }

    func testExecuteDispatchValidationBusinessErrorsAndAllowlist() async throws {
        let recAlpha = MCPTestSupport.tempPath("provider-alpha")
        let recBeta = MCPTestSupport.tempPath("provider-beta")
        let alpha = try MCPTestSupport.makeEntry("alpha", record: recAlpha)
        let beta = try MCPTestSupport.makeEntry("beta", record: recBeta, allowlist: ["echo"])
        let (_, _, manager, _) = await MCPTestSupport.makeManager()
        let provider = MCPMetaToolProvider(manager: manager)
        let outcomes = await manager.reload(entries: [alpha, beta])
        XCTAssertEqual(outcomes["alpha"], MCPProbeOutcome.success(toolCount: 5))
        XCTAssertEqual(outcomes["beta"], MCPProbeOutcome.success(toolCount: 1))
        let spawnsBefore = MCPTestSupport.spawnPids(recAlpha).count
        XCTAssertEqual(spawnsBefore, 1)

        // list_tools 目录：allowlist 过滤 tool_count/top_tools
        var r = try await MCPTestSupport.execProvider(provider, "list_tools", [:])
        var servers = r.object["servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(servers.map { $0["server"] as? String }, ["alpha", "beta"])
        let betaItem = servers.first { ($0["server"] as? String) == "beta" }!
        XCTAssertEqual(betaItem["tool_count"] as? Int, 1)
        XCTAssertEqual(betaItem["top_tools"] as? [String], ["echo"])

        // 参数类型校验
        let invalidCases: [(String, [String: Any])] = [
            ("list_tools", ["server": 123]),
            ("search_tools", [:]),
            ("search_tools", ["query": 123]),
            ("search_tools", ["query": "issue", "limit": "x"]),
            ("describe_tool", [:]),
            ("describe_tool", ["server": "alpha"]),
            ("call_tool", [:]),
            ("call_tool", ["server": "alpha"]),
            ("call_tool", ["server": "alpha", "tool": "echo", "arguments": "nope"]),
        ]
        for (tool, args) in invalidCases {
            r = try await MCPTestSupport.execProvider(provider, tool, args)
            XCTAssertEqual(r.object["error"] as? String, "invalid_arguments", "\(tool) \(args)")
        }

        // 业务错误：未知服务 / 白名单外 / 不存在工具
        r = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "nope", "tool": "x"])
        XCTAssertEqual(r.object["error"] as? String, "unknown_server")
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "nope", "tool": "x"])
        XCTAssertEqual(r.object["error"] as? String, "unknown_server")
        r = try await MCPTestSupport.execProvider(provider, "list_tools", ["server": "nope"])
        XCTAssertEqual(r.object["error"] as? String, "unknown_server")
        r = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "echo", "server": "nope"])
        XCTAssertEqual(r.object["error"] as? String, "unknown_server")
        r = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "issue", "limit": 11])
        XCTAssertEqual(r.object["error"] as? String, "invalid_arguments")
        r = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "beta", "tool": "sum"])
        XCTAssertEqual(r.object["error"] as? String, "tool_not_available")
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "beta", "tool": "sum"])
        XCTAssertEqual(r.object["error"] as? String, "tool_not_available")
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "hallucinated"])
        XCTAssertEqual(r.object["error"] as? String, "tool_not_available")
        r = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "alpha", "tool": "hallucinated"])
        XCTAssertEqual(r.object["error"] as? String, "tool_not_available")

        // search/list 白名单过滤 + describe 正常（缓存命中，不启进程）
        r = try await MCPTestSupport.execProvider(provider, "list_tools", ["server": "beta"])
        XCTAssertEqual((r.object["tools"] as? [[String: Any]])?.map { $0["tool"] as? String }, ["echo"])
        r = try await MCPTestSupport.execProvider(provider, "search_tools", ["query": "sum", "server": "beta"])
        XCTAssertEqual(r.object["total_matches"] as? Int, 0)
        r = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "alpha", "tool": "sum"])
        XCTAssertNil(r.object["error"])
        XCTAssertNotNil((r.object["input_schema"] as? [String: Any])?["properties"])
        XCTAssertEqual(MCPTestSupport.spawnPids(recAlpha).count, spawnsBefore, "list/search/describe 缓存命中不启动进程")

        // call_tool 成功
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "alpha", "tool": "echo", "arguments": ["text": "hi"]])
        XCTAssertNil(r.object["error"])
        let content = r.object["content"] as? [[String: Any]]
        XCTAssertEqual(content?.first?["text"] as? String, "echo:hi")
        XCTAssertEqual(MCPTestSupport.spawnPids(recAlpha).count, spawnsBefore + 1)
        let calls = MCPTestSupport.callRecords(recAlpha)
        XCTAssertEqual((calls.last?["args"] as? [String: Any])?["text"] as? String, "hi")

        // 停用后可见性一致
        _ = await manager.setEnabled("beta", false)
        r = try await MCPTestSupport.execProvider(provider, "describe_tool", ["server": "beta", "tool": "echo"])
        XCTAssertEqual(r.object["error"] as? String, "server_disabled")
        r = try await MCPTestSupport.execProvider(provider, "call_tool", ["server": "beta", "tool": "echo"])
        XCTAssertEqual(r.object["error"] as? String, "server_disabled")
        r = try await MCPTestSupport.execProvider(provider, "list_tools", [:])
        servers = r.object["servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(servers.map { $0["server"] as? String }, ["alpha"])

        // result_read_more 参数错误
        r = try await MCPTestSupport.execProvider(provider, "result_read_more", [:])
        XCTAssertEqual(r.object["error"] as? String, "invalid_arguments")
        r = try await MCPTestSupport.execProvider(provider, "result_read_more", ["cursor": 2, "page_token": "nope"])
        XCTAssertEqual(r.object["error"] as? String, "invalid_arguments")

        await manager.shutdown()
    }
}
#endif
