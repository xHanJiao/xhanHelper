import XCTest
@testable import ArtifactHTMLCacheCore

final class ArtifactHTMLCacheTests: XCTestCase {
    private var dir: URL!

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("ArtifactHTMLCacheTests-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        if let dir { try? FileManager.default.removeItem(at: dir) }
    }

    func testStoreLoadRemove() throws {
        let cache = ArtifactHTMLCache(dir: dir)
        let etag = "\"v1\""

        XCTAssertNil(cache.load(id: "a1"))
        try cache.store(id: "a1", html: "<html>一</html>", etag: etag)
        XCTAssertEqual(cache.load(id: "a1")?.html, "<html>一</html>")
        XCTAssertEqual(cache.load(id: "a1")?.etag, etag)

        cache.remove(ids: ["a1"])
        XCTAssertNil(cache.load(id: "a1"))
        cache.remove(ids: ["a1"]) // 幂等
    }

    func testStoreWithoutEtagClearsOldTag() throws {
        let cache = ArtifactHTMLCache(dir: dir)
        try cache.store(id: "a1", html: "旧", etag: "\"v1\"")
        try cache.store(id: "a1", html: "新", etag: nil)

        XCTAssertEqual(cache.load(id: "a1")?.html, "新")
        XCTAssertNil(cache.load(id: "a1")?.etag)
    }

    func testPruneDeletesOldest() throws {
        // 每条 html 8 字节 + etag 3 字节；上限 15 → 存第二条后必须淘汰最旧那条
        let cache = ArtifactHTMLCache(dir: dir, maxBytes: 15)
        try cache.store(id: "old", html: "12345678", etag: "\"a\"")
        setModificationDate(dir.appendingPathComponent("old.html"), .init(timeIntervalSince1970: 1))
        setModificationDate(dir.appendingPathComponent("old.etag"), .init(timeIntervalSince1970: 1))

        try cache.store(id: "new", html: "12345678", etag: "\"b\"")

        XCTAssertNil(cache.load(id: "old"))
        XCTAssertEqual(cache.load(id: "new")?.html, "12345678")
    }

    func testTouchBumpsMtime() throws {
        let cache = ArtifactHTMLCache(dir: dir)
        try cache.store(id: "a1", html: "x", etag: "\"v1\"")
        let url = dir.appendingPathComponent("a1.html")
        setModificationDate(url, .init(timeIntervalSince1970: 1))

        cache.touch(id: "a1")

        let mtime = try FileManager.default.attributesOfItem(atPath: url.path)[.modificationDate] as? Date
        XCTAssertGreaterThan(mtime ?? .distantPast, Date(timeIntervalSince1970: 1))
    }

    func testClearAllRemovesCacheAndStaysUsable() throws {
        let cache = ArtifactHTMLCache(dir: dir)
        try cache.store(id: "a1", html: "<html>一</html>", etag: "\"v1\"")

        cache.clearAll()
        XCTAssertNil(cache.load(id: "a1"))
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.path))

        cache.clearAll() // 目录不存在时幂等

        try cache.store(id: "a2", html: "<html>二</html>", etag: nil)
        XCTAssertEqual(cache.load(id: "a2")?.html, "<html>二</html>")
    }

    // S-08：缓存 entry 存 policy_version / effective_js / image_ids；v0/缺省回退禁 JS。
    func testStoreLoadPolicyMetadata() throws {
        let cache = ArtifactHTMLCache(dir: dir)
        let img = "123e4567-e89b-42d3-a456-426614174000"
        try cache.store(id: "v1", html: "<html>v1</html>", etag: "\"e1\"",
                        policyVersion: 1, effectiveJS: true, imageIDs: [img])
        let e = try XCTUnwrap(cache.load(id: "v1"))
        XCTAssertEqual(e.html, "<html>v1</html>")
        XCTAssertEqual(e.etag, "\"e1\"")
        XCTAssertEqual(e.policyVersion, 1)
        XCTAssertTrue(e.effectiveJS)
        XCTAssertEqual(e.imageIDs, [img])

        // v0 写覆盖：元数据清理，即使传了 effectiveJS=true 也按禁 JS
        try cache.store(id: "v1", html: "<html>v0</html>", etag: nil, policyVersion: 0, effectiveJS: true, imageIDs: [])
        let e0 = try XCTUnwrap(cache.load(id: "v1"))
        XCTAssertEqual(e0.policyVersion, 0)
        XCTAssertFalse(e0.effectiveJS)
        XCTAssertTrue(e0.imageIDs.isEmpty)
        XCTAssertNil(e0.etag)

        // 旧缓存（无 .meta）按 0/false/空处理
        try "<html>legacy</html>".write(to: dir.appendingPathComponent("legacy.html"), atomically: true, encoding: .utf8)
        let legacy = try XCTUnwrap(cache.load(id: "legacy"))
        XCTAssertEqual(legacy.policyVersion, 0)
        XCTAssertFalse(legacy.effectiveJS)
        XCTAssertTrue(legacy.imageIDs.isEmpty)

        // 坏 meta 安全降级（v0/禁 JS/空白名单）
        try Data("not json".utf8).write(to: dir.appendingPathComponent("v1.meta"))
        let broken = try XCTUnwrap(cache.load(id: "v1"))
        XCTAssertEqual(broken.policyVersion, 0)
        XCTAssertFalse(broken.effectiveJS)
        XCTAssertTrue(broken.imageIDs.isEmpty)

        // remove / touch 覆盖 meta 文件
        cache.remove(ids: ["v1"])
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.appendingPathComponent("v1.meta").path))
        XCTAssertNil(cache.load(id: "v1"))
    }

    func testRejectsUnsafeID() throws {
        let cache = ArtifactHTMLCache(dir: dir)

        XCTAssertNil(cache.load(id: "../evil"))
        XCTAssertThrowsError(try cache.store(id: "../evil", html: "x", etag: nil))
        cache.remove(ids: ["../evil"]) // 不崩即可
    }

    private func setModificationDate(_ url: URL, _ date: Date) {
        try? FileManager.default.setAttributes([.modificationDate: date], ofItemAtPath: url.path)
    }
}
