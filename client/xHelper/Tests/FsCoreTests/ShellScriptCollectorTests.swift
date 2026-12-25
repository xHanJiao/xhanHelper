#if os(macOS)
import XCTest
#if canImport(Darwin)
import Darwin
#endif
@testable import FsCore

final class ShellScriptCollectorTests: XCTestCase {

    private var workdir = "/tmp"
    private var extraDir = "/tmp"
    private var oldPermanentDirs: [String] = []
    private var oldTrust: Any?

    override func setUp() {
        super.setUp()
        oldPermanentDirs = DirectoryAuthorizationManager.shared.permanentDirs
        oldTrust = UserDefaults.standard.object(forKey: ToolTrustFlags.defaultsKey)
        UserDefaults.standard.removeObject(forKey: ToolTrustFlags.defaultsKey)
        DirectoryAuthorizationManager.shared.permanentDirs = []

        let dir = NSTemporaryDirectory() + "collector-\(UUID().uuidString)"
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        workdir = FsPath.resolve(dir)
        DirectoryAuthorizationManager.shared.authorize(workdir, permanent: true)

        let other = NSTemporaryDirectory() + "collector-other-\(UUID().uuidString)"
        try? FileManager.default.createDirectory(atPath: other, withIntermediateDirectories: true)
        extraDir = FsPath.resolve(other)
    }

    override func tearDown() {
        if let oldTrust {
            UserDefaults.standard.set(oldTrust, forKey: ToolTrustFlags.defaultsKey)
        } else {
            UserDefaults.standard.removeObject(forKey: ToolTrustFlags.defaultsKey)
        }
        DirectoryAuthorizationManager.shared.permanentDirs = oldPermanentDirs
        try? FileManager.default.removeItem(atPath: workdir)
        try? FileManager.default.removeItem(atPath: extraDir)
        super.tearDown()
    }

