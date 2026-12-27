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
