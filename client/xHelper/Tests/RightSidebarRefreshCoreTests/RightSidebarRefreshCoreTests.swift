import XCTest
@testable import RightSidebarRefreshCore

final class RightSidebarRefreshCoreTests: XCTestCase {

    // MARK: - RightSidebarDisplay

    func testDisplaySingleColumn() {
        XCTAssertTrue(RightSidebarDisplay.isDisplayed(
            tabID: "a", isSplit: false, activeTabID: "a", leftDisplayID: nil, rightDisplayID: nil))
        XCTAssertFalse(RightSidebarDisplay.isDisplayed(
            tabID: "a", isSplit: false, activeTabID: "b", leftDisplayID: nil, rightDisplayID: nil))
        XCTAssertFalse(RightSidebarDisplay.isDisplayed(
            tabID: "a", isSplit: false, activeTabID: nil, leftDisplayID: nil, rightDisplayID: nil))
    }

    func testDisplaySplitPanes() {
        XCTAssertTrue(RightSidebarDisplay.isDisplayed(
            tabID: "a", isSplit: true, activeTabID: "b", leftDisplayID: "a", rightDisplayID: "b"))
        XCTAssertTrue(RightSidebarDisplay.isDisplayed(
            tabID: "b", isSplit: true, activeTabID: "a", leftDisplayID: "a", rightDisplayID: "b"))
        XCTAssertFalse(RightSidebarDisplay.isDisplayed(
            tabID: "c", isSplit: true, activeTabID: "a", leftDisplayID: "a", rightDisplayID: "b"))
        // 分屏左窗格可见但全局 activeTabID 指向右窗格 -> 仍算显示
        XCTAssertTrue(RightSidebarDisplay.isDisplayed(
            tabID: "a", isSplit: true, activeTabID: "b", leftDisplayID: "a", rightDisplayID: "b"))
    }

    // MARK: - DocumentRefreshGate

    func testRefreshGateLatestWinsPerID() {
        var gate = DocumentRefreshGate()
        let first = gate.begin(id: "a")
        let second = gate.begin(id: "a")
        XCTAssertFalse(gate.isLatest(first))
        XCTAssertTrue(gate.isLatest(second))
    }

    func testRefreshGateIDsAreIndependent() {
        var gate = DocumentRefreshGate()
        let a = gate.begin(id: "a")
        let b = gate.begin(id: "b")
        XCTAssertTrue(gate.isLatest(a))
        XCTAssertTrue(gate.isLatest(b))
    }

    func testRefreshGateABAResupersedesOldA() {
        var gate = DocumentRefreshGate()
        let a1 = gate.begin(id: "a")
        _ = gate.begin(id: "b")
        let a2 = gate.begin(id: "a")
        XCTAssertFalse(gate.isLatest(a1))
        XCTAssertTrue(gate.isLatest(a2))
    }

    func testRefreshGateResolveMatrix() {
        var gate = DocumentRefreshGate()
        let stale = gate.begin(id: "a")
        let token = gate.begin(id: "a")
        XCTAssertEqual(gate.resolve(token: token, rawOutcome: .success), .updated)
        XCTAssertEqual(gate.resolve(token: token, rawOutcome: .notFound), .deleted)
        XCTAssertEqual(gate.resolve(token: token, rawOutcome: .failure), .failed)
        XCTAssertEqual(gate.resolve(token: stale, rawOutcome: .success), .superseded)
        XCTAssertEqual(gate.resolve(token: stale, rawOutcome: .notFound), .superseded)
        XCTAssertEqual(gate.resolve(token: stale, rawOutcome: .failure), .superseded)
    }

    func testRefreshGateLateOldResponseIsSuperseded() {
        var gate = DocumentRefreshGate()
        let old = gate.begin(id: "a")
        _ = gate.begin(id: "a")
        XCTAssertEqual(gate.resolve(token: old, rawOutcome: .success), .superseded)
    }

    func testRefreshGateNewestFailureDoesNotFallBackToEarlierSuccess() {
        var gate = DocumentRefreshGate()
        let r1 = gate.begin(id: "a")
        let r2 = gate.begin(id: "a")
        // 较早成功的 R1 被顶掉
        XCTAssertEqual(gate.resolve(token: r1, rawOutcome: .success), .superseded)
        // 最新 R2 失败 -> .failed（不回退接受上一成功）
        XCTAssertEqual(gate.resolve(token: r2, rawOutcome: .failure), .failed)
    }

