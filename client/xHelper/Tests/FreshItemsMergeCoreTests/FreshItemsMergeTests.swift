import XCTest
@testable import FreshItemsMergeCore

final class FreshItemsMergeTests: XCTestCase {
    private struct Row: Identifiable, Equatable {
        let id: String
    }

    private func ids(_ rows: [Row]) -> [String] { rows.map(\.id) }

    func testUnseenKeepsIncomingOrderAndDropsExisting() {
        let incoming = [Row(id: "c"), Row(id: "b"), Row(id: "a")]
        let existing = [Row(id: "a"), Row(id: "z")]
        XCTAssertEqual(ids(FreshItemsMerge.unseen(incoming, existing: existing)), ["c", "b"])
    }

    func testUnseenDedupesRepeatedIncoming() {
        let incoming = [Row(id: "c"), Row(id: "c"), Row(id: "d"), Row(id: "c")]
        XCTAssertEqual(ids(FreshItemsMerge.unseen(incoming, existing: [])), ["c", "d"])
    }

    func testMergedPrependsNewAndKeepsExistingOrder() {
        let fresh = [Row(id: "n1"), Row(id: "n2")]
        let existing = [Row(id: "a"), Row(id: "b")]
        XCTAssertEqual(ids(FreshItemsMerge.merged(new: fresh, into: existing)), ["n1", "n2", "a", "b"])
    }

    func testMergedDropsNewThatAlreadyExists() {
        let fresh = [Row(id: "b"), Row(id: "n1")]
        let existing = [Row(id: "a"), Row(id: "b")]
        XCTAssertEqual(ids(FreshItemsMerge.merged(new: fresh, into: existing)), ["n1", "a", "b"])
    }

    func testMergedDedupesRepeatedNew() {
        let fresh = [Row(id: "n1"), Row(id: "n1")]
        XCTAssertEqual(ids(FreshItemsMerge.merged(new: fresh, into: [Row(id: "a")])), ["n1", "a"])
    }

    func testEmptyInputs() {
        XCTAssertEqual(ids(FreshItemsMerge.unseen([], existing: [Row(id: "a")])), [])
        XCTAssertEqual(ids(FreshItemsMerge.unseen([Row(id: "a")], existing: [])), ["a"])
        XCTAssertEqual(ids(FreshItemsMerge.merged(new: [], into: [Row(id: "a")])), ["a"])
        XCTAssertEqual(ids(FreshItemsMerge.merged(new: [Row(id: "a")], into: [])), ["a"])
    }

    func testRewindAfterDeletion() {
        XCTAssertEqual(FreshItemsMerge.rewind(offset: 50, deletedCount: 2), 48)
        XCTAssertEqual(FreshItemsMerge.rewind(offset: 1, deletedCount: 3), 0)
        XCTAssertEqual(FreshItemsMerge.rewind(offset: 50, deletedCount: 0), 50)
        XCTAssertEqual(FreshItemsMerge.rewind(offset: 50, deletedCount: -1), 50)
    }
}
