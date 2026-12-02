import XCTest
@testable import FsCore

/// 完全信任下的目录授权 + 灾难目录守卫（全信任会放开目录授权，硬拦必须单独钉住）。
final class FullTrustAccessTests: XCTestCase {

    private var oldTrust: Any?
    private var oldPermanentDirs: [String] = []

    override func setUp() {
        super.setUp()
        oldTrust = UserDefaults.standard.object(forKey: ToolTrustFlags.defaultsKey)
        oldPermanentDirs = DirectoryAuthorizationManager.shared.permanentDirs
        UserDefaults.standard.removeObject(forKey: ToolTrustFlags.defaultsKey)
        DirectoryAuthorizationManager.shared.permanentDirs = []
    }

    override func tearDown() {
        if let oldTrust {
            UserDefaults.standard.set(oldTrust, forKey: ToolTrustFlags.defaultsKey)
        } else {
            UserDefaults.standard.removeObject(forKey: ToolTrustFlags.defaultsKey)
        }
        DirectoryAuthorizationManager.shared.permanentDirs = oldPermanentDirs
        super.tearDown()
    }

    func testFullTrustAuthorizesArbitraryPath() {
        UserDefaults.standard.set(true, forKey: ToolTrustFlags.defaultsKey)
        let path = NSTemporaryDirectory() + "full-trust-\(UUID().uuidString)/file.txt"
        XCTAssertTrue(DirectoryAuthorizationManager.shared.isAuthorized(path))
        XCTAssertTrue(DirectoryAuthorizationManager.shared.isReadAuthorized(path))
    }

    func testFullTrustOffStillBlocksArbitraryPath() {
        UserDefaults.standard.set(false, forKey: ToolTrustFlags.defaultsKey)
        let path = NSTemporaryDirectory() + "full-trust-\(UUID().uuidString)/file.txt"
        XCTAssertFalse(DirectoryAuthorizationManager.shared.isAuthorized(path))
    }

    func testAccessSummaryMentionsFullTrust() {
        UserDefaults.standard.set(true, forKey: ToolTrustFlags.defaultsKey)
        XCTAssertTrue(DirectoryAuthorizationManager.shared.accessSummary().contains("完全信任"))
    }
}

/// 灾难目录判定：用户目录只保护根/祖先，系统目录保护子树。
final class CatastrophicPathTests: XCTestCase {

    func testUserCatastrophicRootsProtectRootAndAncestorsButNotChildren() {
        let home = NSHomeDirectory()
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicUserPath(home))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicUserPath(home + "/Documents"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicUserPath(home + "/Documents/project"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicUserPath(home + "/xhanCodes/xhanHelper"))
    }

