import XCTest
@testable import LocalBackendCore

/// 钉住「dev 永远不能碰 prod 备份/数据」这条核心安全属性（跨 env 隔离）。
final class LocalBackupIsolationTests: XCTestCase {

    // MARK: - 归档名解析

    func testEnvOfParsesEnvironment() {
        XCTAssertEqual(LocalBackup.envOf(name: "xhanHelper-dev-20260929-221722.tar.gz"), "dev")
        XCTAssertEqual(LocalBackup.envOf(name: "xhanHelper-prod-20260929-205513.tar.gz"), "prod")
        XCTAssertNil(LocalBackup.envOf(name: "xhanHelper-20260929-205513.tar.gz"), "缺 env 段应解析失败")
        XCTAssertNil(LocalBackup.envOf(name: "other-dev-20260929-205513.tar.gz"), "非本前缀应解析失败")
        XCTAssertNil(LocalBackup.envOf(name: "xhanHelper-dev-20260929.txt"), "非 tar.gz 应解析失败")
    }

    // MARK: - 归档删除守卫

    func testDeleteRefusesForeignEnv() {
        let foreign = LocalBackup.env == "dev" ? "prod" : "dev"
        let name = "xhanHelper-\(foreign)-20260101-000000.tar.gz"
        let file = LocalBackupFile(
            name: name,
            url: URL(fileURLWithPath: "/tmp/\(name)"),
            bytes: 0,
            date: .distantPast
        )
        XCTAssertThrowsError(try LocalBackup.delete(file)) { error in
            guard case LocalBackupError.foreignEnvDelete(let env) = error else {
                return XCTFail("应抛 foreignEnvDelete，实际：\(error)")
            }
            XCTAssertEqual(env, foreign)
        }
    }

    func testDeleteAllowsOwnEnv() throws {
        let name = "xhanHelper-\(LocalBackup.env)-20260101-000000.tar.gz"
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("x".utf8).write(to: url)
        let file = LocalBackupFile(name: name, url: url, bytes: 1, date: Date())
        XCTAssertNoThrow(try LocalBackup.delete(file))
        XCTAssertFalse(FileManager.default.fileExists(atPath: url.path), "本环境归档应被删除")
    }

    // MARK: - 安全副本删除守卫

    func testDeleteSafetyRefusesForeignEnv() {
        let other = LocalPaths.isDev ? LocalPaths.prodDataRootName : LocalPaths.devDataRootName
        let url = URL(fileURLWithPath: "/tmp/\(other).pre-restore-20260101-000000")
        let safety = LocalBackupSafety(url: url, bytes: 0, date: .distantPast)
        XCTAssertThrowsError(try LocalBackup.deleteSafety(safety)) { error in
            guard case LocalBackupError.foreignEnvSafety = error else {
                return XCTFail("应抛 foreignEnvSafety，实际：\(error)")
            }
        }
    }

