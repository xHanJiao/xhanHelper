import XCTest
@testable import LocalBackendCore

final class RetiredActivityQueueCleanupTests: XCTestCase {
    private var root: URL!

    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory
            .appendingPathComponent("xhan-retired-activity-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        if let root, FileManager.default.fileExists(atPath: root.path) {
            try FileManager.default.removeItem(at: root)
        }
    }

    func testRemovesOnlyActivityQueueDirectory() throws {
        let queue = root.appendingPathComponent("activity", isDirectory: true)
        let segments = queue.appendingPathComponent("segments", isDirectory: true)
        try FileManager.default.createDirectory(at: segments, withIntermediateDirectories: true)
        try Data("{}".utf8).write(to: segments.appendingPathComponent("001.jsonl"))
        let keep = root.appendingPathComponent("xhan_helper.db")
        try Data("db".utf8).write(to: keep)

        XCTAssertNil(LocalPaths.removeRetiredActivityQueue(under: root))
        XCTAssertFalse(FileManager.default.fileExists(atPath: queue.path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: keep.path))
    }

    func testMissingDirectoryIsSuccess() {
        XCTAssertNil(LocalPaths.removeRetiredActivityQueue(under: root))
    }

    func testDoesNotDeleteRegularFileNamedActivity() throws {
        // 只清活动埋点的目录；万一那里是个普通文件，不越权删除。
        let file = root.appendingPathComponent("activity")
        try Data("keep".utf8).write(to: file)

        XCTAssertNil(LocalPaths.removeRetiredActivityQueue(under: root))
        XCTAssertTrue(FileManager.default.fileExists(atPath: file.path))
    }
}
