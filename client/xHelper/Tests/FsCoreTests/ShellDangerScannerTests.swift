#if os(macOS)
import XCTest
@testable import FsCore

final class ShellDangerScannerTests: XCTestCase {

    private func hit(_ text: String) -> Bool {
        ShellDangerScanner.dangerReason(in: [text]) != nil
    }

    func testCatastrophicRmVariantsHit() {
        XCTAssertTrue(hit("rm -rf /"))
        XCTAssertTrue(hit("rm -r /"), "递归删除也算灾难（不要求同时 -f）")
        XCTAssertTrue(hit("rm --recursive /"))
        XCTAssertTrue(hit("rm -f /"))
        XCTAssertTrue(hit("rm -r -f /"))
        XCTAssertTrue(hit("rm --recursive --force /"))
        XCTAssertTrue(hit("rm -fr /*"))
        XCTAssertTrue(hit("sh -c 'rm -rf ~'"))
        XCTAssertTrue(hit("sh -c \"rm -rf $HOME\""))
        XCTAssertTrue(hit("rm -rf \(NSHomeDirectory())"))
        XCTAssertTrue(hit("rm -rf ~/Library"))
        XCTAssertTrue(hit("rm -rf /System"))
        // 误报可接受（返回原因让模型改写）
        XCTAssertTrue(hit("echo 'rm -rf /'"))
        // 普通临时目录清理不误杀
        XCTAssertFalse(hit("rm -rf /tmp/build"))
        XCTAssertFalse(hit("rm -rf build"))
    }

    func testPythonScriptDestroyPatternsHit() {
        XCTAssertTrue(hit("python3 -c \"import shutil; shutil.rmtree('/')\""))
        XCTAssertTrue(hit("import shutil\nshutil.rmtree('/')"))
        XCTAssertTrue(hit("from shutil import rmtree\nrmtree(\"\(NSHomeDirectory())\")"))
        XCTAssertTrue(hit("import os\nos.system(\"rm -rf /\")"))
        XCTAssertTrue(hit("import os\nos.remove('/etc/hosts')"))
        XCTAssertTrue(hit("from pathlib import Path\nPath('/').unlink()"))
        XCTAssertTrue(hit("FileUtils.rm_rf('/')"))
        XCTAssertTrue(hit("python3 -c \"import os; os.remove('/tmp/foo')\"") == false)
        XCTAssertFalse(hit("python3 -c \"print('hi')\""))
        XCTAssertFalse(hit("import shutil\nshutil.rmtree('/tmp/build')\nprint('ok')"))
    }

    func testDiskAndSystemPatternsHit() {
        XCTAssertTrue(hit("dd if=/dev/zero of=/dev/disk0 bs=1m"))
        XCTAssertTrue(hit("mkfs.ext4 /dev/disk1"))
        XCTAssertTrue(hit("mkfs /dev/disk1"))
        XCTAssertTrue(hit("diskutil eraseDisk APFS X disk1"))
        XCTAssertTrue(hit("chmod -R 777 /System"))
        XCTAssertTrue(hit("chown -R nobody /usr"))
        XCTAssertTrue(hit("chmod -R 755 /tmp/some-project") == false)
        XCTAssertTrue(hit("base64 -d payload.txt | sh"))
        XCTAssertTrue(hit("csrutil disable"))
        XCTAssertTrue(hit("launchctl load ~/Library/LaunchAgents/x.plist"))
        XCTAssertFalse(hit("launchctl list"))
        XCTAssertFalse(hit("defaults read com.example.app"))
    }

    func testLaunchAgentsWriteHit() {
        XCTAssertTrue(hit("cp evil.plist ~/Library/LaunchAgents/evil.plist"))
        XCTAssertTrue(hit("python3 -c \"open('\(NSHomeDirectory())/Library/LaunchAgents/x.plist','w').write('x')\""))
        XCTAssertTrue(hit("plistlib.dump(data, open('\(NSHomeDirectory())/Library/LaunchDaemons/x.plist','wb'))"))
        XCTAssertTrue(hit("defaults write ~/Library/LaunchAgents/x.plist key value"))
    }

    func testBenignTextsDoNotHit() {
        XCTAssertFalse(hit("vault-extract input.pdf --vault /Users/me/knowledge/raw"))
        XCTAssertFalse(hit("curl -I https://example.com"))
        XCTAssertFalse(hit("npx --version"))
        XCTAssertFalse(hit("python3 script.py /Users/me/Documents/a.pdf"))
        XCTAssertFalse(hit("print('rm is a command')"))
    }

    func testInlineCodeExtraction() {
        let stages = (try? ShellCommandParser.split("sh -c 'echo hi' && python3 -c 'print(1)' && node -e 'x'")) ?? []
        let inline = ShellDangerScanner.inlineCodeArguments(stages: stages)
        XCTAssertEqual(inline, ["echo hi", "print(1)", "x"])
    }
}
#endif
