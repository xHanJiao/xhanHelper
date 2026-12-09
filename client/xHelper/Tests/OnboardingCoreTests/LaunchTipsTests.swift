import XCTest
@testable import OnboardingCore

final class LaunchTipsTests: XCTestCase {
    func testSevenTipsWithUniqueIDsAndGroups() {
        XCTAssertEqual(LaunchTips.count, 7)
        XCTAssertEqual(LaunchTips.all.map(\.id), Array(0..<7))
        XCTAssertEqual(Set(LaunchTips.all.map(\.title)).count, 7)
        XCTAssertEqual(LaunchTips.tips(in: .voice).count, 3)
        XCTAssertEqual(LaunchTips.tips(in: .interface).count, 2)
        XCTAssertEqual(LaunchTips.tips(in: .content).count, 2)
    }

    func testNewConversationTipMentionsVoiceAndPlainNewChat() {
        let tip = LaunchTips.tip(at: 1)
        XCTAssertEqual(tip.title, "开个新会话说话")
        XCTAssertEqual(tip.keys, ["⌥", "⌘", "⌘"])
        XCTAssertTrue(tip.detail.contains("⌘N"), "小贴士要说明普通新建空会话的键")
    }

    func testTipLookupWrapsAndNormalizes() {
        XCTAssertEqual(LaunchTips.tip(at: 0).id, 0)
        XCTAssertEqual(LaunchTips.tip(at: 7).id, 0)
        XCTAssertEqual(LaunchTips.tip(at: -1).id, 6)
        XCTAssertEqual(LaunchTips.normalized(-2), 5)
        XCTAssertEqual(LaunchTips.nextIndex(after: 6), 0)
        XCTAssertEqual(LaunchTips.nextIndex(after: -1), 0)
    }

    func testAutoShowRespectsSwitchAndUITestInstance() {
        XCTAssertTrue(LaunchTips.shouldAutoShow(enabled: true, isUITestInstance: false))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: false, isUITestInstance: false))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: true, isUITestInstance: true))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: false, isUITestInstance: true))
    }
}
