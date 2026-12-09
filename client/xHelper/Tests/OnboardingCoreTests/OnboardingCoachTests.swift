import XCTest
@testable import OnboardingCore

final class OnboardingCoachTests: XCTestCase {
    func testAdvanceStopsAtLastPage() {
        XCTAssertEqual(OnboardingCoach.pageCount, 7)
        XCTAssertEqual(OnboardingCoach.advance(from: 1), .page(2))
        XCTAssertEqual(OnboardingCoach.advance(from: 6), .page(7))
        XCTAssertEqual(OnboardingCoach.advance(from: 7), .finish)
        // 越界页按最近的有效页处理，不跳过最后一页
        XCTAssertEqual(OnboardingCoach.advance(from: 9), .finish)
    }

    func testBackStopsAtFirstPage() {
        XCTAssertNil(OnboardingCoach.back(from: 1))
        XCTAssertEqual(OnboardingCoach.back(from: 2), 1)
        XCTAssertEqual(OnboardingCoach.back(from: 7), 6)
        XCTAssertNil(OnboardingCoach.back(from: 0))
    }

    func testSevenStepsHaveUniqueScreenshotsAndTitles() {
        XCTAssertEqual(OnboardingCoach.steps.count, 7)
        XCTAssertEqual(OnboardingCoach.steps.map(\.index), Array(1...7))
        XCTAssertEqual(Set(OnboardingCoach.steps.map(\.imageName)).count, 7)
        XCTAssertEqual(OnboardingCoach.steps.first?.kicker, "01 · 首页 / 标签栏")
        XCTAssertEqual(OnboardingCoach.steps.last?.kicker, "07 · 书架")
        XCTAssertEqual(
            OnboardingCoach.steps.map(\.kicker),
            [
                "01 · 首页 / 标签栏", "02 · 浏览器", "03 · 文档", "04 · 灵阅",
                "05 · 记账", "06 · 图片", "07 · 书架",
            ]
        )
        for step in OnboardingCoach.steps {
            XCTAssertFalse(step.imageName.isEmpty, step.kicker)
        }
    }

    func testStepLookupClampsOutOfRange() {
        XCTAssertEqual(OnboardingCoach.step(at: 1).index, 1)
        XCTAssertEqual(OnboardingCoach.step(at: 7).index, 7)
        XCTAssertEqual(OnboardingCoach.step(at: 0).index, 1)
        XCTAssertEqual(OnboardingCoach.step(at: 99).index, 7)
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
        XCTAssertEqual(OnboardingCoach.clampPage(7), 7)
        XCTAssertEqual(OnboardingCoach.clampPage(8), 7)
    }
}
