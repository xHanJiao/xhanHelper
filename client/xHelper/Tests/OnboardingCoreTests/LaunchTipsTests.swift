import XCTest
@testable import OnboardingCore

final class LaunchTipsTests: XCTestCase {
    private var catalog: TipsCatalog { .bundled }

    func testBundledCatalogShape() {
        XCTAssertTrue(catalog.isValid)
        XCTAssertEqual(catalog.tips.count, 6)
        XCTAssertEqual(catalog.groups.map(\.id), ["voice", "interface", "content"])
        XCTAssertEqual(Set(catalog.tips.map(\.id)).count, 6)
        XCTAssertEqual(LaunchTips.tips(in: "voice", catalog: catalog).count, 2)
        XCTAssertEqual(LaunchTips.tips(in: "interface", catalog: catalog).count, 2)
        XCTAssertEqual(LaunchTips.tips(in: "content", catalog: catalog).count, 2)
    }

    func testTipIDsAreDotSlugs() {
        for tip in catalog.tips {
            XCTAssertFalse(tip.id.isEmpty)
            XCTAssertFalse(tip.id.contains(" "), "id 不能带空格：\(tip.id)")
            XCTAssertTrue(tip.id.contains("."), "id 应为「域.动作」：\(tip.id)")
        }
    }

    func testNewConversationTipDescribesEffect() {
        let tip = LaunchTips.tip(at: 1, in: catalog)
        XCTAssertEqual(tip?.id, "voice.new-chat")
        XCTAssertEqual(tip?.title, "语音时新建会话")
        XCTAssertEqual(tip?.keys, ["⌥", "⌘", "⌘"])
        XCTAssertEqual(tip?.detail, "语音内容会进入一个全新的对话，当前对话不受影响。")
    }

    func testTipLookupWrapsAndNormalizes() {
        XCTAssertEqual(LaunchTips.tip(at: 0, in: catalog)?.id, "voice.both-command")
        XCTAssertEqual(LaunchTips.tip(at: 6, in: catalog)?.id, "voice.both-command")
        XCTAssertEqual(LaunchTips.tip(at: -1, in: catalog)?.id, "content.annotate-reply")
        XCTAssertEqual(LaunchTips.normalized(-2, count: 6), 4)
        XCTAssertEqual(LaunchTips.normalized(0, count: 0), 0)
        XCTAssertNil(LaunchTips.tip(at: 0, in: TipsCatalog(version: 1, groups: [], tips: [])))
    }

    func testPickSkipsShownIDs() {
        let shown = Set(catalog.tips.prefix(5).map(\.id))
        let tip = LaunchTips.pick(from: catalog, shown: shown, randomIndex: { _ in 0 })
        XCTAssertEqual(tip?.id, "content.annotate-reply")
    }

    func testPickClampsInjectedOffset() {
        let shown: Set<String> = ["voice.both-command", "voice.new-chat"]
        for offset in [-3, 0, 4, 99] {
            let tip = LaunchTips.pick(from: catalog, shown: shown, randomIndex: { _ in offset })
            XCTAssertNotNil(tip)
            XCTAssertFalse(shown.contains(tip!.id))
        }
    }

    /// 一次性出完即止：每条各抽一次，出完后返回 nil，不重置。
    func testPickExhaustsAllTipsWithoutReset() {
        var shown = Set<String>()
        var picked: [String] = []
        while let tip = LaunchTips.pick(from: catalog, shown: shown, randomIndex: { _ in 0 }) {
            picked.append(tip.id)
            shown.insert(tip.id)
        }
        XCTAssertEqual(picked.count, catalog.tips.count)
        XCTAssertEqual(Set(picked), Set(catalog.tips.map(\.id)))
        XCTAssertNil(LaunchTips.pick(from: catalog, shown: shown, randomIndex: { _ in 0 }))
    }

    func testAutoShowRespectsSwitchAndUITestInstance() {
        XCTAssertTrue(LaunchTips.shouldAutoShow(enabled: true, isUITestInstance: false))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: false, isUITestInstance: false))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: true, isUITestInstance: true))
        XCTAssertFalse(LaunchTips.shouldAutoShow(enabled: false, isUITestInstance: true))
    }

    // MARK: - 目录校验

    private func validCatalog() -> TipsCatalog {
        TipsCatalog(
            version: 1,
            groups: [LaunchTipGroup(id: "voice", title: "语音")],
            tips: [
                LaunchTip(id: "voice.one", group: "voice", icon: "waveform", title: "一条", detail: "说明", keys: []),
            ]
        )
    }

    func testValidCatalogPasses() {
        XCTAssertTrue(validCatalog().isValid)
    }

    /// 字段名跟服务端 payload 对齐（server/internal/tips/tips.json）；改名会在这里断。
    func testCatalogDecodesServerPayload() throws {
        let json = """
        {"version":1,"groups":[{"id":"voice","title":"语音"}],
         "tips":[{"id":"voice.one","group":"voice","icon":"waveform",
                  "title":"一条","detail":"说明","keys":["⌘"]}]}
        """
        let catalog = try JSONDecoder().decode(TipsCatalog.self, from: Data(json.utf8))
        XCTAssertTrue(catalog.isValid)
        XCTAssertEqual(catalog.tips.first?.id, "voice.one")
        XCTAssertEqual(catalog.tips.first?.keys, ["⌘"])
    }

    func testInvalidCatalogsRejected() {
        let base = validCatalog()
        XCTAssertFalse(TipsCatalog(version: 1, groups: [], tips: base.tips).isValid)
        XCTAssertFalse(TipsCatalog(version: 1, groups: base.groups, tips: []).isValid)

        let duplicateIDs = TipsCatalog(
            version: 1,
            groups: [LaunchTipGroup(id: "voice", title: "语音")],
            tips: [
                LaunchTip(id: "voice.one", group: "voice", icon: "waveform", title: "一", detail: "说明", keys: []),
                LaunchTip(id: "voice.one", group: "voice", icon: "waveform", title: "二", detail: "说明", keys: []),
            ]
        )
        XCTAssertFalse(duplicateIDs.isValid)

        let unknownGroup = TipsCatalog(
            version: 1,
            groups: [LaunchTipGroup(id: "voice", title: "语音")],
            tips: [LaunchTip(id: "voice.one", group: "nope", icon: "waveform", title: "一条", detail: "说明", keys: [])]
        )
        XCTAssertFalse(unknownGroup.isValid)

        let emptyTitle = TipsCatalog(
            version: 1,
            groups: [LaunchTipGroup(id: "voice", title: "语音")],
            tips: [LaunchTip(id: "voice.one", group: "voice", icon: "waveform", title: "", detail: "说明", keys: [])]
        )
        XCTAssertFalse(emptyTitle.isValid)

        let zeroVersion = TipsCatalog(version: 0, groups: base.groups, tips: base.tips)
        XCTAssertFalse(zeroVersion.isValid)
    }
}