    // MARK: - DocumentReloadGuard

    func testReloadGuardAllowsSameID() {
        XCTAssertTrue(DocumentReloadGuard.shouldApply(requestedID: "a", currentID: "a"))
    }

    func testReloadGuardRejectsSwitchedDocument() {
        XCTAssertFalse(DocumentReloadGuard.shouldApply(requestedID: "a", currentID: "b"))
    }

    func testReloadGuardRejectsNilOpenDocument() {
        XCTAssertFalse(DocumentReloadGuard.shouldApply(requestedID: "a", currentID: nil))
    }

    // MARK: - DocumentNoticeGate

    func testNoticeGateOncePerIDAndKind() {
        var gate = DocumentNoticeGate()
        XCTAssertTrue(gate.shouldNotify(id: "a", kind: .deleted))
        XCTAssertFalse(gate.shouldNotify(id: "a", kind: .deleted))
        XCTAssertTrue(gate.shouldNotify(id: "a", kind: .failed))
        XCTAssertTrue(gate.shouldNotify(id: "b", kind: .deleted))
        XCTAssertFalse(gate.shouldNotify(id: "b", kind: .deleted))
    }

    func testNoticeGateClearAllowsNotifyAgain() {
        var gate = DocumentNoticeGate()
        XCTAssertTrue(gate.shouldNotify(id: "a", kind: .deleted))
        XCTAssertFalse(gate.shouldNotify(id: "a", kind: .deleted))
        gate.clear(id: "a")
        XCTAssertTrue(gate.shouldNotify(id: "a", kind: .deleted))
        // clear 只影响指定 id
        XCTAssertTrue(gate.shouldNotify(id: "b", kind: .deleted))
        gate.clear(id: "a")
        XCTAssertFalse(gate.shouldNotify(id: "b", kind: .deleted))
    }

    func testNoticeGateCombinedWithReloadGuard() {
        var gate = DocumentNoticeGate()
        // 旧 404 被守卫拒绝：不消费 gate
        let allowed = DocumentReloadGuard.shouldApply(requestedID: "a", currentID: "b")
        XCTAssertFalse(allowed)
        // 同 id 再次通过守卫仍能提示一次
        XCTAssertTrue(DocumentReloadGuard.shouldApply(requestedID: "a", currentID: "a"))
        XCTAssertTrue(gate.shouldNotify(id: "a", kind: .deleted))
        XCTAssertFalse(gate.shouldNotify(id: "a", kind: .deleted))
    }

    // MARK: - ReloadCoalescer

    func testCoalescerBusyRequestSemantics() {
        var c = ReloadCoalescer<String>()
        let t = c.request("a", rerunIfBusy: true)!
        // 在飞期间：rerunIfBusy=false 吸收且不记 pending
        XCTAssertNil(c.request("a", rerunIfBusy: false))
        XCTAssertFalse(c.finish(t), "rerunIfBusy: false 不记 pending，finish 直接结束")
        // 其它 id 不受影响
        XCTAssertNotNil(c.request("b", rerunIfBusy: false))
    }

    func testCoalescerPendingRerunsOnce() {
        var c = ReloadCoalescer<String>()
        let t = c.request("a", rerunIfBusy: false)!
        XCTAssertNil(c.request("a", rerunIfBusy: true))
        XCTAssertNil(c.request("a", rerunIfBusy: true))
        XCTAssertNil(c.request("a", rerunIfBusy: true))
        XCTAssertTrue(c.finish(t), "多次事件只补跑一轮")
        XCTAssertFalse(c.finish(t), "补跑完成后再 finish 结束")
        XCTAssertFalse(c.isActive(t))
        XCTAssertNotNil(c.request("a", rerunIfBusy: false), "结束后可再次发起")
    }

    func testCoalescerIDsIndependent() {
        var c = ReloadCoalescer<String>()
        let a = c.request("a", rerunIfBusy: false)!
        let b = c.request("b", rerunIfBusy: false)!
        XCTAssertTrue(c.isActive(a))
        XCTAssertTrue(c.isActive(b))
        XCTAssertFalse(c.finish(a))
        XCTAssertFalse(c.finish(b))
    }

