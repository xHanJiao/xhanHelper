import XCTest
#if os(macOS)
@testable import MCPCore

final class MCPPerformanceTests: XCTestCase {
    private func makeTools(_ count: Int) -> [MCPIndexTool] {
        (0..<count).map { i in
            MCPIndexTool(
                server: "perf-\(i % 5)",
                name: String(format: "tool_%04d", i),
                description: "Search and inspect item number \(i) in the repository index"
            )
        }
    }

    func testRebuildAndSearchPerformanceAndListPageBudget() {
        let tools = makeTools(1000)
        let index = MCPToolIndex()
        XCTAssertTrue(index.available, "vendored SQLite 应启用 FTS5")

        let rebuildStart = Date()
        index.rebuild(tools: tools)
        let rebuildElapsed = Date().timeIntervalSince(rebuildStart)
        XCTAssertEqual(index.count, 1000)

        let probe = index.search(query: "repository", server: nil, limit: 10)
        XCTAssertGreaterThan(probe.totalMatches, 0)
        XCTAssertLessThanOrEqual(probe.results.count, 10, "search 返回 ≤ limit(10) 条")

        // 预热后测 50 次平均
        for _ in 0..<10 {
            _ = index.search(query: "repository", server: nil, limit: 10)
        }
        let searchStart = Date()
        for _ in 0..<50 {
            _ = index.search(query: "repository", server: nil, limit: 10)
        }
        let avgSearch = Date().timeIntervalSince(searchStart) / 50.0

        if !_isDebugAssertConfiguration() {
            XCTAssertLessThan(rebuildElapsed, 0.1, "1000 工具重建应 <100ms（实测 \(rebuildElapsed)s）")
            XCTAssertLessThan(avgSearch, 0.02, "单次 search 平均应 <20ms（实测 \(avgSearch)s）")
        }

        // list_tools 单页 ≤6KB
        let metaTools = (0..<120).map { i in
            MCPToolDef(name: String(format: "tool_%03d", i), description: "工具描述 \(i)", inputSchema: nil)
        }
        let view = MCPServiceView(name: "big", description: "大服务", hasCache: true, tools: metaTools)
        let first = MCPMetaTools.listTools(services: [view], server: "big", cursor: nil)
        XCTAssertLessThanOrEqual(first.utf8.count, 6000)
        let obj = MCPTestSupport.jsonObject(first)
        XCTAssertEqual((obj["tools"] as? [[String: Any]])?.count, 25)
        let search = MCPMetaTools.searchTools(index: index, services: [view], query: "repository", server: nil, limit: 10)
        let searchObj = MCPTestSupport.jsonObject(search)
        XCTAssertLessThanOrEqual((searchObj["tools"] as? [[String: Any]])?.count ?? 11, 10)
    }
}
#endif
