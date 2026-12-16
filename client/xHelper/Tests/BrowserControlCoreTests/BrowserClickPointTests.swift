import XCTest
@testable import BrowserControlCore

final class BrowserClickPointTests: XCTestCase {
    private let viewport = BrowserViewport(width: 1000, height: 800)

    func testCenterAndOffset() throws {
        let rect = BrowserRect(x: 100, y: 200, width: 40, height: 20)
        XCTAssertEqual(try BrowserClickPointCalculator.point(
            in: rect, viewport: viewport, offsetX: 0, offsetY: 0),
                       BrowserPoint(x: 120, y: 210))
        XCTAssertEqual(try BrowserClickPointCalculator.point(
            in: rect, viewport: viewport, offsetX: 0.2, offsetY: -0.2),
                       BrowserPoint(x: 128, y: 206))
    }

    func testFrameOffsetIsPartOfRect() throws {
        // iframe 内的元素：定位脚本已把 iframe 的 left/top 累加到 rect
        let rect = BrowserRect(x: 400, y: 390, width: 80, height: 40)
        XCTAssertEqual(try BrowserClickPointCalculator.point(
            in: rect, viewport: viewport, offsetX: 0, offsetY: 0),
                       BrowserPoint(x: 440, y: 410))
    }

    func testZeroSizedAndOutsideViewportThrow() {
        XCTAssertThrowsError(try BrowserClickPointCalculator.point(
            in: BrowserRect(x: 0, y: 0, width: 0.5, height: 20),
            viewport: viewport, offsetX: 0, offsetY: 0)) { error in
            XCTAssertEqual(error as? BrowserControlError, .zeroSizedElement)
        }
        XCTAssertThrowsError(try BrowserClickPointCalculator.point(
            in: BrowserRect(x: 990, y: 10, width: 40, height: 20),
            viewport: viewport, offsetX: 0, offsetY: 0)) { error in
            XCTAssertEqual(error as? BrowserControlError,
                           .pointOutsideViewport(x: 1010, y: 20))
        }
    }
}
