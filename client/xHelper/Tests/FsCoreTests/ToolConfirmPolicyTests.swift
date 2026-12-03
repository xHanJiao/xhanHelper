import XCTest
@testable import FsCore

/// 等级表的**赋值** —— 改一个数字就能悄悄放宽安全姿态，所以逐个钉住关键项。
/// （映射本身见下面的 `ToolConfirmPolicyTests`。）
final class ToolRiskLevelsTests: XCTestCase {

    /// download 是 review 后特意提到 L4 的：写盘，必须红色必弹。
    /// （`cgclick` / `drag` 已于 2026-11-13 删除——用户从未用过，CEF 上也不可用。）
    func testBrowserDownloadIsL4() {
        XCTAssertEqual(ToolRiskLevels.level(for: "browser__agent_browser_download"), 4)
    }

    /// 日历读是 L2 免确认；建/改/删是 L4 必弹（会同步到手机、删改难回滚）。
    func testCalendarWritesAreL4AndReadsSkip() {
        for tool in ["calendar__create_event", "calendar__update_event", "calendar__delete_event"] {
            XCTAssertEqual(ToolRiskLevels.level(for: tool), 4)
            XCTAssertEqual(
                ToolConfirmPolicy.requirement(level: ToolRiskLevels.level(for: tool), isFileSystemTool: false),
                .hardened)
        }
        for tool in ["calendar__list_events", "calendar__search_events"] {
            XCTAssertEqual(ToolRiskLevels.level(for: tool), 2)
            XCTAssertEqual(
                ToolConfirmPolicy.requirement(level: ToolRiskLevels.level(for: tool), isFileSystemTool: false),
                .none)
        }
    }

    /// 打开网址仍是 L3（免确认）：导航本身不写盘、不注入事件，属已记决策。
    func testBrowserOpenStaysL3() {
        XCTAssertEqual(ToolRiskLevels.level(for: "browser__agent_browser_open"), 3)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(
                level: ToolRiskLevels.level(for: "browser__agent_browser_open"), isFileSystemTool: false),
            .none)
    }

    /// fs 写是 3，但「fs + 3」= 必确认（见 ToolConfirmPolicy 的 fs 特例）。
    func testFileSystemWritesAreL3AndConfirm() {
        for tool in ["fs__write", "fs__edit"] {
            XCTAssertEqual(ToolRiskLevels.level(for: tool), 3)
            XCTAssertEqual(
                ToolConfirmPolicy.requirement(level: ToolRiskLevels.level(for: tool), isFileSystemTool: true),
                .confirm)
        }
    }

    /// 未登记 = 默认 L2 免确认（第三方 MCP 工具走这条）。
    func testUnregisteredDefaultsToL2AndSkips() {
        XCTAssertEqual(ToolRiskLevels.level(for: "mcp__whatever"), ToolRiskLevels.defaultLevel)
        XCTAssertEqual(ToolRiskLevels.level(for: "mcp__whatever"), 2)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(
                level: ToolRiskLevels.level(for: "mcp__whatever"), isFileSystemTool: false),
            .none)
    }

    /// 表内每条都必须落在 1...4：写成 5 会让所有走 `>= 4` 的判断静默变形。
    func testAllEntriesWithinKnownRange() {
        for (tool, level) in ToolRiskLevels.byTool {
            XCTAssertTrue((1...4).contains(level), "\(tool) 的等级 \(level) 越界")
        }
    }
}

/// 确认闸门的等级映射 —— 这几条就是「AI 能不能不问就动手」的全部规则。
/// 改等级表（`ToolRiskLevels.byTool`）或本映射前，先让这里给出新预期。
final class ToolConfirmPolicyTests: XCTestCase {

