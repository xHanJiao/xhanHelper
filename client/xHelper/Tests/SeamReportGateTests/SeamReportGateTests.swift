import XCTest
@testable import SeamReportGate

/// 中缝坐标上报：只有最新上报允许落地，先排队但已被新上报取代的过渡值必须丢弃（docs/bugs/104）。
final class SeamReportGateTests: XCTestCase {

    /// PiP 退出竞态：过渡坐标 400 先排队，最终坐标 867 后到且与已发布旧值相同。
    /// 400 落地时已不是最新 → 必须丢弃，不能把手柄从正确的 867 拉到过渡位。
    func testStaleTransitionalReportDoesNotOverwriteFinal() {
        var gate = SeamReportGate()
        gate.record(id: "right", x: 400)
        gate.record(id: "right", x: 867)
        XCTAssertFalse(gate.shouldPublish(id: "right", x: 400, published: 867))
        XCTAssertFalse(gate.shouldPublish(id: "right", x: 867, published: 867))
    }

    /// 顺序上报：每次最新值都能落地；被后来的值取代后不再落地。
    func testOnlyLatestReportPublishes() {
        var gate = SeamReportGate()
        gate.record(id: "right", x: 400)
        XCTAssertTrue(gate.shouldPublish(id: "right", x: 400, published: nil))
        gate.record(id: "right", x: 867)
        XCTAssertFalse(gate.shouldPublish(id: "right", x: 400, published: 400))
        XCTAssertTrue(gate.shouldPublish(id: "right", x: 867, published: 400))
    }

    /// 亚像素抖动不重复发布；不同 id 互不干扰。
    func testNoRepublishForSubpixelJitterAndIsolatedIDs() {
        var gate = SeamReportGate()
        gate.record(id: "right", x: 867)
        gate.record(id: "split", x: 200)
        // 不同 id 各自记录最新值：right 的 867 可发，split 的旧 867 被丢弃
        XCTAssertTrue(gate.shouldPublish(id: "right", x: 867, published: nil))
        XCTAssertFalse(gate.shouldPublish(id: "split", x: 867, published: nil))
        // 亚像素抖动：最新值与已发布位置差 ≤0.5，不重复发布
        gate.record(id: "right", x: 867.3)
        XCTAssertFalse(gate.shouldPublish(id: "right", x: 867.3, published: 867))
        XCTAssertTrue(gate.shouldPublish(id: "split", x: 200, published: nil))
    }
}
