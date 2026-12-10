import XCTest
@testable import OnboardingCore

@MainActor
final class LaunchTipsStoreTests: XCTestCase {
    private var suiteName = ""
    private var defaults: UserDefaults!

    override func setUp() {
        super.setUp()
        suiteName = "LaunchTipsStoreTests.\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suiteName)
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suiteName)
        defaults = nil
        super.tearDown()
    }

    /// 每次「启动」建一个新 store，走真实 UserDefaults 读写。
    private func makeStore() -> LaunchTipsStore {
        LaunchTipsStore(defaults: defaults, enabledKey: "enabled", shownKey: "shown", catalogKey: "catalog")
    }

    private var bundledIDs: [String] { TipsCatalog.bundled.tips.map(\.id) }

    func testBlankTabGateAndTestInstanceDoNotPresent() {
        let store = makeStore()
        store.presentForLaunch(isBlank: false, isUITestInstance: false)
        XCTAssertFalse(store.isPresented, "非空白业务会话不应展示小贴士")

        store.presentForLaunch(isBlank: true, isUITestInstance: true)
        XCTAssertFalse(store.isPresented, "UI 测试实例不应自动展示")

        // 前两次都没消耗这一条，空白页 + 普通用户仍能展示。
        store.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertTrue(store.isPresented)
    }

    func testSwitchOffBlocksAndTurningBackOnAllowsNextLaunch() {
        let off = makeStore()
        off.isEnabled = false
        off.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertFalse(off.isPresented)
        XCTAssertEqual(off.shownIDsForTesting, [])

        let on = makeStore()
        on.isEnabled = true
        on.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertTrue(on.isPresented)
    }

    /// 连续 7 次启动各出一条且不重复；第 8 次返回不展示，shown 跨实例保留。
    func testSevenLaunchesAreUniqueThenExhausted() {
        var ids: [String] = []
        for _ in 0..<TipsCatalog.bundled.tips.count {
            let store = makeStore()
            store.presentForLaunch(isBlank: true, isUITestInstance: false)
            XCTAssertTrue(store.isPresented, "未出满时每次启动都应展示")
            ids.append(store.tip.id)
            store.dismissForLaunch()
        }
        XCTAssertEqual(ids.count, TipsCatalog.bundled.tips.count)
        XCTAssertEqual(Set(ids).count, TipsCatalog.bundled.tips.count, "7 次不应重复")

        let eighth = makeStore()
        eighth.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertFalse(eighth.isPresented, "出满 7 条后不再展示")
        XCTAssertEqual(eighth.shownIDsForTesting, bundledIDs.sorted())
    }

    func testDisableDuringLaunchHidesPresentedTip() {
        let store = makeStore()
        store.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertTrue(store.isPresented)
        store.isEnabled = false
        XCTAssertFalse(store.isPresented)
    }

    func testConsumeStopsFurtherPresentationInSameLaunch() {
        let store = makeStore()
        store.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertTrue(store.isPresented)
        store.consume()
        XCTAssertFalse(store.isPresented)

        store.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertFalse(store.isPresented, "同一轮已消耗，不应再弹第二条")
    }

    // MARK: - 服务端目录

    private func remoteCatalog() -> TipsCatalog {
        TipsCatalog(
            version: 9,
            groups: [LaunchTipGroup(id: "only", title: "仅此")],
            tips: [LaunchTip(id: "only.one", group: "only", icon: "star", title: "一条", detail: "说明", keys: [])]
        )
    }

    func testApplyRemoteReplacesCatalogAndPersists() {
        let remote = remoteCatalog()
        let store = makeStore()
        XCTAssertTrue(store.applyRemote(remote))
        XCTAssertEqual(store.catalog, remote)
        XCTAssertEqual(store.tip.id, "only.one")

        let next = makeStore()
        XCTAssertEqual(next.catalog, remote, "目录应写入缓存供下次启动先用")
    }

    func testApplyRemoteRejectsInvalidCatalog() {
        let store = makeStore()
        XCTAssertFalse(store.applyRemote(TipsCatalog(version: 1, groups: [], tips: [])))
        XCTAssertEqual(store.catalog, .bundled, "坏目录不应替换内置目录")
        XCTAssertNil(defaults.data(forKey: "catalog"), "坏目录不应写缓存")
    }

    func testCorruptCacheFallsBackToBundled() {
        defaults.set(Data("not json".utf8), forKey: "catalog")
        XCTAssertEqual(makeStore().catalog, .bundled)
    }

    func testRemoteCatalogDrivesPresentationPool() {
        let store = makeStore()
        XCTAssertTrue(store.applyRemote(remoteCatalog()))
        store.presentForLaunch(isBlank: true, isUITestInstance: false)
        XCTAssertTrue(store.isPresented)
        XCTAssertEqual(store.tip.id, "only.one")
        store.dismissForLaunch()
    }
}
