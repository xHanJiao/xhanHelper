import XCTest
@testable import PromptHistoryCore

final class PromptHistoryStoreTests: XCTestCase {
    private let suite = "PromptHistoryCoreTests"
    private var defaults: UserDefaults!

    override func setUp() {
        super.setUp()
        defaults = UserDefaults(suiteName: suite)
        defaults.removePersistentDomain(forName: suite)
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        super.tearDown()
    }

    func testRecordKeepsNewestFirstAndDedupes() {
        PromptHistoryStore.record("a", defaults: defaults)
        PromptHistoryStore.record("b", defaults: defaults)
        XCTAssertEqual(PromptHistoryStore.load(defaults: defaults), ["b", "a"])

        // 老条目重发：移到最前，不新增副本。
        PromptHistoryStore.record("a", defaults: defaults)
        XCTAssertEqual(PromptHistoryStore.load(defaults: defaults), ["a", "b"])

        // 连续重复：不重复入列。
        PromptHistoryStore.record("a", defaults: defaults)
        XCTAssertEqual(PromptHistoryStore.load(defaults: defaults), ["a", "b"])
    }

    func testBlankIsIgnored() {
        PromptHistoryStore.record("", defaults: defaults)
        PromptHistoryStore.record("   \n", defaults: defaults)
        XCTAssertTrue(PromptHistoryStore.load(defaults: defaults).isEmpty)
    }

    func testCapAtMaxEntries() {
        for i in 0..<(PromptHistoryStore.maxEntries + 5) {
            PromptHistoryStore.record("p\(i)", defaults: defaults)
        }
        let entries = PromptHistoryStore.load(defaults: defaults)
        XCTAssertEqual(entries.count, PromptHistoryStore.maxEntries)
        XCTAssertEqual(entries.first, "p54")
        XCTAssertEqual(entries.last, "p5")
    }

    func testPersistsAcrossLoads() {
        PromptHistoryStore.record("保留", defaults: defaults)
        XCTAssertEqual(PromptHistoryStore.load(defaults: defaults), ["保留"])
    }
}

final class PromptHistoryNavigatorTests: XCTestCase {
    private var navigator = PromptHistoryNavigator()
    private let history = ["最新", "上一条", "最早"]

    override func setUp() {
        super.setUp()
        navigator = PromptHistoryNavigator()
    }

    func testDoesNotTakeOverWithTextUnlessCaretAtStart() {
        XCTAssertNil(navigator.begin(draft: "正在写的字", atDocumentStart: false) { self.history })
        XCTAssertFalse(navigator.isBrowsing)

        XCTAssertEqual(
            navigator.begin(draft: "正在写的字", atDocumentStart: true) { self.history },
            "最新"
        )
        XCTAssertTrue(navigator.isBrowsing)
    }

    func testWalkOlderThenBackToDraft() {
        XCTAssertEqual(navigator.begin(draft: "", atDocumentStart: false) { self.history }, "最新")
        XCTAssertEqual(navigator.older(), "上一条")
        XCTAssertEqual(navigator.older(), "最早")
        // 到头：不再变，但仍处于浏览态，按键应继续被吞掉。
        XCTAssertNil(navigator.older())
        XCTAssertTrue(navigator.isBrowsing)

        XCTAssertEqual(navigator.newer(), "上一条")
        XCTAssertEqual(navigator.newer(), "最新")
        XCTAssertEqual(navigator.newer(), "")
        XCTAssertFalse(navigator.isBrowsing)
    }

    func testRestoresNonEmptyDraftWhenCaretAtStart() {
        XCTAssertEqual(
            navigator.begin(draft: "我的草稿", atDocumentStart: true) { self.history },
            "最新"
        )
        XCTAssertEqual(navigator.newer(), "我的草稿")
        XCTAssertFalse(navigator.isBrowsing)
    }

    func testWhitespaceDraftCountsAsEmpty() {
        XCTAssertEqual(
            navigator.begin(draft: "  \n", atDocumentStart: false) { self.history },
            "最新"
        )
    }

    func testEmptyHistoryIsNotHandled() {
        XCTAssertNil(navigator.begin(draft: "", atDocumentStart: true) { [] })
        XCTAssertFalse(navigator.isBrowsing)
    }

    func testNewerWithoutBrowsingIsNotHandled() {
        XCTAssertNil(navigator.newer())
        XCTAssertNil(navigator.older())
    }

    func testResetClearsBrowsingState() {
        XCTAssertEqual(navigator.begin(draft: "草稿", atDocumentStart: true) { self.history }, "最新")
        navigator.reset()
        XCTAssertFalse(navigator.isBrowsing)
        XCTAssertNil(navigator.newer())
        XCTAssertNil(navigator.older())
    }
}