    private func writeFile(_ name: String, data: Data, in dir: String? = nil) -> String {
        let path = ((dir ?? workdir) as NSString).appendingPathComponent(name)
        try? FileManager.default.createDirectory(atPath: (path as NSString).deletingLastPathComponent,
                                                 withIntermediateDirectories: true)
        FileManager.default.createFile(atPath: path, contents: data, attributes: nil)
        try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: path)
        return FsPath.resolve(path)
    }

    private func stage(_ exec: String, _ args: [String], connector: ShellConnector = .first) -> ShellStagePlan {
        ShellStagePlan(argv: [exec] + args, connector: connector, executablePath: exec,
                       classification: .highRisk, expectedSHA256: nil)
    }

    private func collect(_ stages: [ShellStagePlan]) -> ShellScriptCollection {
        ShellScriptCollector.collect(stages: stages, workdir: workdir, fullTrust: false)
    }

    // MARK: - 参数识别

    func testScriptPathArgumentRecognition() {
        func arg(_ base: String, _ argv: [String]) -> String? {
            ShellScriptCollector.scriptPathArgument(base: base, argv: argv)
        }
        XCTAssertEqual(arg("python3", ["python3", "scripts/a.py", "x"]), "scripts/a.py")
        XCTAssertNil(arg("python3", ["python3", "-c", "print(1)"]))
        XCTAssertNil(arg("python3", ["python3", "-m", "pytest"]))
        XCTAssertEqual(arg("python3", ["python3", "-W", "ignore", "a.py"]), "a.py")
        XCTAssertEqual(arg("python3.12", ["python3.12", "-u", "a.py"]), "a.py")
        XCTAssertEqual(arg("node", ["node", "-r", "ts-node", "a.js"]), "a.js")
        XCTAssertNil(arg("node", ["node", "-e", "1"]))
        XCTAssertNil(arg("node", ["node", "--eval", "1"]))
        XCTAssertNil(arg("sh", ["sh", "-c", "echo hi"]))
        XCTAssertEqual(arg("sh", ["sh", "s.sh"]), "s.sh")
        XCTAssertEqual(arg("bash", ["bash", "--", "s.sh"]), "s.sh")
        XCTAssertNil(arg("osascript", ["osascript", "-e", "1"]))
        XCTAssertEqual(arg("osascript", ["osascript", "s.scpt"]), "s.scpt")
        XCTAssertEqual(arg("deno", ["deno", "run", "main.ts"]), "main.ts")
        XCTAssertNil(arg("deno", ["deno", "eval", "1"]))
        XCTAssertNil(arg("vault-extract", ["vault-extract", "a.pdf"]))
        XCTAssertNil(arg("python3", ["python3", "-"]))
    }

    // MARK: - 收集规则

    func testCollectsAllStagesOnceAndDedupes() {
        let a = writeFile("a.py", data: Data("print('a')\n".utf8))
        let b = writeFile("b.py", data: Data("print('b')\n".utf8))
        let exec = "/fake/python3"
        let res = collect([
            stage(exec, ["a.py"]),
            stage(exec, ["b.py"], connector: .and),
            stage(exec, ["a.py"], connector: .seq),
        ])
        XCTAssertEqual(res.scripts.map(\.path), [a, b])
        XCTAssertEqual(res.scripts.map(\.content), ["print('a')\n", "print('b')\n"])
        XCTAssertEqual(res.uninspectedScripts, 0)
    }

    func testOversizedScriptNotTruncatedAndCounted() {
        let exact = writeFile("exact.py", data: Data(repeating: 0x61, count: 16384))
        let tooBig = writeFile("big.py", data: Data(repeating: 0x61, count: 16385))
        let exec = "/fake/python3"

        let exactRes = collect([stage(exec, ["exact.py"])])
        XCTAssertEqual(exactRes.scripts.map(\.path), [exact])
        XCTAssertEqual(exactRes.uninspectedScripts, 0)

        let bigRes = collect([stage(exec, ["big.py"])])
        XCTAssertTrue(bigRes.scripts.isEmpty)
        XCTAssertEqual(bigRes.uninspectedScripts, 1)
    }

    func testMoreThanThreeScriptsCappedAndCounted() {
        var stages: [ShellStagePlan] = []
        for i in 0..<4 {
            _ = writeFile("s\(i).py", data: Data("print(\(i))\n".utf8))
            stages.append(stage("/fake/python3", ["s\(i).py"], connector: i == 0 ? .first : .seq))
        }
        let res = collect(stages)
        XCTAssertEqual(res.scripts.count, 3)
        XCTAssertEqual(res.uninspectedScripts, 1)
    }

    func testTotalContentOver32KBCounted() {
        var stages: [ShellStagePlan] = []
        for i in 0..<3 {
            _ = writeFile("t\(i).py", data: Data(repeating: 0x62, count: 12000))
            stages.append(stage("/fake/python3", ["t\(i).py"], connector: i == 0 ? .first : .seq))
        }
        let res = collect(stages)
        XCTAssertEqual(res.scripts.count, 2)
        XCTAssertEqual(res.uninspectedScripts, 1)
    }

    func testUnsafeOrUnreadableScriptsCountedNotRead() {
        let outside = writeFile("outside.py", data: Data("print(1)".utf8), in: extraDir)
        _ = outside
        _ = writeFile("mysecret.py", data: Data("print(1)".utf8))
        _ = writeFile("binary.py", data: Data([0xFF, 0xFE, 0x00, 0x80]))
        let exec = "/fake/python3"
        let res = collect([
            stage(exec, ["\(extraDir)/outside.py"]),
            stage(exec, ["mysecret.py"], connector: .seq),
            stage(exec, ["binary.py"], connector: .seq),
            stage(exec, ["missing.py"], connector: .seq),
        ])
        XCTAssertTrue(res.scripts.isEmpty)
        XCTAssertEqual(res.uninspectedScripts, 4)
    }

    func testNonRegularScriptFileCountedNotRead() {
        // FIFO（特殊文件）若直接打开会阻塞/挂起 plan：必须按普通文件检查后计入未分析
        let fifo = (workdir as NSString).appendingPathComponent("pipe.py")
        XCTAssertEqual(mkfifo(fifo, 0o600), 0, "mkfifo failed")
        let res = collect([stage("/fake/python3", ["pipe.py"])])
        XCTAssertTrue(res.scripts.isEmpty)
        XCTAssertEqual(res.uninspectedScripts, 1)
    }

    func testClampUninspected() {
        XCTAssertEqual(ShellScriptCollector.clampUninspected(0), 0)
        XCTAssertEqual(ShellScriptCollector.clampUninspected(25), 20)
        XCTAssertEqual(ShellScriptCollector.clampUninspected(-3), 0)
    }

    // MARK: - 与 plan 共享一次读取

    func testPlanCollectsOnceForScanAndExplainRequest() {
        let py = writeFile("python3", data: Data("#!/bin/sh\nexit 0\n".utf8))
        _ = writeFile("a.py", data: Data("print('hello')\n".utf8))

        final class Counter: @unchecked Sendable {
            private let lock = NSLock()
            private var count = 0
            func bump() { lock.lock(); count += 1; lock.unlock() }
            var value: Int { lock.lock(); defer { lock.unlock() }; return count }
        }
        let counter = Counter()
        var env = ShellPlanEnvironment.live
        let baseRead = env.readFileBounded
        env.readFileBounded = { path, maxBytes in
            counter.bump()
            return baseRead(path, maxBytes)
        }
        let plan = ShellCommandPolicy.makePlan(
            command: "\(py) a.py", workdir: workdir, fullTrust: false,
            authorizationSnapshot: [], scope: .full, environment: env)
        XCTAssertNil(plan.blockedReason)
        XCTAssertEqual(plan.riskLevel, 4)
        XCTAssertTrue(plan.mandatory)
        XCTAssertEqual(plan.scripts.count, 1)
        XCTAssertEqual(plan.uninspectedScripts, 0)
        XCTAssertEqual(counter.value, 1, "脚本只应读取一次（扫描与 Flash 共用）")
        XCTAssertEqual(plan.explainRequest?.scripts, plan.scripts)
        XCTAssertEqual(plan.explainRequest?.command, "\(py) a.py")
    }
}
#endif
