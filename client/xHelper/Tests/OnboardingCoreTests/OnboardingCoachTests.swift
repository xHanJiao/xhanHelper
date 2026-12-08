import XCTest
@testable import OnboardingCore

final class OnboardingCoachTests: XCTestCase {
    func testAdvanceStopsAtLastPage() {
        XCTAssertEqual(OnboardingCoach.advance(from: 1), .page(2))
        XCTAssertEqual(OnboardingCoach.advance(from: 2), .finish)
        // 越界页按最近的有效页处理，不跳过最后一页
        XCTAssertEqual(OnboardingCoach.advance(from: 9), .finish)
    }

    func testBackStopsAtFirstPage() {
        XCTAssertNil(OnboardingCoach.back(from: 1))
        XCTAssertEqual(OnboardingCoach.back(from: 2), 1)
        XCTAssertEqual(OnboardingCoach.back(from: 0), nil)
    }

    func testAutoShowOnlyOnFirstRunOutsideUITests() {
        XCTAssertTrue(OnboardingCoach.shouldAutoShow(seen: false, isUITestInstance: false))
        XCTAssertFalse(OnboardingCoach.shouldAutoShow(seen: true, isUITestInstance: false))
        XCTAssertFalse(OnboardingCoach.shouldAutoShow(seen: false, isUITestInstance: true))
        XCTAssertFalse(OnboardingCoach.shouldAutoShow(seen: true, isUITestInstance: true))
    }

    func testUITestInstanceDetection() {
        XCTAssertTrue(OnboardingCoach.isUITestInstance(environment: ["XHAN_UITEST_SLUG": "uitest-probe"]))
        XCTAssertFalse(OnboardingCoach.isUITestInstance(environment: [:]))
        XCTAssertFalse(OnboardingCoach.isUITestInstance(environment: ["OTHER": "1"]))
    }

    func testClampPageKeepsValidRange() {
        XCTAssertEqual(OnboardingCoach.clampPage(-1), 1)
        XCTAssertEqual(OnboardingCoach.clampPage(0), 1)
        XCTAssertEqual(OnboardingCoach.clampPage(1), 1)
        XCTAssertEqual(OnboardingCoach.clampPage(2), 2)
        XCTAssertEqual(OnboardingCoach.clampPage(3), 2)
    }

    func testCardWidthFollowsMiddleColumnWithBounds() {
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 380), 340)
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 600), 392)
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 300), 260)
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 299), 260)
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 301), 261)
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 652), 392)
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 653), 392)
        XCTAssertEqual(OnboardingCoach.cardWidth(middleWidth: 200), 260)
    }

}
