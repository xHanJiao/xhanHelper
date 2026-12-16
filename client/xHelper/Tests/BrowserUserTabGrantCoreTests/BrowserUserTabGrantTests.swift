import XCTest
@testable import BrowserUserTabGrantCore

final class BrowserUserTabGrantTests: XCTestCase {
    func testKeyDependsOnConversationAndTab() {
        let a = BrowserUserTabGrant.key(conversationId: "conv-1", tabId: "tab-1", fallbackOwner: "main:conv-1")
        XCTAssertEqual(a, "conv-1#tab-1")
        XCTAssertEqual(
            BrowserUserTabGrant.key(conversationId: "conv-1", tabId: "tab-1", fallbackOwner: "subagent:other"),
            a)
        XCTAssertNotEqual(
            BrowserUserTabGrant.key(conversationId: "conv-1", tabId: "tab-2", fallbackOwner: "main:conv-1"),
            a)
        XCTAssertNotEqual(
            BrowserUserTabGrant.key(conversationId: "conv-2", tabId: "tab-1", fallbackOwner: "main:conv-2"),
            a)
    }

    func testParentConversationSharedAcrossSubagentOwners() {
        // 同一父对话下不同 task（worker 会话不同，fallbackOwner 不同）共用同一 key
        let task1 = BrowserUserTabGrant.key(conversationId: "parent-1", tabId: "tab-9",
                                            fallbackOwner: "subagent:worker-1")
        let task2 = BrowserUserTabGrant.key(conversationId: "parent-1", tabId: "tab-9",
                                            fallbackOwner: "subagent:worker-2")
        XCTAssertEqual(task1, "parent-1#tab-9")
        XCTAssertEqual(task1, task2)
    }

    func testFallbackOwnerWhenConversationMissing() {
        XCTAssertEqual(
            BrowserUserTabGrant.key(conversationId: nil, tabId: "tab-1", fallbackOwner: "subagent:w1"),
            "subagent:w1#tab-1")
        XCTAssertEqual(
            BrowserUserTabGrant.key(conversationId: "", tabId: "tab-1", fallbackOwner: "main:c1"),
            "main:c1#tab-1")
    }

    func testMissingFieldsReturnNil() {
        XCTAssertNil(BrowserUserTabGrant.key(conversationId: nil, tabId: nil, fallbackOwner: "owner"))
        XCTAssertNil(BrowserUserTabGrant.key(conversationId: "conv", tabId: "", fallbackOwner: "owner"))
        XCTAssertNil(BrowserUserTabGrant.key(conversationId: "", tabId: "tab", fallbackOwner: ""))
        XCTAssertNil(BrowserUserTabGrant.key(conversationId: nil, tabId: "tab", fallbackOwner: nil))
    }

    func testOldOwnerKeyDoesNotMatchNewKey() {
        var grants = Set<String>()
        grants.insert("subagent:w1") // 旧版按 owner 缓存
        let key = BrowserUserTabGrant.key(conversationId: "conv-1", tabId: "tab-1",
                                          fallbackOwner: "subagent:w1")
        XCTAssertNotEqual(key, "subagent:w1")
        XCTAssertFalse(grants.contains(key ?? ""))
    }
}