    func testL2DoesNotConfirm() {
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: 2, isFileSystemTool: false), .none)
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: 2, isFileSystemTool: true), .none)
    }

    /// 非 fs 的 L3（打开网址、browser 常规交互）免确认 —— 曾经的「信任档」语义，现为唯一行为。
    func testNonFileSystemL3DoesNotConfirm() {
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: 3, isFileSystemTool: false), .none)
    }

    /// fs 的 3 专指「写文件 / 读未授权路径」，必须确认（后者兼作临时授权入口）。
    func testFileSystemL3Confirms() {
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: 3, isFileSystemTool: true), .confirm)
    }

    /// L4 一律红色必弹：shell 写/执行、browser 写盘与注入系统事件。
    func testL4IsHardened() {
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: 4, isFileSystemTool: false), .hardened)
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: 4, isFileSystemTool: true), .hardened)
    }

    /// 越界等级（L5+）也必须确认，不能因为没登记就静默放行。
    func testUnknownHigherLevelStaysHardened() {
        XCTAssertEqual(ToolConfirmPolicy.requirement(level: 5, isFileSystemTool: false), .hardened)
    }

    // MARK: 完全信任（全局开关）

    /// 全信任跳过静态等级：fs 写（L3）与 L4（shell 写/执行、browser 写盘/注入事件）都不再确认。
    func testFullTrustSkipsStaticConfirmations() {
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 3, isFileSystemTool: true, fullTrust: true), .none)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 4, isFileSystemTool: false, fullTrust: true), .none)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 5, isFileSystemTool: true, fullTrust: true), .none)
    }

    /// 完全信任优先于 forcedL3：敏感上下文/用户标签也不再确认。
    func testFullTrustSkipsForcedL3Too() {
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 3, isFileSystemTool: false, forcedL3: true, fullTrust: true),
            .none)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 4, isFileSystemTool: false, forcedL3: true, fullTrust: true),
            .none)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 3, isFileSystemTool: true, forcedL3: true, fullTrust: true),
            .none)
    }

    /// 没有完全信任时，forcedL3 仍按原规则必弹。
    func testForcedL3StillConfirmsWithoutFullTrust() {
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 3, isFileSystemTool: false, forcedL3: true),
            .confirm)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(level: 4, isFileSystemTool: false, forcedL3: true),
            .hardened)
    }

    // MARK: tainted / 用户标签写的强制确认

    /// mandatory 必须压过 fullTrust：这是「全信任下浏览器用户标签写仍确认」与
    /// 「tainted 后高风险 sink 仍确认」共用的闸门。
    func testMandatoryOverridesFullTrust() {
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(
                level: 2, isFileSystemTool: false, fullTrust: true, mandatory: true),
            .confirm)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(
                level: 3, isFileSystemTool: true, forcedL3: true, fullTrust: true, mandatory: true),
            .confirm)
        XCTAssertEqual(
            ToolConfirmPolicy.requirement(
                level: 4, isFileSystemTool: false, fullTrust: true, mandatory: true),
            .hardened)
    }

    /// tainted 的 sink 分类：浏览器写/交互、fs 写、L4（shell 写/下载/日历/第三方高危）。
    /// open 只在跨域时算；scroll/read 与只读 shell 不算。
    func testTaintSinkClassification() {
        let browserWrites = [
            "agent_browser_click", "agent_browser_click_text",
            "agent_browser_fill", "agent_browser_type",
            "agent_browser_press", "agent_browser_select",
            "agent_browser_check", "agent_browser_uncheck",
            "agent_browser_go_back", "agent_browser_go_forward",
        ]
        for fn in browserWrites {
            XCTAssertTrue(
                ToolRiskLevels.isTaintSink(flatName: "browser__\(fn)", level: 2),
                "\(fn) 应算 tainted sink")
        }

        XCTAssertTrue(ToolRiskLevels.isTaintSink(flatName: "browser__agent_browser_download", level: 4))
        XCTAssertTrue(ToolRiskLevels.isTaintSink(
            flatName: "browser__agent_browser_open", level: 3, crossHostNavigation: true))
        XCTAssertFalse(ToolRiskLevels.isTaintSink(
            flatName: "browser__agent_browser_open", level: 3, crossHostNavigation: false))
        XCTAssertFalse(ToolRiskLevels.isTaintSink(flatName: "browser__agent_browser_scroll", level: 3))
        XCTAssertFalse(ToolRiskLevels.isTaintSink(flatName: "browser__agent_browser_read", level: 1))

        XCTAssertTrue(ToolRiskLevels.isTaintSink(flatName: "fs__write", level: 3))
        XCTAssertTrue(ToolRiskLevels.isTaintSink(flatName: "fs__edit", level: 3))
        XCTAssertFalse(ToolRiskLevels.isTaintSink(flatName: "fs__read", level: 2))

        XCTAssertTrue(ToolRiskLevels.isTaintSink(flatName: "shell__run", level: 4))
        XCTAssertFalse(ToolRiskLevels.isTaintSink(flatName: "shell__run", level: 2))
        XCTAssertTrue(ToolRiskLevels.isTaintSink(flatName: "calendar__create_event", level: 4))
        XCTAssertTrue(ToolRiskLevels.isTaintSink(flatName: "mcp__whatever", level: 4))
        XCTAssertFalse(ToolRiskLevels.isTaintSink(flatName: "mcp__whatever", level: 2))
    }
}

/// tainted sink 的「每轮确认一次」：同 turn 允许后不再弹，新用户消息（新 turn）重新弹。
final class TaintConfirmationStoreTests: XCTestCase {

    func testSameTurnConfirmsOnce() {
        var store = TaintConfirmationStore()
        XCTAssertTrue(store.needsConfirm(turnID: "turn-1"))
        store.markConfirmed(turnID: "turn-1")
        XCTAssertFalse(store.needsConfirm(turnID: "turn-1"))
    }

    func testNewTurnConfirmsAgain() {
        var store = TaintConfirmationStore()
        store.markConfirmed(turnID: "turn-1")
        XCTAssertTrue(store.needsConfirm(turnID: "turn-2"))
    }

    /// 缺 turn 上下文时退回逐次确认，不能被当成「已确认」放行。
    func testMissingTurnAlwaysConfirms() {
        var store = TaintConfirmationStore()
        XCTAssertTrue(store.needsConfirm(turnID: nil))
        XCTAssertTrue(store.needsConfirm(turnID: ""))
        store.markConfirmed(turnID: nil)
        XCTAssertTrue(store.needsConfirm(turnID: nil))
    }
}
