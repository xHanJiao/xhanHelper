import XCTest
@testable import InAppNoticeCore

@MainActor
final class InAppNoticeCenterTests: XCTestCase {
    private func notice(_ id: String) -> InAppNotice {
        InAppNotice(id: id, title: id, body: "body", onOpen: {})
    }

    func testExpandPausesDismissAndAutoCollapsesThenDismisses() async throws {
        let center = InAppNoticeCenter(dismissDelay: 0.25, collapseDelay: 0.06)
        center.enqueue([notice("a"), notice("b"), notice("c")])
        XCTAssertEqual(center.notices.map(\.id), ["a", "b", "c"])
        XCTAssertFalse(center.isExpanded)

        center.expand()
        XCTAssertTrue(center.isExpanded)
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertFalse(center.isExpanded, "展开后到点应自动收回叠卡")
        XCTAssertEqual(center.notices.count, 3, "展开态暂停 15s 自动消失")

        try await Task.sleep(for: .milliseconds(300))
        XCTAssertTrue(center.notices.isEmpty, "收回后重新倒计时到点应自动消失")
    }

    func testRemovalWhileExpandedReschedulesCollapseAndCollapsesAtOneLeft() async throws {
        let center = InAppNoticeCenter(dismissDelay: 5, collapseDelay: 0.2)
        center.enqueue([notice("a"), notice("b"), notice("c")])
        center.expand()
        try await Task.sleep(for: .milliseconds(120))
        center.dismiss(id: "a")
        try await Task.sleep(for: .milliseconds(120))
        XCTAssertTrue(center.isExpanded, "展开态删除一张后应重排 8s 收回计时")
        XCTAssertEqual(center.notices.map(\.id), ["b", "c"])

        center.dismiss(id: "b")
        XCTAssertFalse(center.isExpanded, "只剩 1 张时直接回到单卡态")
        XCTAssertEqual(center.notices.map(\.id), ["c"])
        center.reset()
        XCTAssertTrue(center.notices.isEmpty)
    }

    func testManualDismissFiresCallbackButAutoResetAndRemoveDoNot() async throws {
        var dismissed: [String] = []
        let center = InAppNoticeCenter(dismissDelay: 0.15, collapseDelay: 5)
        center.enqueue([
            InAppNotice(id: "a", title: "a", body: "body", onOpen: {}, onManualDismiss: { dismissed.append("a") }),
            InAppNotice(id: "b", title: "b", body: "body", onOpen: {}, onManualDismiss: { dismissed.append("b") }),
        ])
        center.dismiss(id: "a")
        XCTAssertEqual(dismissed, ["a"], "点 X 应触发手动 dismiss 回调")

        center.remove(ids: ["b"])
        XCTAssertEqual(dismissed, ["a"], "remove（已打开/失效）不应算手动 dismiss")

        center.enqueue([InAppNotice(id: "c", title: "c", body: "body", onOpen: {}, onManualDismiss: { dismissed.append("c") })])
        try await Task.sleep(for: .milliseconds(250))
        XCTAssertTrue(center.notices.isEmpty, "到点自动收起")
        XCTAssertEqual(dismissed, ["a"], "自动收起不应算手动 dismiss")

        center.enqueue([InAppNotice(id: "d", title: "d", body: "body", onOpen: {}, onManualDismiss: { dismissed.append("d") })])
        center.reset()
        XCTAssertEqual(dismissed, ["a"], "reset 不应触发手动 dismiss")
    }

    func testScrollBoundsClamp() {
        XCTAssertEqual(InAppNoticeScroll.maxOffset(contentHeight: 400, viewportHeight: 560), 0)
        XCTAssertEqual(InAppNoticeScroll.maxOffset(contentHeight: 900, viewportHeight: 560), 340)
        XCTAssertEqual(InAppNoticeScroll.clamp(-20, contentHeight: 900, viewportHeight: 560), 0)
        XCTAssertEqual(InAppNoticeScroll.clamp(120, contentHeight: 900, viewportHeight: 560), 120)
        XCTAssertEqual(InAppNoticeScroll.clamp(999, contentHeight: 900, viewportHeight: 560), 340)
        XCTAssertEqual(InAppNoticeScroll.clamp(50, contentHeight: 400, viewportHeight: 560), 0, "内容未超出视口时应回到顶部")
    }

    func testEnqueueDedupeAndSingleNeverExpands() {
        let center = InAppNoticeCenter(dismissDelay: 5, collapseDelay: 5)
        center.enqueue([notice("a"), notice("a"), notice(""), notice("b")])
        XCTAssertEqual(center.notices.map(\.id), ["a", "b"])
        center.remove(ids: ["b"])
        center.expand()
        XCTAssertFalse(center.isExpanded, "只剩一条没有可展开内容")
        center.reset()
    }
}
