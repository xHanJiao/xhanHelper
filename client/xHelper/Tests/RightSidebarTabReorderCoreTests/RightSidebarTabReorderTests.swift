import CoreGraphics
import XCTest
@testable import RightSidebarTabReorderCore

final class RightSidebarTabReorderTests: XCTestCase {
    private let ids = ["a", "b", "c"]
    private let frames: [String: CGRect] = [
        "a": CGRect(x: 0, y: 0, width: 100, height: 26),
        "b": CGRect(x: 106, y: 0, width: 100, height: 26),
        "c": CGRect(x: 212, y: 0, width: 100, height: 26),
    ]

    func testSlotAtXUsesMidpoints() {
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: -5, orderedIDs: ids, frames: frames), 0)
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: 49, orderedIDs: ids, frames: frames), 0)
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: 50, orderedIDs: ids, frames: frames), 1)
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: 156, orderedIDs: ids, frames: frames), 2)
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: 900, orderedIDs: ids, frames: frames), 3)
    }

    func testSlotSkipsMissingFramesAndEmptyStrip() {
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: 900, orderedIDs: ["b"], frames: frames), 1)
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: 900, orderedIDs: [], frames: frames), 0)
        XCTAssertEqual(RightSidebarTabReorder.slot(atX: 900, orderedIDs: ["x"], frames: frames), 0)
    }

    func testInsertionIndexAfterRemoving() {
        // 3 项、拖走下标 1 → 剩 2 项；原插槽 0/1/2/3 分别落到 0/1/1/2
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 0, removingIndex: 1, remainingCount: 2), 0)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 1, removingIndex: 1, remainingCount: 2), 1)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 2, removingIndex: 1, remainingCount: 2), 1)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 3, removingIndex: 1, remainingCount: 2), 2)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 0, removingIndex: 0, remainingCount: 2), 0)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 3, removingIndex: 0, remainingCount: 2), 2)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 0, removingIndex: 2, remainingCount: 2), 0)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: 9, removingIndex: 0, remainingCount: 2), 2)
        XCTAssertEqual(RightSidebarTabReorder.insertionIndex(rawSlot: -3, removingIndex: 0, remainingCount: 2), 0)
    }
}
