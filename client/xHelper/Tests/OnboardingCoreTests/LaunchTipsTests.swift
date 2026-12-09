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
    }

    func testPickSkipsShownTips() {
        let tip = LaunchTips.pick(shown: Set([0, 1, 2, 3, 4, 5]), randomIndex: { _ in 0 })
        XCTAssertEqual(tip?.id, 6)
    }

    func testPickClampsInjectedOffset() {
        let shown: Set<Int> = [0, 1]
        for offset in [-3, 0, 4, 99] {
            let tip = LaunchTips.pick(shown: shown, randomIndex: { _ in offset })
            XCTAssertNotNil(tip)
            XCTAssertFalse(shown.contains(tip!.id))
        }
    }

    /// 一次性出完即止：连续抽 7 次各不相同，第 8 次返回 nil，不重置。
    func testPickExhaustsAllTipsWithoutReset() {
        var shown = Set<Int>()
        var picked: [Int] = []
        while let tip = LaunchTips.pick(shown: shown, randomIndex: { _ in 0 }) {
            picked.append(tip.id)
            shown.insert(tip.id)
        }
        XCTAssertEqual(picked.count, LaunchTips.count)
        XCTAssertEqual(Set(picked), Set(LaunchTips.all.map(\.id)))
        XCTAssertNil(LaunchTips.pick(shown: shown, randomIndex: { _ in 0 }))
    }

    func testAutoShowRespectsSwitchAndUITestInstance() {
        XCTAssertTrue(LaunchTips.shouldAutoShow(enabled: true, isUITestInstance: false))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: false, isUITestInstance: false))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: true, isUITestInstance: true))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: false, isUITestInstance: true))
    }
}
