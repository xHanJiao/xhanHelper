#if os(macOS)
import XCTest
@testable import FsCore

final class ShellToolSchemaCoreTests: XCTestCase {

    private func entry(name: String, path: String, usage: String = "") -> CommandAuthorizationEntry {
        CommandAuthorizationEntry(name: name, path: path, usage: usage,
                                  sha256: String(repeating: "a", count: 64), createdAt: "t")
    }

    func testEmptyAuthorizationsStableAndNoAuthorizedSection() {
        let a = ShellToolSchemaCore.runDescription(authorizations: [], fullTrust: false, directoryBlock: "DIR")
        let b = ShellToolSchemaCore.runDescription(authorizations: [], fullTrust: false, directoryBlock: "DIR")
        XCTAssertEqual(a, b)
        XCTAssertFalse(a.contains("已授权免确认命令"))
        XCTAssertTrue(a.contains("python3、node、npx、uv、curl、sh、wget、osascript"))
        XCTAssertTrue(a.contains("每次执行都会由用户确认"))
        XCTAssertFalse(a.contains("commands.json"))
        XCTAssertFalse(a.contains("Application Support"))
        XCTAssertFalse(a.contains("/shell/"))
        XCTAssertTrue(a.contains("DIR"))
    }

    func testAuthorizedListSortedByPathAndChangesWithEntries() {
        let entries = [
            entry(name: "second", path: "/opt/b/tool", usage: "B tool"),
            entry(name: "first", path: "/opt/a/tool", usage: "A tool"),
        ]
        let block = ShellToolSchemaCore.authorizedListBlock(entries)
        let firstRange = block.range(of: "/opt/a/tool")
        let secondRange = block.range(of: "/opt/b/tool")
        XCTAssertNotNil(firstRange)
        XCTAssertNotNil(secondRange)
        XCTAssertLessThan(firstRange!.lowerBound, secondRange!.lowerBound, "按 path 升序")

        let withBoth = ShellToolSchemaCore.runDescription(authorizations: entries, fullTrust: false, directoryBlock: "DIR")
        let withOne = ShellToolSchemaCore.runDescription(authorizations: [entries[1]], fullTrust: false, directoryBlock: "DIR")
        let withNone = ShellToolSchemaCore.runDescription(authorizations: [], fullTrust: false, directoryBlock: "DIR")
        XCTAssertNotEqual(withBoth, withOne)
        XCTAssertNotEqual(withOne, withNone)
        XCTAssertTrue(withBoth.contains("- first (`/opt/a/tool`)：A tool"))
    }

    func testUsageEscapingAndFullTrustMode() {
        let e = entry(name: "bad<name>", path: "/opt/tool&x", usage: "run <a> & \"b\" 'c'")
        let block = ShellToolSchemaCore.authorizedListBlock([e])
        XCTAssertTrue(block.contains("- bad&lt;name&gt; (`/opt/tool&amp;x`)：run &lt;a&gt; &amp; &quot;b&quot; &#39;c&#39;"))
        XCTAssertFalse(block.contains("<name>"))

        // 手工改配置/旧条目带来的控制字符/ANSI/换行不能进 schema 描述
        let dirty = entry(name: "bad\u{1B}[31m\nname", path: "/opt/a\u{1B}[0m", usage: "line1\nline2\u{1B}[32m\u{07}")
        let dirtyBlock = ShellToolSchemaCore.authorizedListBlock([dirty])
        XCTAssertFalse(dirtyBlock.contains("\u{1B}"))
        XCTAssertFalse(dirtyBlock.contains("\u{07}"))
        XCTAssertFalse(dirtyBlock.contains("\nname"))
        XCTAssertFalse(dirtyBlock.contains("line2\n"))
        XCTAssertTrue(dirtyBlock.contains("bad name"))
        XCTAssertTrue(dirtyBlock.contains("line1 line2"))

        let trusted = ShellToolSchemaCore.runDescription(authorizations: [], fullTrust: true, directoryBlock: "DIR")
        XCTAssertTrue(trusted.contains("完全信任已开启"))
        let normal = ShellToolSchemaCore.runDescription(authorizations: [], fullTrust: false, directoryBlock: "DIR")
        XCTAssertTrue(normal.contains("必须在可访问目录内"))
    }
}
#endif
