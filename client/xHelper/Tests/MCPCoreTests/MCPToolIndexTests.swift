import XCTest
#if os(macOS)
@testable import MCPCore

final class MCPToolIndexTests: XCTestCase {
    private struct GoldenFixture: Decodable {
        struct Tool: Decodable {
            let server: String
            let name: String
            let description: String
        }
        struct Query: Decodable {
            let query: String
            let server: String?
            let expect_top3: [String]?
            let zero: Bool?
            let meta: Bool?
            let empty_semantics: Bool?
        }
        let tools: [Tool]
        let queries: [Query]
    }

    private func loadFixture() throws -> GoldenFixture {
        let url = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
            .appendingPathComponent("Fixtures/tool_search_queries.json")
        let data = try Data(contentsOf: url)
        return try JSONDecoder().decode(GoldenFixture.self, from: data)
    }

    private func buildIndex(_ fixture: GoldenFixture) -> MCPToolIndex {
        let index = MCPToolIndex()
        index.rebuild(tools: fixture.tools.map {
            MCPIndexTool(server: $0.server, name: $0.name, description: $0.description)
        })
        return index
    }

    // MARK: Golden 查询集

    func testGoldenQueryHitRateAtLeast85Percent() throws {
        let fixture = try loadFixture()
        XCTAssertGreaterThanOrEqual(fixture.tools.count, 90)
        let index = buildIndex(fixture)
        var eligible = 0
        var passed = 0
        var failures: [String] = []

        for q in fixture.queries {
            let outcome = index.search(query: q.query, server: q.server, limit: 5)
            let top3 = outcome.results.prefix(3).map { "\($0.server)/\($0.tool)" }
            if q.meta == true || q.empty_semantics == true {
                continue
            }
            if q.zero == true {
                eligible += 1
                if outcome.totalMatches == 0 { passed += 1 } else { failures.append("\(q.query) 应零命中，实际 \(top3)") }
                continue
            }
            let expected = q.expect_top3 ?? []
            if expected.isEmpty {
                if q.server != nil {
                    eligible += 1
                    if outcome.totalMatches == 0 { passed += 1 } else { failures.append("\(q.query)@\(q.server ?? "") 应零命中，实际 \(top3)") }
                }
                continue
            }
            eligible += 1
            if !Set(expected).isDisjoint(with: Set(top3)) {
                passed += 1
            } else {
                failures.append("\(q.query): expect one of \(expected.prefix(3)) in top3, got \(Array(top3))")
            }
        }
        let rate = eligible == 0 ? 0 : Double(passed) / Double(eligible)
        if rate < 0.85 {
            XCTFail("golden top-3 命中率 \(passed)/\(eligible)=\(rate) < 0.85；失败：\n" + failures.joined(separator: "\n"))
        }
        XCTAssertGreaterThanOrEqual(eligible, 20)
    }

    func testExactNameComesFirstWithoutDuplicates() throws {
        let fixture = try loadFixture()
        let index = buildIndex(fixture)
        let outcome = index.search(query: "create_issue", server: "github", limit: 5)
        XCTAssertEqual(outcome.results.first?.tool, "create_issue")
        XCTAssertEqual(outcome.results.first?.server, "github")
        let keys = outcome.results.map { "\($0.server)/\($0.tool)" }
        XCTAssertEqual(keys.count, Set(keys).count, "结果不得重复")
        // front 项不应在 BM25 段重复出现
        XCTAssertEqual(outcome.results.filter { $0.tool == "create_issue" }.count, 1)
    }

    func testChineseTwoCharFallsBackToContainsAndThreeCharUsesFTS() throws {
        let fixture = try loadFixture()
        let index = buildIndex(fixture)
        // 2 字中文（<3）→ contains 兜底；工具名不含中文，按 server asc / tool asc 排序 desc 命中
        let two = index.search(query: "知识", server: nil, limit: 10)
        XCTAssertGreaterThan(two.totalMatches, 0)
        let keys = two.results.map { "\($0.server)/\($0.tool)" }
        XCTAssertEqual(keys, keys.sorted())
        XCTAssertTrue(keys.contains("knowledge-compiler/kc_query_vault"))

        // ≥3 字走 FTS5 trigram
        let three = index.search(query: "知识库", server: nil, limit: 10)
        XCTAssertGreaterThan(three.totalMatches, 0)
        XCTAssertTrue(three.results.contains { $0.tool == "kc_query_vault" })
    }

