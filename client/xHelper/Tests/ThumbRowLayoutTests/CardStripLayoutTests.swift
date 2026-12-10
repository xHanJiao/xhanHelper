import XCTest
@testable import ThumbRowLayout

/// 卡片条（ArtifactCardStrip）的收起态：最后一张可见卡背后垫「叠卡」，向右多探出 peek。
/// 叠卡不是额外一格——它占最后一张卡的位置。这里钉住三条：不溢出、不白藏、至少一张。
///
/// peek 宽度**用返回值里那个**，不在这里复刻钳制公式——否则改了实现忘了改测试，两边一起错也能绿。
final class CardStripLayoutTests: XCTestCase {
    private let spacing: CGFloat = 10
    private let card: CGFloat = 240
    /// 与生产一致：`ArtifactCardStrip.deckPeek * 2`（两层合计）
    private let peek: CGFloat = 28
    /// 恒不溢出的下界：比「一张卡 + 间距」还窄就无从谈排布
    private let narrowest: CGFloat = 250

    /// 一行的实际占宽（visible 含叠卡那张；末尾只多探出 peek）
    private func rowWidth(visible: Int, peek: CGFloat) -> CGFloat {
        guard visible > 0 else { return peek }
        return CGFloat(visible) * card + CGFloat(visible - 1) * spacing + peek
    }

    private func layout(
        _ available: CGFloat, _ count: Int, peek: CGFloat = 28
    ) -> (visible: Int, overflow: Bool, peek: CGFloat) {
        ThumbRowLayout.collapsedWithDeck(
            available: available, cell: card, spacing: spacing,
            peek: peek, count: count
        )
    }

    func testNeverOverflows() {
        for available in stride(from: narrowest, through: 1200, by: 1) {
            for count in 2...20 {
                let r = layout(available, count)
                guard r.overflow else { continue }
                let width = rowWidth(visible: r.visible, peek: r.peek)
                XCTAssertLessThanOrEqual(
                    width, available + 0.001,
                    "溢出：count=\(count) available=\(available) visible=\(r.visible) peek=\(r.peek) 占宽=\(width)"
                )
            }
        }
    }

    /// 卡片比缩略图大得多：**任何宽度下都必须至少露一张卡**（否则只剩一道卡背）
    func testAlwaysShowsAtLeastOneCard() {
        for available in stride(from: CGFloat(120), through: 1200, by: 1) {
            for count in 2...20 {
                let r = layout(available, count)
                XCTAssertGreaterThanOrEqual(
                    r.visible, 1, "available=\(available) count=\(count) 一张卡都没露"
                )
            }
        }
    }

    /// 只要还能多露一张就该露：溢出且 visible < count-1 时，再加一张必须超宽
    func testDoesNotHideCardsThatFit() {
        for available in stride(from: narrowest, through: 1200, by: 1) {
            for count in 3...20 {
                let r = layout(available, count)
                guard r.overflow, r.visible < count - 1 else { continue }
                let wider = rowWidth(visible: r.visible + 1, peek: r.peek)
                XCTAssertGreaterThan(
                    wider, available,
                    "白藏了：count=\(count) available=\(available) visible=\(r.visible)"
                )
            }
        }
    }

    /// 实际 peek 不能超过给的宽、也不能是负的
    func testPeekWidthShape() {
        for available in stride(from: narrowest, through: 1200, by: 1) {
            let r = layout(available, 8)
            XCTAssertGreaterThanOrEqual(r.peek, 0, "available=\(available)")
            XCTAssertLessThanOrEqual(r.peek, peek, "available=\(available)")
        }
    }

    /// 全部塞得下时不出叠卡
    func testNoDeckWhenEverythingFits() {
        let r = layout(620, 2)
        XCTAssertEqual(r.visible, 2)
        XCTAssertFalse(r.overflow)
        XCTAssertEqual(r.peek, 0)
    }

    /// 回归：只有一张卡藏起来时只能垫一层卡背——固定两层会让 2 张卡收起后看着像 3 张。
    func testDeckLayersFollowHiddenCardCount() {
        XCTAssertEqual(ThumbRowLayout.deckLayerCount(hidden: 1), 1)
        XCTAssertEqual(ThumbRowLayout.deckLayerCount(hidden: 2), 2)
        XCTAssertEqual(ThumbRowLayout.deckLayerCount(hidden: 6), 2)
        XCTAssertEqual(ThumbRowLayout.deckLayerCount(hidden: 0), 0)

        // 真实窄窗（peek 与生产同为 28）：2 张卡只放得下 1 张（藏 1 张）→ 一层、探 14pt
        let two = layout(280, 2)
        XCTAssertEqual(two.visible, 1)
        XCTAssertEqual(two.peek, 28)
        let hidden = 2 - two.visible
        XCTAssertEqual(ThumbRowLayout.deckLayerCount(hidden: hidden), 1)
        XCTAssertEqual(ThumbRowLayout.deckWidth(peek: two.peek, layerPeek: 14, hidden: hidden), 14)

        // 多张卡藏着 → 两层、探满 28pt（展开热区跟着它走，不压卡面）
        let many = layout(280, 8)
        let manyHidden = 8 - many.visible
        XCTAssertEqual(ThumbRowLayout.deckLayerCount(hidden: manyHidden), 2)
        XCTAssertEqual(ThumbRowLayout.deckWidth(peek: many.peek, layerPeek: 14, hidden: manyHidden), 28)

        // peek 被钳小时单层跟着钳；没藏卡就不出卡背
        XCTAssertEqual(ThumbRowLayout.deckWidth(peek: 4, layerPeek: 14, hidden: 1), 4)
        XCTAssertEqual(ThumbRowLayout.deckWidth(peek: 28, layerPeek: 14, hidden: 0), 0)
    }

    /// 单张 / 宽度未测出：不折叠（交给调用方按原样渲染）
    func testNoCollapseForSingleOrUnmeasured() {
        for available in [CGFloat(0), 620] {
            let r = layout(available, 1)
            XCTAssertEqual(r.visible, 1)
            XCTAssertFalse(r.overflow)
        }
    }

    /// 叠卡占最后一张卡的位置，不是额外一格：2 张 + peek 刚好放下时露 2 张（第 2 张是叠卡）
    func testDeckIsLastCardNotExtraCell() {
        let exact = CGFloat(2) * card + spacing + peek
        let r = layout(exact, 3)
        XCTAssertEqual(r.visible, 2)
        XCTAssertTrue(r.overflow)
        XCTAssertEqual(r.peek, peek)
    }

    /// 窄到连 peek 都让不出时压到 0，仍至少露一张
    func testPeekClampedWhenTooNarrow() {
        let r = layout(card + 4, 3)
        XCTAssertEqual(r.visible, 1)
        XCTAssertEqual(r.peek, 4)

        let tighter = layout(card, 3)
        XCTAssertEqual(tighter.visible, 1)
        XCTAssertEqual(tighter.peek, 0)
    }
}