    func testSystemCatastrophicRootsProtectSubtrees() {
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicSystemPath("/System"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicSystemPath("/System/Library"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicSystemPath("/usr/local/bin"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicSystemPath("/tmp/foo"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicSystemPath("/Volumes/Disk/foo"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicSystemPath("/Users/me/xhanCodes"))
    }

    func testExactOnlyRoots() {
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicExactPath("/"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicExactPath("/tmp"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicExactPath("/private"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicExactPath("/Volumes"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicExactPath("/tmp/foo"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicTarget("/tmp"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicTarget("/System/Library"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicTarget("/tmp/foo"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicTarget("/Volumes/Disk/foo"))
        XCTAssertTrue(SensitiveFileBlocker.isCatastrophicVolumeRoot("/Volumes/Disk"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicVolumeRoot("/Volumes/Disk/foo"))
        XCTAssertFalse(SensitiveFileBlocker.isCatastrophicVolumeRoot("/Volumes"))
    }

    func testSensitiveHardBlocksStillWin() {
        let home = NSHomeDirectory()
        XCTAssertNotNil(SensitiveFileBlocker.check(home + "/.ssh/id_rsa"))
        XCTAssertNotNil(SensitiveFileBlocker.check(home + "/.env"))
        XCTAssertNotNil(SensitiveFileBlocker.check(home + "/.zshrc"))
    }

    func testFsWriteProtectedSystemTargets() {
        XCTAssertTrue(SensitiveFileBlocker.isProtectedWriteTarget("/usr/local/bin/rg"))
        XCTAssertTrue(SensitiveFileBlocker.isProtectedWriteTarget("/opt/homebrew/bin/jq"))
        XCTAssertTrue(SensitiveFileBlocker.isProtectedWriteTarget("/Library/LaunchDaemons/x.plist"))
        XCTAssertFalse(SensitiveFileBlocker.isProtectedWriteTarget("/tmp/xhan-full-trust-target"))
        XCTAssertFalse(SensitiveFileBlocker.isProtectedWriteTarget(NSHomeDirectory() + "/Documents/x.txt"))
    }
}

/// 全信任 + 目录授权放开后，shell 写/删命令的灾难目标守卫。
final class FullTrustShellGuardTests: XCTestCase {

    private var workdir = "/tmp"
    private var oldTrust: Any?
    private var oldPermanentDirs: [String] = []

    override func setUp() {
        super.setUp()
        let dir = NSTemporaryDirectory() + "full-trust-shell-\(UUID().uuidString)"
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        workdir = FsPath.resolve(dir)
        oldTrust = UserDefaults.standard.object(forKey: ToolTrustFlags.defaultsKey)
        oldPermanentDirs = DirectoryAuthorizationManager.shared.permanentDirs
        UserDefaults.standard.set(true, forKey: ToolTrustFlags.defaultsKey)
        DirectoryAuthorizationManager.shared.permanentDirs = []
    }

    override func tearDown() {
        try? FileManager.default.removeItem(atPath: workdir)
        if let oldTrust {
            UserDefaults.standard.set(oldTrust, forKey: ToolTrustFlags.defaultsKey)
        } else {
            UserDefaults.standard.removeObject(forKey: ToolTrustFlags.defaultsKey)
        }
        DirectoryAuthorizationManager.shared.permanentDirs = oldPermanentDirs
        super.tearDown()
    }

    private func blocked(_ argv: [String]) -> String? {
        ShellCommandParser.pathBlockedReason(argv: argv, workdir: workdir, forWrite: true)
    }

    private func risk(_ command: String, workdir: String? = nil) -> String {
        let e = ShellCommandParser.evaluate(command: command, workdir: workdir ?? self.workdir)
        switch e.risk {
        case .allow: return "allow"
        case .l4: return "l4"
        case .deny: return "deny"
        }
    }

    func testHomeAndUserRootsAreProtected() {
        let home = NSHomeDirectory()
        XCTAssertNotNil(blocked(["rm", "-rf", home]))
        XCTAssertNotNil(blocked(["rm", "-rf", home + "/Documents"]))
        XCTAssertNil(blocked(["rm", "-rf", home + "/Documents/project"]))
        XCTAssertNil(blocked(["rm", "-rf", home + "/xhanCodes/xhanHelper"]))
    }

    func testCopyingHomeIntoAnywhereIsBlocked() {
        XCTAssertNotNil(blocked(["cp", "-R", NSHomeDirectory(), "/tmp"]))
        XCTAssertNotNil(blocked(["cp", "-R", NSHomeDirectory(), "newhome"]))
        XCTAssertNotNil(blocked(["mv", NSHomeDirectory(), "newhome"]))
        XCTAssertNil(blocked(["cp", "file.txt", NSHomeDirectory() + "/Documents"]))
    }

    func testSystemRootsAreProtected() {
        XCTAssertNotNil(blocked(["rm", "-rf", "/System/Library"]))
        XCTAssertNotNil(blocked(["cp", "file.txt", "/etc/hosts"]))
        XCTAssertNotNil(blocked(["rm", "-rf", "/tmp"]))
        XCTAssertNil(blocked(["rm", "-rf", "/tmp/foo"]))
        // exact 类目录只保护根本身：往 /tmp、/var 里拷单文件是日常操作。
        XCTAssertNil(blocked(["cp", "file.txt", "/tmp"]))
        XCTAssertNil(blocked(["mv", "file.txt", "/tmp"]))
        XCTAssertNil(blocked(["cp", "file.txt", "/var"]))
        XCTAssertNil(blocked(["cp", "file.txt", "/Volumes/Disk/foo"]))
        XCTAssertNotNil(blocked(["rm", "-rf", "/Volumes"]))
        XCTAssertNotNil(blocked(["rm", "-rf", "/Volumes/Disk"]))
        XCTAssertNil(blocked(["rm", "-rf", "/Volumes/Disk/foo"]))
    }

    func testPermissionChangesOnUserRootsAreBlocked() {
        let home = NSHomeDirectory()
        XCTAssertNotNil(blocked(["chmod", "-R", "000", home + "/Documents"]))
        XCTAssertNil(blocked(["chmod", "755", home + "/Documents/project"]))
    }

    func testSensitiveWorkdirIsBlockedEvenUnderFullTrust() {
        let home = NSHomeDirectory()
        XCTAssertNotNil(ShellCommandParser.sensitiveWorkdirReason(home + "/.ssh"))
        XCTAssertNil(ShellCommandParser.sensitiveWorkdirReason(home + "/xhanCodes"))
        // 文件名启发式不应误杀正常目录（credentials-service / .git 都不是硬拦层）。
        XCTAssertNil(ShellCommandParser.sensitiveWorkdirReason(home + "/code/credentials-service"))
        XCTAssertNil(ShellCommandParser.sensitiveWorkdirReason(home + "/code/project/.git"))
    }

    func testGitWriteInCatastrophicWorkdirIsBlocked() {
        let home = NSHomeDirectory()
        XCTAssertEqual(risk("git clean -fdx", workdir: home + "/Documents"), "deny")
        XCTAssertEqual(risk("git status", workdir: home + "/Documents"), "allow")
        XCTAssertEqual(risk("git reset --hard", workdir: home + "/Documents"), "deny")
        XCTAssertEqual(risk("git status && mkdir x", workdir: home + "/Documents"), "l4")
        XCTAssertEqual(risk("git clean -fdx", workdir: workdir), "deny")
        XCTAssertEqual(risk("git clean -fd", workdir: workdir), "l4")
        XCTAssertEqual(risk("git reset --hard", workdir: workdir), "l4")
    }
}
