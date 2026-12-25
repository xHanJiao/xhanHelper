import XCTest
#if os(macOS)
@testable import MCPCore

final class MCPMetaToolsTests: XCTestCase {
    private func tool(_ name: String, _ desc: String = "", schema: [String: Any]? = nil) -> MCPToolDef {
        MCPToolDef(name: name, description: desc, inputSchema: schema)
    }

    private func service(_ name: String, desc: String = "", tools: [MCPToolDef], hasCache: Bool = true) -> MCPServiceView {
        MCPServiceView(name: name, description: desc, hasCache: hasCache, tools: tools)
    }

    // MARK: list_tools

    func testListDirectoryDerivedDescriptionUncachedAndTopTools() {
        let services = [
            service("alpha", tools: [tool("d"), tool("b"), tool("c"), tool("a"), tool("e")]),
            service("beta", tools: [], hasCache: false),
            service("gamma", desc: String(repeating: "长", count: 100), tools: [tool("x")]),
        ]
        let json = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: services, server: nil, cursor: nil))
        let servers = json["servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(servers.map { $0["server"] as? String }, ["alpha", "beta", "gamma"])
        XCTAssertEqual(servers[0]["desc"] as? String, "5 个工具：a, b, c")
        XCTAssertEqual(servers[0]["tool_count"] as? Int, 5)
        XCTAssertEqual(servers[0]["top_tools"] as? [String], ["a", "b", "c"])
        XCTAssertNil(servers[0]["uncached"])
        XCTAssertEqual(servers[1]["tool_count"] as? Int, 0)
        XCTAssertEqual(servers[1]["uncached"] as? Bool, true)
        XCTAssertEqual(servers[1]["desc"] as? String, "0 个工具")
        XCTAssertNil(servers[1]["top_tools"])
        let gammaDesc = servers[2]["desc"] as? String ?? ""
        XCTAssertLessThanOrEqual(gammaDesc.count, 80)
        XCTAssertTrue(gammaDesc.hasSuffix("…"))
        XCTAssertEqual(json["hint"] as? String, MCPMetaTools.listToolsHint)
        XCTAssertNil(json["next_cursor"])
    }

    func testListDirectoryPaginationOver50AndInvalidCursor() {
        let services = (0..<57).map { i in
            service(String(format: "s%02d", i), tools: [tool("t")])
        }
        let page1 = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: services, server: nil, cursor: nil))
        XCTAssertEqual((page1["servers"] as? [[String: Any]])?.count, 50)
        XCTAssertEqual(page1["next_cursor"] as? String, "v1:50")
        let page2 = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: services, server: nil, cursor: "v1:50"))
        XCTAssertEqual((page2["servers"] as? [[String: Any]])?.count, 7)
        XCTAssertNil(page2["next_cursor"])
        let p1Names = (page1["servers"] as? [[String: Any]] ?? []).compactMap { $0["server"] as? String }
        let p2Names = (page2["servers"] as? [[String: Any]] ?? []).compactMap { $0["server"] as? String }
        XCTAssertEqual(p1Names + p2Names, services.map(\.name))

        for bad in ["bad", "v1:", "v1:-1", "v1:abc", "v2:0", "v1:57", "v1:999"] {
            let err = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: services, server: nil, cursor: bad))
            XCTAssertEqual(err["error"] as? String, "invalid_cursor", "cursor=\(bad)")
        }
    }

    func testListToolsServerPageDefault25ByteBudgetAndTraversal() {
        let plainTools = (0..<120).map { tool(String(format: "tool_%03d", $0), "desc \($0)") }
        let plain = service("big", tools: plainTools)
        let first = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [plain], server: "big", cursor: nil))
        XCTAssertEqual(first["total"] as? Int, 120)
        XCTAssertEqual((first["tools"] as? [[String: Any]])?.count, 25)
        XCTAssertEqual(first["next_cursor"] as? String, "v1:25")
        XCTAssertEqual(first["server"] as? String, "big")

        var seen: [String] = []
        var cursor: String? = nil
        for _ in 0..<10 {
            let page = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [plain], server: "big", cursor: cursor))
            let items = page["tools"] as? [[String: Any]] ?? []
            seen.append(contentsOf: items.compactMap { $0["tool"] as? String })
            guard let next = page["next_cursor"] as? String else { break }
            cursor = next
        }
        XCTAssertEqual(seen, plainTools.map(\.name))
        XCTAssertEqual(Set(seen).count, 120)

        // 每页 ≤6KB 字节预算：80 个中文字符的描述让 25 条超过 6KB → 提前截断并继续游标
        let chineseDesc = String(repeating: "描", count: 80)
        let fatTools = (0..<60).map { tool(String(format: "fat_%03d", $0), chineseDesc) }
        let fatService = service("fat", tools: fatTools)
        var fatSeen: [String] = []
        var fatCursor: String? = nil
        var pages = 0
        repeat {
            let text = MCPMetaTools.listTools(services: [fatService], server: "fat", cursor: fatCursor)
            XCTAssertLessThanOrEqual(text.utf8.count, MCPMetaTools.listToolsPageByteBudget, "每页序列化字节须 ≤6KB")
            let page = MCPTestSupport.jsonObject(text)
            let items = page["tools"] as? [[String: Any]] ?? []
            XCTAssertGreaterThan(items.count, 0)
            XCTAssertLessThan(items.count, 25, "字节预算应提前截断")
            fatSeen.append(contentsOf: items.compactMap { $0["tool"] as? String })
            fatCursor = page["next_cursor"] as? String
            pages += 1
        } while fatCursor != nil && pages < 20
        XCTAssertEqual(fatSeen, fatTools.map(\.name))

        // 展示 desc ≤80 字 + 换行归一
        let longDesc = tool("long", "第一行\n第二行" + String(repeating: "x", count: 200))
        let page = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [service("s", tools: [longDesc])], server: "s", cursor: nil))
        let desc = (page["tools"] as? [[String: Any]])?.first?["desc"] as? String ?? ""
        XCTAssertLessThanOrEqual(desc.count, 80)
        XCTAssertFalse(desc.contains("\n"))
        XCTAssertFalse(desc.contains("第二行\n"))
    }

    func testListToolsServerErrorsAndUncachedAndEmpty() {
        let cached = service("cached", tools: [tool("echo"), tool("sum")])
        let uncached = service("uncached", tools: [], hasCache: false)
        let empty = service("empty", tools: [])

        let un = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [cached, uncached], server: "uncached", cursor: nil))
        XCTAssertEqual(un["server"] as? String, "uncached")
        XCTAssertEqual(un["total"] as? Int, 0)
        XCTAssertEqual((un["tools"] as? [Any])?.count, 0)
        XCTAssertEqual(un["uncached"] as? Bool, true)
        XCTAssertEqual(un["hint"] as? String, MCPMetaTools.uncachedHint)

        let em = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [empty], server: "empty", cursor: nil))
        XCTAssertEqual(em["total"] as? Int, 0)
        XCTAssertNil(em["uncached"])
        XCTAssertEqual((em["tools"] as? [Any])?.count, 0)
        let emCursor = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [empty], server: "empty", cursor: "v1:1"))
        XCTAssertEqual(emCursor["error"] as? String, "invalid_cursor")

        let unknown = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [cached], server: "nope", cursor: nil))
        XCTAssertEqual(unknown["error"] as? String, "unknown_server")
        XCTAssertEqual(unknown["available_servers"] as? [String], ["cached"])

        let badCursor = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [cached], server: "cached", cursor: "v1:2"))
        XCTAssertEqual(badCursor["error"] as? String, "invalid_cursor")
        let badDir = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [cached], server: nil, cursor: "v1:1"))
        XCTAssertEqual(badDir["error"] as? String, "invalid_cursor")

        // 目录只含传入服务（调用方已过滤 disabled）
        let dir = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: [], server: nil, cursor: nil))
        XCTAssertEqual((dir["servers"] as? [Any])?.count, 0)
        XCTAssertEqual(dir["hint"] as? String, MCPMetaTools.listToolsHint)
    }

    // MARK: search_tools

    func testSearchToolsEmptyQueryDelegatesToList() {
        let services = [service("a", tools: [tool("x", "d")])]
        let index = MCPToolIndex()
        index.rebuild(tools: [MCPIndexTool(server: "a", name: "x", description: "d")])
        let fromSearch = MCPMetaTools.searchTools(index: index, services: services, query: "   ", server: "a", limit: 5)
        let fromList = MCPMetaTools.listTools(services: services, server: "a", cursor: nil)
        XCTAssertEqual(fromSearch, fromList)
    }

    func testSearchToolsShapeZeroHitsLimitAndUnknownServer() {
        let services = [
            service("alpha", tools: [tool("create_issue", "Create a new issue")]),
            service("beta", tools: [tool("read_note", "Read a note")]),
        ]
        let index = MCPToolIndex()
        index.rebuild(tools: [
            MCPIndexTool(server: "alpha", name: "create_issue", description: "Create a new issue"),
            MCPIndexTool(server: "beta", name: "read_note", description: "Read a note"),
        ])
        let hit = MCPTestSupport.jsonObject(MCPMetaTools.searchTools(index: index, services: services, query: "issue", server: nil, limit: 5))
        XCTAssertEqual(hit["total_matches"] as? Int, 1)
        let tools = hit["tools"] as? [[String: Any]] ?? []
        XCTAssertEqual(tools.first?["server"] as? String, "alpha")
        XCTAssertEqual(tools.first?["tool"] as? String, "create_issue")
        XCTAssertEqual(tools.first?["desc"] as? String, "Create a new issue")

        let zero = MCPTestSupport.jsonObject(MCPMetaTools.searchTools(index: index, services: services, query: "zzzz", server: nil, limit: 5))
        XCTAssertEqual(zero["total_matches"] as? Int, 0)
        XCTAssertEqual((zero["tools"] as? [Any])?.count, 0)
        XCTAssertEqual(zero["hint"] as? String, MCPMetaTools.zeroMatchHint)
        let available = zero["available_servers"] as? [[String: Any]] ?? []
        XCTAssertEqual(available.map { $0["server"] as? String }, ["alpha", "beta"])
        XCTAssertEqual(available.map { $0["tool_count"] as? Int }, [1, 1])

        for limit in [0, -1, 11] {
            let bad = MCPTestSupport.jsonObject(MCPMetaTools.searchTools(index: index, services: services, query: "issue", server: nil, limit: limit))
            XCTAssertEqual(bad["error"] as? String, "invalid_arguments")
        }
        let unknown = MCPTestSupport.jsonObject(MCPMetaTools.searchTools(index: index, services: services, query: "issue", server: "nope", limit: 5))
        XCTAssertEqual(unknown["error"] as? String, "unknown_server")
        XCTAssertEqual(unknown["available_servers"] as? [String], ["alpha", "beta"])

        let a = MCPMetaTools.searchTools(index: index, services: services, query: "issue", server: nil, limit: 5)
        let b = MCPMetaTools.searchTools(index: index, services: services, query: "issue", server: nil, limit: 5)
        XCTAssertEqual(a, b)
    }

    // MARK: describe_tool

    func testDescribeToolNormalCompactAndDegraded() throws {
        let schema: [String: Any] = [
            "type": "object",
            "properties": [
                "a": ["type": "string", "description": "first"],
                "b": ["type": "integer"],
            ],
            "required": ["a"],
        ]
        let normal = MCPMetaTools.describeTool(server: "s", tool: "t", schema: schema)
        XCTAssertFalse(normal.contains("\n"))
        let obj = MCPTestSupport.jsonObject(normal)
        XCTAssertEqual(obj["server"] as? String, "s")
        XCTAssertEqual(obj["tool"] as? String, "t")
        XCTAssertNil(obj["degraded"])
        let inputSchema = try XCTUnwrap(obj["input_schema"] as? [String: Any])
        XCTAssertNotNil(inputSchema["properties"])
        XCTAssertEqual(MCPMetaTools.describeTool(server: "s", tool: "t", schema: nil), #"{"input_schema":{},"server":"s","tool":"t"}"#)

        var bigProps: [String: Any] = [:]
        for i in 0..<80 {
            bigProps["field_\(i)"] = ["type": "string", "description": String(repeating: "d", count: 120)]
        }
        let bigSchema: [String: Any] = [
            "type": "object",
            "properties": bigProps,
            "required": ["field_0"],
        ]
        let big = MCPMetaTools.describeTool(server: "s", tool: "big", schema: bigSchema)
        let degraded = MCPTestSupport.jsonObject(big)
        XCTAssertEqual(degraded["degraded"] as? Bool, true)
        XCTAssertEqual(degraded["required"] as? [String], ["field_0"])
        let props = degraded["properties"] as? [String: String]
        XCTAssertEqual(props?["field_0"], "string")
        XCTAssertEqual(props?.count, 80)
        XCTAssertEqual(degraded["hint"] as? String, "schema 较大，已省略描述/示例；尽量只传必要参数")
    }

    // MARK: 确认条摘要 / 打码

    func testConfirmSummaryMaskingNestingAndTruncation() {
        XCTAssertEqual(MCPConfirmSummary.title(server: "github", tool: "create_issue"), "MCP · github · create_issue")
        XCTAssertEqual(MCPConfirmSummary.summary(arguments: [:]), "(无参数)")

        let args: [String: Any] = [
            "title": "Fix\nbug",
            "API_KEY": "sk-secret",
            "token": "abc",
            "Secret": "xyz",
            "password": "p",
            "Authorization": "Bearer xyz",
            "Cookie": "a=b",
            "sessionId": "sid",
            "credential": "c",
            "bearerToken": "b",
            "nested": ["k1": 1, "k2": 2, "k3": 3],
            "list": Array(0..<12),
            "count": 42,
            "flag": true,
            "nothing": NSNull(),
            "longText": String(repeating: "a", count: 200),
        ]
        let summary = MCPConfirmSummary.summary(arguments: args)
        XCTAssertTrue(summary.contains("API_KEY=•••"))
        XCTAssertTrue(summary.contains("token=•••"))
        XCTAssertTrue(summary.contains("Secret=•••"))
        XCTAssertTrue(summary.contains("password=•••"))
        XCTAssertTrue(summary.contains("Authorization=•••"))
        XCTAssertTrue(summary.contains("Cookie=•••"))
        XCTAssertTrue(summary.contains("sessionId=•••"))
        XCTAssertTrue(summary.contains("credential=•••"))
        XCTAssertTrue(summary.contains("bearerToken=•••"))
        XCTAssertTrue(summary.contains("nested=object(3 keys)"))
        XCTAssertTrue(summary.contains("list=array(12)"))
        XCTAssertTrue(summary.contains("count=42"))
        XCTAssertTrue(summary.contains("flag=true"))
        XCTAssertTrue(summary.contains("nothing=null"))
        XCTAssertTrue(summary.contains("title=Fix bug"))
        XCTAssertFalse(summary.contains("sk-secret"))
        XCTAssertFalse(summary.contains("abc"))
        let longField = summary.split(separator: ", ").first { $0.hasPrefix("longText=") } ?? ""
        let longValue = longField.replacingOccurrences(of: "longText=", with: "")
        XCTAssertLessThanOrEqual(longValue.count, 80)
        XCTAssertTrue(longValue.hasSuffix("…"))
        // 键顺序固定
        XCTAssertEqual(MCPConfirmSummary.summary(arguments: args), summary)
        // 递归：嵌套对象只显类型与长度，不泄露内部值
        XCTAssertFalse(summary.contains("k1"))
    }

    func testErrorJSONShape() {
        let err = MCPTestSupport.jsonObject(MCPMetaTools.errorJSON(code: "unknown_server", message: "未知", availableServers: ["a", "b"]))
        XCTAssertEqual(err["error"] as? String, "unknown_server")
        XCTAssertEqual(err["message"] as? String, "未知")
        XCTAssertEqual(err["available_servers"] as? [String], ["a", "b"])
        let plain = MCPTestSupport.jsonObject(MCPMetaTools.errorJSON(code: "call_timeout", message: "超时"))
        XCTAssertNil(plain["available_servers"])
    }
    func testDescribeDegradedVariantTypesAndEncodeFailure() throws {
        var props: [String: Any] = [:]
        for i in 0..<80 {
            props["a_\(i)"] = ["type": ["string", "null"], "description": String(repeating: "d", count: 100)]
            props["b_\(i)"] = ["description": String(repeating: "d", count: 100)]
            props["c_\(i)"] = "string"
        }
        let schema: [String: Any] = ["type": "object", "properties": props, "required": ["a_0", 123]]
        let degraded = MCPTestSupport.jsonObject(MCPMetaTools.describeTool(server: "s", tool: "t", schema: schema))
        XCTAssertEqual(degraded["degraded"] as? Bool, true)
        XCTAssertEqual(degraded["required"] as? [String], ["a_0"])
        let mapped = degraded["properties"] as? [String: String]
        XCTAssertEqual(mapped?["a_0"], "string|null")
        XCTAssertEqual(mapped?["b_0"], "any")
        XCTAssertEqual(mapped?["c_0"], "any")

        let failed = MCPTestSupport.jsonObject(MCPMetaTools.encodeJSON(["bad": Date()]))
        XCTAssertEqual(failed["error"] as? String, "call_failed")
    }

    func testConfirmSummaryFallbackFieldAndCursorEdge() {
        let obj = NSObject()
        let value = MCPConfirmSummary.fieldValue(obj, key: "obj")
        XCTAssertFalse(value.isEmpty)
        XCTAssertEqual(MCPConfirmSummary.fieldValue(nil, key: "secret"), "•••")
        let services = [service("s", tools: [tool("a"), tool("b")])]
        let over = MCPTestSupport.jsonObject(MCPMetaTools.listTools(services: services, server: "s", cursor: "v1:99"))
        XCTAssertEqual(over["error"] as? String, "invalid_cursor")
    }
    func testEmptyQueryStillValidatesLimit() {
        let services = [service("s", tools: [tool("a")])]
        let index = MCPToolIndex()
        let bad = MCPTestSupport.jsonObject(MCPMetaTools.searchTools(index: index, services: services, query: "  ", server: nil, limit: 99))
        XCTAssertEqual(bad["error"] as? String, "invalid_arguments")
        let zero = MCPTestSupport.jsonObject(MCPMetaTools.searchTools(index: index, services: services, query: "", server: nil, limit: 0))
        XCTAssertEqual(zero["error"] as? String, "invalid_arguments")
    }

}
#endif