    func testCoalescerCancelByIDInvalidatesAndAllowsReopen() {
        var c = ReloadCoalescer<String>()
        let t1 = c.request("a", rerunIfBusy: true)!
        c.cancel("a")
        XCTAssertFalse(c.isActive(t1))
        XCTAssertFalse(c.finish(t1), "旧 token finish 不改状态")
        // 旧 pending 已清：新 run 的 finish 直接结束，不会补跑旧 pending
        let t2 = c.request("a", rerunIfBusy: false)!
        XCTAssertTrue(c.isActive(t2))
        XCTAssertFalse(c.finish(t2))
    }

    func testCoalescerCancelDuringFlightEpochMonotonic() {
        var c = ReloadCoalescer<String>()
        let t1 = c.request("a", rerunIfBusy: false)!
        c.cancel("a")
        let t2 = c.request("a", rerunIfBusy: false)!
        XCTAssertGreaterThan(t2.epoch, t1.epoch)
        XCTAssertFalse(c.isActive(t1))
        XCTAssertTrue(c.isActive(t2))
        // 旧 token 的 finish / cancel 不影响新 run
        XCTAssertFalse(c.cancel(t1))
        XCTAssertFalse(c.finish(t1))
        XCTAssertTrue(c.isActive(t2))
        XCTAssertFalse(c.finish(t2))
    }

    func testCoalescerEpochNeverRewindsAcrossCancel() {
        var c = ReloadCoalescer<String>()
        let t1 = c.request("a", rerunIfBusy: false)!
        c.cancel("a")
        let t2 = c.request("a", rerunIfBusy: false)!
        c.cancel(t2)
        let t3 = c.request("a", rerunIfBusy: false)!
        XCTAssertGreaterThan(t2.epoch, t1.epoch)
        XCTAssertGreaterThan(t3.epoch, t2.epoch)
    }

    func testCoalescerTokenCancelOnlyClearsOwnRun() {
        var c = ReloadCoalescer<String>()
        let t1 = c.request("a", rerunIfBusy: false)!
        XCTAssertTrue(c.cancel(t1))
        XCTAssertFalse(c.isActive(t1))
        let t2 = c.request("a", rerunIfBusy: false)!
        XCTAssertFalse(c.cancel(t1), "旧 token 不能取消新 run")
        XCTAssertTrue(c.isActive(t2))
    }

    func testReloadModeRulePerEntryAndRound() {
        XCTAssertEqual(ArtifactReloadModeRule.mode(entry: .open, round: 0), .initial)
        XCTAssertEqual(ArtifactReloadModeRule.mode(entry: .open, round: 1), .reload)
        XCTAssertEqual(ArtifactReloadModeRule.mode(entry: .open, round: 2), .reload)
        XCTAssertEqual(ArtifactReloadModeRule.mode(entry: .event, round: 0), .reload)
        XCTAssertEqual(ArtifactReloadModeRule.mode(entry: .event, round: 1), .reload)
        XCTAssertEqual(ArtifactReloadModeRule.mode(entry: .activation, round: 0), .reload)
        XCTAssertEqual(ArtifactReloadModeRule.mode(entry: .activation, round: 1), .reload)
    }

    // MARK: - ReloadTitleStore

    func testTitleStoreTakeConsumesOnce() {
        var store = ReloadTitleStore<String>()
        store.set("a", title: "Old")
        XCTAssertEqual(store.take("a"), "Old")
        XCTAssertNil(store.take("a"))
    }

    func testTitleStoreEventWhileBusyOverwritesLatest() {
        var store = ReloadTitleStore<String>()
        store.set("a", title: "First")
        XCTAssertEqual(store.take("a"), "First")
        store.set("a", title: "Second")
        store.set("a", title: "Third")
        XCTAssertEqual(store.take("a"), "Third")
    }

    func testTitleStoreActivationDoesNotSetTitle() {
        var store = ReloadTitleStore<String>()
        store.set("a", title: "EventTitle")
        XCTAssertEqual(store.take("a"), "EventTitle")
        // 激活回源不调用 set
        XCTAssertNil(store.take("a"))
    }

    func testTitleStoreClearIsPerID() {
        var store = ReloadTitleStore<String>()
        store.set("a", title: "A")
        store.set("b", title: "B")
        store.clear("a")
        XCTAssertNil(store.take("a"))
        XCTAssertEqual(store.take("b"), "B")
    }

    func testDisplayTitleFallsBackToTabTitle() {
        XCTAssertEqual(displayTitle(explicit: "Explicit", tabTitle: "Tab"), "Explicit")
        XCTAssertEqual(displayTitle(explicit: nil, tabTitle: "Tab"), "Tab")
    }
}
