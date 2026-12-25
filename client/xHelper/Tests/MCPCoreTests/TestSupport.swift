import XCTest
#if os(macOS)
@testable import MCPCore

enum MCPTestError: Error {
    case missingFakeMCP(String)
}

final class TestClock: @unchecked Sendable {
    private let lock = NSLock()
    private var current: Date

    init(_ date: Date = Date(timeIntervalSince1970: 1_800_000_000)) {
        current = date
    }

    @Sendable func now() -> Date {
        lock.withLock { current }
    }

    func advance(_ secs: TimeInterval) {
        lock.withLock { current = current.addingTimeInterval(secs) }
    }
}

enum MCPTestSupport {
    static func fakeMCPPath() throws -> String {
        let bundleURL = Bundle(for: MCPConfigStoreTests.self).bundleURL
        let candidate = bundleURL.deletingLastPathComponent().appendingPathComponent("FakeMCP").path
        if FileManager.default.isExecutableFile(atPath: candidate) {
            return candidate
        }
        let srcDir = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let alt = srcDir.deletingLastPathComponent().deletingLastPathComponent()
            .appendingPathComponent(".build/out/Products/Debug/FakeMCP").path
        if FileManager.default.isExecutableFile(atPath: alt) {
            return alt
        }
        throw MCPTestError.missingFakeMCP("FakeMCP 不存在：\(candidate) / \(alt)")
    }

    static func tempPath(_ label: String) -> String {
        FileManager.default.temporaryDirectory
            .appendingPathComponent("mcp-test-\(label)-\(UUID().uuidString)").path
    }

    static func makeEntry(
        _ name: String,
        mode: String = "normal",
        extraArgs: [String] = [],
        record: String? = nil,
        enabled: Bool = true,
        trusted: Bool = false,
        allowlist: Set<String>? = nil,
        description: String = ""
    ) throws -> MCPServerEntry {
        let exe = try fakeMCPPath()
        var args = ["--mode", mode] + extraArgs
        if let record, !record.isEmpty {
            args += ["--record", record]
        }
        return MCPServerEntry(
            name: name,
            command: exe,
            args: args,
            env: [:],
            description: description,
            enabled: enabled,
            trusted: trusted,
            toolAllowlist: allowlist
        )
    }

    static func makeStore() -> (MCPConfigStore, URL) {
        let dir = URL(fileURLWithPath: tempPath("store"))
        return (MCPConfigStore(rootDirectory: dir), dir)
    }

    /// 空配置 manager（configure 后无 entries）；之后 `reload(entries:)` 会触发新增探测。
    static func makeManager(
        maxConcurrent: Int? = nil,
        cooldownSecs: TimeInterval = 60,
        idleTimeoutSecs: TimeInterval? = nil,
        startTimeout: TimeInterval = 2.0,
        killGrace: TimeInterval = 0.2,
        clock: TestClock = TestClock(),
        sleep: (@Sendable (TimeInterval) async throws -> Void)? = nil
    ) async -> (store: MCPConfigStore, root: URL, manager: MCPManager, clock: TestClock) {
        let (store, root) = makeStore()
        let sleeper: @Sendable (TimeInterval) async throws -> Void = sleep ?? { _ in
            try await Task.sleep(nanoseconds: 3_600_000_000_000)
        }
        let manager = MCPManager(
            now: clock.now,
            sleep: sleeper,
            maxConcurrent: maxConcurrent,
            cooldownSecs: cooldownSecs,
            idleTimeoutSecs: idleTimeoutSecs,
            startTimeout: startTimeout,
            killGrace: killGrace
        )
        await manager.configure(store: store)
        return (store, root, manager, clock)
    }

    /// 预置配置的 manager（configure 只读快照，不启动/不探测）。
    static func makeLoadedManager(
        entries: [MCPServerEntry],
        maxConcurrent: Int? = nil,
        cooldownSecs: TimeInterval = 60,
        idleTimeoutSecs: TimeInterval? = nil,
        startTimeout: TimeInterval = 2.0,
        killGrace: TimeInterval = 0.2,
        clock: TestClock = TestClock()
    ) async throws -> (store: MCPConfigStore, root: URL, manager: MCPManager, clock: TestClock) {
        let (store, root) = makeStore()
        try await store.save(entries: entries)
        let sleeper: @Sendable (TimeInterval) async throws -> Void = { _ in
            try await Task.sleep(nanoseconds: 3_600_000_000_000)
        }
        let manager = MCPManager(
            now: clock.now,
            sleep: sleeper,
            maxConcurrent: maxConcurrent,
            cooldownSecs: cooldownSecs,
            idleTimeoutSecs: idleTimeoutSecs,
            startTimeout: startTimeout,
            killGrace: killGrace
        )
        await manager.configure(store: store)
        return (store, root, manager, clock)
    }

    static func jsonObject(_ text: String) -> [String: Any] {
        guard let obj = try? JSONSerialization.jsonObject(with: Data(text.utf8)) as? [String: Any] else {
            return [:]
        }
        return obj
    }

    static func jsonObject(_ data: Data) -> [String: Any] {
        (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] ?? [:]
    }

    static func readRecords(_ path: String) -> [[String: Any]] {
        guard let text = try? String(contentsOfFile: path, encoding: .utf8) else { return [] }
        return text.split(separator: "\n").compactMap {
            guard let data = String($0).data(using: .utf8),
                  let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return nil }
            return obj
        }
    }

    static func spawnPids(_ path: String) -> [Int32] {
        readRecords(path).filter { ($0["event"] as? String) == "spawn" }
            .compactMap { ($0["pid"] as? NSNumber)?.int32Value }
    }

    static func childPids(_ path: String) -> [Int32] {
        readRecords(path).filter { ($0["event"] as? String) == "child" }
            .compactMap { ($0["child_pid"] as? NSNumber)?.int32Value }
    }

    static func callRecords(_ path: String) -> [[String: Any]] {
        readRecords(path).filter { ($0["event"] as? String) == "call" }
    }

    static func isAlive(_ pid: Int32) -> Bool {
        if kill(pid, 0) == 0 { return true }
        return errno == EPERM
    }

    static func waitUntil(
        timeout: TimeInterval = 3,
        _ condition: @escaping @Sendable () async -> Bool
    ) async -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if await condition() { return true }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
        return await condition()
    }

    static func execProvider(
        _ provider: MCPMetaToolProvider,
        _ tool: String,
        _ args: [String: Any],
        budget: Int? = nil,
        deadline: TimeInterval? = nil
    ) async throws -> (object: [String: Any], text: String) {
        let ctx = ExecuteContext(budgetBytes: budget, deadlineSecs: deadline, owner: nil)
        let result = try await provider.execute(tool: tool, arguments: args, context: ctx)
        let data = result.serverResult ?? Data()
        let text = String(decoding: data, as: UTF8.self)
        return (jsonObject(text), text)
    }
}
#endif
