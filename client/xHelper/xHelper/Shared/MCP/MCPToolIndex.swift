#if os(macOS)
import Foundation
#if canImport(SQLiteFTS)
import SQLiteFTS
#endif

// MCPToolIndex — 固定版 SQLite FTS5 内存索引（trigram tokenizer + bm25）。
// 每个实例一个 `:memory:` 连接；只在 MCPManager actor 内使用。
// 自检（PRAGMA compile_options 无 ENABLE_FTS5 / forceUnavailable）→ 退化为 contains 扫描。

nonisolated struct MCPIndexTool: Equatable, Sendable {
    let server: String
    let name: String
    let description: String
}

nonisolated struct MCPIndexSearchResult: Equatable, Sendable {
    let server: String
    let tool: String
    let description: String
}

nonisolated struct MCPToolSearchOutcome: Equatable, Sendable {
    let totalMatches: Int
    let results: [MCPIndexSearchResult]
}

nonisolated enum MCPToolIndexError: LocalizedError {
    case sqlite(String)
    case notOpen

    var errorDescription: String? {
        switch self {
        case .sqlite(let msg): return "SQLite 错误：\(msg)"
        case .notOpen: return "SQLite 连接未打开"
        }
    }
}

nonisolated final class MCPToolIndex: @unchecked Sendable {
    static let descriptionIndexMaxChars = 400
    static let shortQueryMinLength = 3

    private var db: OpaquePointer?
    private var allTools: [MCPIndexTool] = []
    private(set) var available: Bool
    private(set) var count: Int = 0

    private static let SQLITE_TRANSIENT = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

    /// - Parameter forceUnavailable: 测试注入「无 FTS5」路径（强制 contains 退化）。
    init(forceUnavailable: Bool = false) {
        if forceUnavailable {
            available = false
            MCPLog.info("[MCPToolIndex] forceUnavailable=true → contains 兜底模式")
            return
        }
        var handle: OpaquePointer?
        let rc = sqlite3_open(":memory:", &handle)
        guard rc == SQLITE_OK, let handle else {
            let msg = handle.map { String(cString: sqlite3_errmsg($0)) } ?? "open 失败"
            if let handle { sqlite3_close(handle) }
            MCPLog.error("[MCPToolIndex] 打开内存库失败（\(msg)），退化为 contains")
            available = false
            return
        }
        db = handle
        var fts5 = false
        if let options = try? Self.compileOptions(handle) {
            fts5 = options.contains("ENABLE_FTS5")
        }
        if fts5 {
            let sql = "CREATE VIRTUAL TABLE tools USING fts5(name, server, desc, tokenize='trigram')"
            if sqlite3_exec(handle, sql, nil, nil, nil) == SQLITE_OK {
                available = true
            } else {
                MCPLog.error("[MCPToolIndex] 建 FTS5 表失败（\(String(cString: sqlite3_errmsg(handle)))），退化为 contains")
                available = false
            }
        } else {
            MCPLog.error("[MCPToolIndex] 编译选项缺少 ENABLE_FTS5，退化为 contains")
            available = false
        }
    }

    deinit {
        if let db {
            sqlite3_close(db)
        }
    }

    func close() {
        if let db {
            sqlite3_close(db)
            self.db = nil
        }
    }

    nonisolated static func compileOptions(_ handle: OpaquePointer) throws -> [String] {
        var stmt: OpaquePointer?
        let rc = sqlite3_prepare_v2(handle, "PRAGMA compile_options", -1, &stmt, nil)
        guard rc == SQLITE_OK, let stmt else {
            throw MCPToolIndexError.sqlite(String(cString: sqlite3_errmsg(handle)))
        }
        defer { sqlite3_finalize(stmt) }
        var out: [String] = []
        while true {
            let step = sqlite3_step(stmt)
            if step == SQLITE_ROW {
                if let cstr = sqlite3_column_text(stmt, 0) {
                    out.append(String(cString: cstr))
                }
            } else if step == SQLITE_DONE {
                break
            } else {
                throw MCPToolIndexError.sqlite(String(cString: sqlite3_errmsg(handle)))
            }
        }
        return out
    }

    /// 全量重建索引。SQL 失败记录日志并降级为 contains 模式（不静默吞）。
    func rebuild(tools: [MCPIndexTool]) {
        allTools = tools
        count = tools.count
        guard available, let db else { return }
        let begin = sqlite3_exec(db, "BEGIN IMMEDIATE", nil, nil, nil)
        if begin != SQLITE_OK {
            degrade("BEGIN 失败：\(String(cString: sqlite3_errmsg(db)))")
            return
        }
        if sqlite3_exec(db, "DELETE FROM tools", nil, nil, nil) != SQLITE_OK {
            let msg = String(cString: sqlite3_errmsg(db))
            sqlite3_exec(db, "ROLLBACK", nil, nil, nil)
            degrade("DELETE 失败：\(msg)")
            return
        }
        var stmt: OpaquePointer?
        let sql = "INSERT INTO tools(name, server, desc) VALUES(?, ?, ?)"
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            let msg = String(cString: sqlite3_errmsg(db))
            sqlite3_exec(db, "ROLLBACK", nil, nil, nil)
            degrade("prepare INSERT 失败：\(msg)")
            return
        }
        defer { sqlite3_finalize(stmt) }
        for tool in tools {
            sqlite3_reset(stmt)
            sqlite3_clear_bindings(stmt)
            sqlite3_bind_text(stmt, 1, tool.name, -1, Self.SQLITE_TRANSIENT)
            sqlite3_bind_text(stmt, 2, tool.server, -1, Self.SQLITE_TRANSIENT)
            let desc = String(tool.description.prefix(Self.descriptionIndexMaxChars))
            sqlite3_bind_text(stmt, 3, desc, -1, Self.SQLITE_TRANSIENT)
            let step = sqlite3_step(stmt)
            if step != SQLITE_DONE {
                let msg = String(cString: sqlite3_errmsg(db))
                sqlite3_exec(db, "ROLLBACK", nil, nil, nil)
                degrade("INSERT 失败：\(msg)")
                return
            }
        }
        if sqlite3_exec(db, "COMMIT", nil, nil, nil) != SQLITE_OK {
            let msg = String(cString: sqlite3_errmsg(db))
            sqlite3_exec(db, "ROLLBACK", nil, nil, nil)
            degrade("COMMIT 失败：\(msg)")
            return
        }
    }

    private func degrade(_ why: String) {
        MCPLog.error("[MCPToolIndex] \(why)；降级为 contains 扫描")
        available = false
    }

    // MARK: - 查询

    /// 统一检索：精确名前置（工具名包含规范化 query）+ BM25（≥3 字符）或 contains（<3 字符/不可用）。
    /// `server` 可选过滤；`limit` 由调用方保证 ≥1。
    func search(query: String, server: String?, limit: Int) -> MCPToolSearchOutcome {
        let trimmed = query.trimmingCharacters(in: .whitespacesAndNewlines)
        let q = trimmed.lowercased()
        guard !q.isEmpty, limit > 0 else {
            return MCPToolSearchOutcome(totalMatches: 0, results: [])
        }
        let scoped = allTools.filter { server == nil || $0.server == server }

        // 1) 精确名前置：q 是工具名的前缀/子串（含精确相等）
        var front: [MCPIndexTool] = []
        var frontKeys = Set<String>()
        for t in scoped where t.name.lowercased().contains(q) {
            front.append(t)
            frontKeys.insert(Self.key(server: t.server, name: t.name))
        }
        front.sort { ($0.server, $0.name) < ($1.server, $1.name) }

        // 2) 其余命中：短查询或无 FTS5 → contains 扫描；否则 FTS5 BM25
        var rest: [MCPIndexSearchResult] = []
        var total = front.count
        if q.count < Self.shortQueryMinLength || !available {
            let contains = Self.containsSearch(scoped: scoped, q: q, exclude: frontKeys)
            rest = contains.results
            total = front.count + contains.allMatches
        } else {
            do {
                let fts = try Self.ftsSearch(db: db, query: trimmed, server: server, exclude: frontKeys)
                rest = fts.results
                total = front.count + fts.allMatches
            } catch {
                MCPLog.error("[MCPToolIndex] FTS5 查询失败（\(error.localizedDescription)）；本次退化为 contains")
                let contains = Self.containsSearch(scoped: scoped, q: q, exclude: frontKeys)
                rest = contains.results
                total = front.count + contains.allMatches
            }
        }

        // 3) 合并截断：前置优先，再按 FTS/contains 结果顺序补齐
        var out: [MCPIndexSearchResult] = []
        for t in front {
            if out.count >= limit { break }
            out.append(MCPIndexSearchResult(server: t.server, tool: t.name, description: t.description))
        }
        for r in rest {
            if out.count >= limit { break }
            out.append(r)
        }
        return MCPToolSearchOutcome(totalMatches: total, results: out)
    }

    private static func key(server: String, name: String) -> String {
        "\(server)\u{1F}\(name)"
    }

    /// 大小写不敏感 contains（name/server/desc）：name 命中在前，其后 desc/server 命中，
    /// 组内按 server asc → tool asc（字节稳定）。
    private static func containsSearch(
        scoped: [MCPIndexTool],
        q: String,
        exclude: Set<String>
    ) -> (results: [MCPIndexSearchResult], allMatches: Int) {
        var nameHits: [MCPIndexTool] = []
        var otherHits: [MCPIndexTool] = []
        for t in scoped {
            if exclude.contains(key(server: t.server, name: t.name)) { continue }
            if t.name.lowercased().contains(q) {
                nameHits.append(t)
            } else if t.server.lowercased().contains(q) || t.description.lowercased().contains(q) {
                otherHits.append(t)
            }
        }
        nameHits.sort { ($0.server, $0.name) < ($1.server, $1.name) }
        otherHits.sort { ($0.server, $0.name) < ($1.server, $1.name) }
        let mapped = (nameHits + otherHits).map {
            MCPIndexSearchResult(server: $0.server, tool: $0.name, description: $0.description)
        }
        return (mapped, mapped.count)
    }

    /// FTS5 查询：query 按 phrase 转义（双引号包裹、内部 `"` 双写），从根避免语法注入/报错。
    private static func ftsSearch(
        db: OpaquePointer?,
        query: String,
        server: String?,
        exclude: Set<String>
    ) throws -> (results: [MCPIndexSearchResult], allMatches: Int) {
        guard let db else { throw MCPToolIndexError.notOpen }
        let escaped = "\"" + query.replacingOccurrences(of: "\"", with: "\"\"") + "\""
        let sql: String
        if server != nil {
            sql = "SELECT name, server, desc, bm25(tools, 10.0, 3.0, 1.0) AS score FROM tools WHERE tools MATCH ? AND server = ? ORDER BY score ASC, server ASC, name ASC"
        } else {
            sql = "SELECT name, server, desc, bm25(tools, 10.0, 3.0, 1.0) AS score FROM tools WHERE tools MATCH ? ORDER BY score ASC, server ASC, name ASC"
        }
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw MCPToolIndexError.sqlite(String(cString: sqlite3_errmsg(db)))
        }
        defer { sqlite3_finalize(stmt) }
        sqlite3_bind_text(stmt, 1, escaped, -1, SQLITE_TRANSIENT)
        if let server {
            sqlite3_bind_text(stmt, 2, server, -1, SQLITE_TRANSIENT)
        }
        var results: [MCPIndexSearchResult] = []
        var all = 0
        while true {
            let step = sqlite3_step(stmt)
            if step == SQLITE_ROW {
                let name = Self.columnText(stmt, 0)
                let srv = Self.columnText(stmt, 1)
                let desc = Self.columnText(stmt, 2)
                if exclude.contains(key(server: srv, name: name)) { continue }
                all += 1
                results.append(MCPIndexSearchResult(server: srv, tool: name, description: desc))
            } else if step == SQLITE_DONE {
                break
            } else {
                throw MCPToolIndexError.sqlite(String(cString: sqlite3_errmsg(db)))
            }
        }
        return (results, all)
    }

    private static func columnText(_ stmt: OpaquePointer, _ index: Int32) -> String {
        guard let cstr = sqlite3_column_text(stmt, index) else { return "" }
        return String(cString: cstr)
    }
}
#endif
