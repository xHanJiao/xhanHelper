import XCTest
import SQLiteFTS
@testable import MCPCore

final class SQLiteFTSBootstrapTests: XCTestCase {
    func testVendoredVersionAndFTS5CompileOption() throws {
        XCTAssertEqual(String(cString: sqlite3_libversion()), "3.54.0")
        var db: OpaquePointer?
        XCTAssertEqual(sqlite3_open(":memory:", &db), SQLITE_OK)
        defer { sqlite3_close(db) }
        let options = try MCPToolIndex.compileOptions(XCTUnwrap(db))
        XCTAssertTrue(options.contains("ENABLE_FTS5"), "compile_options=\(options.filter { $0.contains("FTS") })")
        XCTAssertFalse(options.contains(where: { $0.contains("LOAD_EXTENSION") && !$0.contains("OMIT") }))
    }

    func testMemoryTableCreateInsertBM25OrderAndTrigramFacts() throws {
        var db: OpaquePointer?
        XCTAssertEqual(sqlite3_open(":memory:", &db), SQLITE_OK)
        let handle = try XCTUnwrap(db)
        defer { sqlite3_close(handle) }
        XCTAssertEqual(sqlite3_exec(handle, "CREATE VIRTUAL TABLE tools USING fts5(name, server, desc, tokenize='trigram')", nil, nil, nil), SQLITE_OK)
        let inserts = [
            "INSERT INTO tools(name, server, desc) VALUES('create_issue', 'github', 'Create a new issue in a repository')",
            "INSERT INTO tools(name, server, desc) VALUES('list_issues', 'github', 'List issues in a repository')",
            "INSERT INTO tools(name, server, desc) VALUES('search_repositories', 'github', 'Search repositories by name')",
            "INSERT INTO tools(name, server, desc) VALUES('kc_query_vault', 'knowledge-compiler', '查询知识库里的笔记')",
        ]
        for sql in inserts {
            XCTAssertEqual(sqlite3_exec(handle, sql, nil, nil, nil), SQLITE_OK)
        }

        // bm25 排序：name 命中权重高（create_issue 命中 "issue"）
        var stmt: OpaquePointer?
        let q = "SELECT name FROM tools WHERE tools MATCH '\"issue\"' ORDER BY bm25(tools, 10.0, 3.0, 1.0)"
        XCTAssertEqual(sqlite3_prepare_v2(handle, q, -1, &stmt, nil), SQLITE_OK)
        defer { sqlite3_finalize(stmt) }
        var names: [String] = []
        while sqlite3_step(stmt) == SQLITE_ROW {
            names.append(String(cString: sqlite3_column_text(stmt, 0)))
        }
        XCTAssertEqual(Set(names), ["create_issue", "list_issues"])

        // trigram：中文 ≥3 字命中，2 字不命中（兜底依据）
        XCTAssertEqual(scalarInt(handle, "SELECT count(*) FROM tools WHERE tools MATCH '\"知识库\"'"), 1)
        XCTAssertEqual(scalarInt(handle, "SELECT count(*) FROM tools WHERE tools MATCH '\"知识\"'"), 0)
    }

    func testRebuildClearsOldDataAndRepeatedOpenClose() {
        let index = MCPToolIndex()
        index.rebuild(tools: [
            MCPIndexTool(server: "a", name: "alpha", description: "first"),
            MCPIndexTool(server: "a", name: "beta", description: "second"),
        ])
        XCTAssertEqual(index.count, 2)
        XCTAssertEqual(index.search(query: "alpha", server: nil, limit: 5).results.map(\.tool), ["alpha"])
        index.rebuild(tools: [MCPIndexTool(server: "b", name: "gamma", description: "third")])
        XCTAssertEqual(index.count, 1)
        XCTAssertTrue(index.search(query: "alpha", server: nil, limit: 5).results.isEmpty)
        XCTAssertEqual(index.search(query: "gamma", server: nil, limit: 5).results.map(\.tool), ["gamma"])

        for _ in 0..<100 {
            let idx = MCPToolIndex()
            idx.rebuild(tools: [MCPIndexTool(server: "s", name: "abc", description: "hello world")])
            XCTAssertEqual(idx.search(query: "hello", server: nil, limit: 3).results.count, 1)
            idx.close()
        }
    }

    private func scalarInt(_ db: OpaquePointer, _ sql: String) -> Int32 {
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else { return -1 }
        defer { sqlite3_finalize(stmt) }
        guard sqlite3_step(stmt) == SQLITE_ROW else { return -1 }
        return sqlite3_column_int(stmt, 0)
    }
}