    func testServerFilterAndLimitAndEmptyQuery() throws {
        let fixture = try loadFixture()
        let index = buildIndex(fixture)
        let scoped = index.search(query: "issue", server: "github", limit: 3)
        XCTAssertEqual(scoped.results.count, 3)
        XCTAssertTrue(scoped.results.allSatisfy { $0.server == "github" })
        let none = index.search(query: "issue", server: "knowledge-compiler", limit: 3)
        XCTAssertEqual(none.totalMatches, 0)
        XCTAssertTrue(none.results.isEmpty)
        let empty = index.search(query: "   ", server: nil, limit: 5)
        XCTAssertEqual(empty.totalMatches, 0)
        XCTAssertTrue(empty.results.isEmpty)
    }

    func testDeterministicOrderingAndMetaCharQueriesDoNotThrow() throws {
        let fixture = try loadFixture()
        let index = buildIndex(fixture)
        for query in ["\"", "OR", "*", "NEAR", "a\"b", "issue OR repo", "()", "***"] {
            let a = index.search(query: query, server: nil, limit: 10)
            let b = index.search(query: query, server: nil, limit: 10)
            XCTAssertEqual(a, b, "同一查询两次结果应字节/顺序相等：\(query)")
        }
        let a = index.search(query: "repository", server: nil, limit: 10)
        let b = index.search(query: "repository", server: nil, limit: 10)
        XCTAssertEqual(a, b)
        XCTAssertEqual(a.results.count, 10)
    }

    func testDescriptionIndexingTruncates400AndDisplayTruncates80() {
        let long = String(repeating: "z", count: 600)
        let index = MCPToolIndex()
        index.rebuild(tools: [MCPIndexTool(server: "s", name: "long_desc", description: long)])
        // 400 以内命中（短于 3 不会触发；用 3 字符子串）
        let hit = index.search(query: "zzz", server: nil, limit: 5)
        XCTAssertEqual(hit.totalMatches, 1)
        // 400 之后的字符不入索引（FTS）；但 contains 兜底能看到完整内存描述
        let beyond = String(repeating: "q", count: 10)
        let tool = MCPIndexTool(server: "s", name: "long_desc", description: String(repeating: "z", count: 400) + beyond)
        index.rebuild(tools: [tool])
        let ftsBeyond = index.search(query: "qqqq", server: nil, limit: 5)
        XCTAssertEqual(ftsBeyond.totalMatches, 0, "400 字之后的描述不入 FTS5 索引")
        let view = MCPMetaTools.itemDescription(tool.description)
        XCTAssertLessThanOrEqual(view.count, 80)
        XCTAssertTrue(view.hasSuffix("…"))
    }

    func testForceUnavailableDegradesToContainsScan() {
        let index = MCPToolIndex(forceUnavailable: true)
        XCTAssertFalse(index.available)
        index.rebuild(tools: [
            MCPIndexTool(server: "a", name: "create_issue", description: "Create issue"),
            MCPIndexTool(server: "b", name: "other", description: "Something about issues"),
        ])
        let hit = index.search(query: "issue", server: nil, limit: 5)
        XCTAssertEqual(hit.totalMatches, 2)
        // name 命中优先于 desc 命中
        XCTAssertEqual(hit.results.first?.tool, "create_issue")
    }
    func testZeroLimitReturnsEmpty() throws {
        let fixture = try loadFixture()
        let index = buildIndex(fixture)
        let zero = index.search(query: "issue", server: nil, limit: 0)
        XCTAssertEqual(zero.totalMatches, 0)
        XCTAssertTrue(zero.results.isEmpty)
    }
}
#endif