    func testDeleteSafetyAllowsOwnEnv() throws {
        let parent = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: parent, withIntermediateDirectories: true)
        let url = parent.appendingPathComponent("\(LocalPaths.dataRootName).pre-restore-20260101-000000")
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
        let safety = LocalBackupSafety(url: url, bytes: 0, date: Date())
        XCTAssertNoThrow(try LocalBackup.deleteSafety(safety))
        XCTAssertFalse(FileManager.default.fileExists(atPath: url.path), "本环境安全副本应被删除")
    }

    // MARK: - 前缀互不包含（隐式耦合的回归网）

    func testSafetyPrefixesAreDisjoint() {
        let devPrefix = LocalBackup.safetyPrefix(dataRoot: URL(fileURLWithPath: "/tmp/\(LocalPaths.devDataRootName)"))
        let prodPrefix = LocalBackup.safetyPrefix(dataRoot: URL(fileURLWithPath: "/tmp/\(LocalPaths.prodDataRootName)"))
        XCTAssertFalse(devPrefix.hasPrefix(prodPrefix))
        XCTAssertFalse(prodPrefix.hasPrefix(devPrefix))

        // 真实目录名（含时间戳）不得误配到另一个环境，否则会被误列/误删。
        let devCopy = "\(LocalPaths.devDataRootName).pre-restore-20260101-000000"
        let prodCopy = "\(LocalPaths.prodDataRootName).pre-restore-20260101-000000"
        XCTAssertTrue(devCopy.hasPrefix(devPrefix))
        XCTAssertTrue(prodCopy.hasPrefix(prodPrefix))
        XCTAssertFalse(devCopy.hasPrefix(prodPrefix), "dev 安全副本不能被 prod 前缀匹配")
        XCTAssertFalse(prodCopy.hasPrefix(devPrefix), "prod 安全副本不能被 dev 前缀匹配")
    }

    // MARK: - 同秒二次操作不撞名

    func testUniqueSafetyURLAvoidsCollision() throws {
        let parent = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: parent, withIntermediateDirectories: true)
        let root = parent.appendingPathComponent(LocalPaths.dataRootName)
        let date = Date(timeIntervalSince1970: 0)

        let first = LocalBackup.uniqueSafetyURL(dataRoot: root, date: date)
        try FileManager.default.createDirectory(at: first, withIntermediateDirectories: true)
        let second = LocalBackup.uniqueSafetyURL(dataRoot: root, date: date)

        XCTAssertNotEqual(first.path, second.path)
        XCTAssertTrue(second.lastPathComponent.hasPrefix(first.lastPathComponent))
    }
    // MARK: - 恢复时保留本机 mcp/（不进归档，旧归档不覆盖）

    func testRestoreKeepsCurrentMCPDirectoryAndIgnoresArchivedMCP() throws {
        let fm = FileManager.default
        let parent = fm.temporaryDirectory.appendingPathComponent("restore-mcp-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: parent, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: parent) }

        // 归档：只含 db + 旧归档自带的 mcp/（旧归档不应覆盖当前配置）
        let archiveSrc = parent.appendingPathComponent("archive-src", isDirectory: true)
        try fm.createDirectory(at: archiveSrc.appendingPathComponent("mcp", isDirectory: true), withIntermediateDirectories: true)
        try Data("NEWDB".utf8).write(to: archiveSrc.appendingPathComponent("xhan_helper.db"))
        try Data("OLD-CONFIG".utf8).write(to: archiveSrc.appendingPathComponent("mcp/servers.json"))
        let archive = parent.appendingPathComponent("xhanHelper-dev-20260101-000000.tar.gz")
        let packed = try LocalBackup.runProcess("/usr/bin/tar", ["-czf", archive.path, "-C", archiveSrc.path, "xhan_helper.db", "mcp"])
        XCTAssertEqual(packed.status, 0, packed.stderr)

        // 当前数据根：db + 本机 mcp/（配置与缓存）
        let root = parent.appendingPathComponent("xhanHelper-dev", isDirectory: true)
        try fm.createDirectory(at: root.appendingPathComponent("mcp/cache", isDirectory: true), withIntermediateDirectories: true)
        try Data("OLDB".utf8).write(to: root.appendingPathComponent("xhan_helper.db"))
        try Data("current-config".utf8).write(to: root.appendingPathComponent("mcp/servers.json"))
        try Data("cache-a".utf8).write(to: root.appendingPathComponent("mcp/cache/a.json"))

        let safety = try LocalBackup.restore(archive: archive, dataRoot: root)
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("xhan_helper.db"), encoding: .utf8), "NEWDB")
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("mcp/servers.json"), encoding: .utf8), "current-config")
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("mcp/cache/a.json"), encoding: .utf8), "cache-a")
        // 安全副本保留当前配置
        XCTAssertEqual(try String(contentsOf: safety.appendingPathComponent("mcp/servers.json"), encoding: .utf8), "current-config")

        // 当前没有 mcp/：旧归档自带的 mcp/ 不得被恢复进来
        let root2 = parent.appendingPathComponent("xhanHelper-dev-2", isDirectory: true)
        try fm.createDirectory(at: root2, withIntermediateDirectories: true)
        try Data("OLDB".utf8).write(to: root2.appendingPathComponent("xhan_helper.db"))
        _ = try LocalBackup.restore(archive: archive, dataRoot: root2)
        XCTAssertEqual(try String(contentsOf: root2.appendingPathComponent("xhan_helper.db"), encoding: .utf8), "NEWDB")
        XCTAssertFalse(fm.fileExists(atPath: root2.appendingPathComponent("mcp").path), "旧归档的 mcp/ 不应覆盖/引入")
    }

    // MARK: - 恢复时保留本机 shell/（命令授权表；不进归档，旧归档不覆盖）

    func testRestoreKeepsCurrentShellDirectoryAndIgnoresArchivedShell() throws {
        let fm = FileManager.default
        let parent = fm.temporaryDirectory.appendingPathComponent("restore-shell-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: parent, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: parent) }

        // 归档：db + 旧归档自带的 shell/（不应覆盖当前授权表）
        let archiveSrc = parent.appendingPathComponent("archive-src", isDirectory: true)
        try fm.createDirectory(at: archiveSrc.appendingPathComponent("shell", isDirectory: true), withIntermediateDirectories: true)
        try Data("NEWDB".utf8).write(to: archiveSrc.appendingPathComponent("xhan_helper.db"))
        try Data("OLD-AUTH".utf8).write(to: archiveSrc.appendingPathComponent("shell/commands.json"))
        let archive = parent.appendingPathComponent("xhanHelper-dev-20260101-000001.tar.gz")
        let packed = try LocalBackup.runProcess("/usr/bin/tar", ["-czf", archive.path, "-C", archiveSrc.path, "xhan_helper.db", "shell"])
        XCTAssertEqual(packed.status, 0, packed.stderr)

        // 当前数据根：db + 本机 shell/
        let root = parent.appendingPathComponent("xhanHelper-dev", isDirectory: true)
        try fm.createDirectory(at: root.appendingPathComponent("shell", isDirectory: true), withIntermediateDirectories: true)
        try Data("OLDB".utf8).write(to: root.appendingPathComponent("xhan_helper.db"))
        try Data("current-auth".utf8).write(to: root.appendingPathComponent("shell/commands.json"))

        let safety = try LocalBackup.restore(archive: archive, dataRoot: root)
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("xhan_helper.db"), encoding: .utf8), "NEWDB")
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("shell/commands.json"), encoding: .utf8), "current-auth")
        XCTAssertEqual(try String(contentsOf: safety.appendingPathComponent("shell/commands.json"), encoding: .utf8), "current-auth")

        // 当前没有 shell/：旧归档自带的 shell/ 不得被恢复进来
        let root2 = parent.appendingPathComponent("xhanHelper-dev-2", isDirectory: true)
        try fm.createDirectory(at: root2, withIntermediateDirectories: true)
        try Data("OLDB".utf8).write(to: root2.appendingPathComponent("xhan_helper.db"))
        _ = try LocalBackup.restore(archive: archive, dataRoot: root2)
        XCTAssertEqual(try String(contentsOf: root2.appendingPathComponent("xhan_helper.db"), encoding: .utf8), "NEWDB")
        XCTAssertFalse(fm.fileExists(atPath: root2.appendingPathComponent("shell").path), "旧归档的 shell/ 不应覆盖/引入")
    }
}
