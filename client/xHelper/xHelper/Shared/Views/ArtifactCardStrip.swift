import SwiftUI

/// 聊天卡片的统一尺寸。单张和卡片条内是同一档——卡片不随一轮出卡数量变大变小。
/// 条子按固定卡宽算排布，卡片视图也按同一尺寸画，两边都用这里，免得各写一个 240。
enum ArtifactCardMetrics {
    static let width: CGFloat = 240
    static let height: CGFloat = 96
    static let cornerRadius: CGFloat = 16
    static let railWidth: CGFloat = 80

    /// 卡片条展开后过多久自动收起（点开扫一眼就够；条子里没有「收起」控件——展开内容一定比
    /// 可视宽更宽，尾部放什么都得滑到底才够得着）。放这里是因为泛型类型里不能有 static 存储属性。
    static let autoCollapseDelay: Duration = .seconds(8)
}

/// 聊天里「卡片类本地产物」的横向容器。
///
/// 多张卡不再竖向叠：按可用宽度**自适应收起**（塞得下几张露几张，最后一张背后按实际藏卡数
/// 垫 1~2 层卡背，右缘可点），点叠卡展开成**横向可滑**的一排完整卡。单张不走这里（不需要收放），
/// 但调用方直接用同一尺寸的卡渲染。
///
/// **没有「收起」控件**：展开态的内容必定比可视宽更宽（能展开就说明卡片放不下），尾部再放什么都
/// 得滑到底才够得着，所以改为**展开一段时间后自动收起**（`ArtifactCardMetrics.autoCollapseDelay`）。
///
/// 通用：条子只管排布与收放，卡片内容由 `card` 闭包给出；任何未来的「卡片类」产物都能塞进来。
///
/// 两个几何前提（别改）：卡片**等宽等高**。等宽是为了复用 `ThumbRowLayout` 的折叠算式
/// （它按统一格宽算）；等高是因为 GeometryReader 纵向贪婪、高度必须钉死，也让一排卡看着齐。
struct ArtifactCardStrip<Item: Identifiable, Card: View>: View {
    let items: [Item]
    var cardWidth: CGFloat = ArtifactCardMetrics.width
    var cardHeight: CGFloat = ArtifactCardMetrics.height
    var cardCornerRadius: CGFloat = ArtifactCardMetrics.cornerRadius
    var spacing: CGFloat = 10
    /// 叠卡每层向右探出的宽度（收起态最后一张背后按实际藏卡数垫 1~2 层；两层时共 `deckPeek * 2`）。
    /// 这段卡背也是展开热区（正常情况下不压卡面，peek 被钳到 0 时才用 20pt 兜底）。
    var deckPeek: CGFloat = 14
    @Binding var expanded: Bool
    @ViewBuilder let card: (Item) -> Card

    @State private var available: CGFloat = 0
    @State private var autoCollapseTask: Task<Void, Never>?
    @State private var deckHovered = false
    @Environment(\.colorScheme) private var colorScheme

    /// 收起态露几张、要不要叠卡、peek 实际多宽——算式在 `ThumbRowLayout.collapsedWithDeck`（已有单测）。
    /// peek 用返回值，视图不再自己算一遍那个钳制。
    private var collapsedRow: (visible: Int, overflow: Bool, peek: CGFloat) {
        ThumbRowLayout.collapsedWithDeck(
            available: available, cell: cardWidth, spacing: spacing,
            peek: deckPeek * 2, count: items.count
        )
    }
    private var overflows: Bool { collapsedRow.overflow }
    private var showExpanded: Bool { expanded && overflows }

    var body: some View {
        // 宽度只能从 GeometryReader 拿：拿自身 frame 的宽度会被内容污染（图越多量到的越宽、
        // 越不折叠），见 `CollapsibleThumbRow` 同款注释。
        GeometryReader { geo in
            Group {
                if available > 0 {
                    if showExpanded { expandedRow } else { collapsedRowView }
                } else {
                    // 首帧还没量到宽度：先空着，绝不能按「全部铺开」去画
                    Color.clear
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .onChange(of: geo.size.width, initial: true) { _, w in
                guard w != available else { return }
                available = w
            }
        }
        // GeometryReader 纵向也贪婪：不钉住高度它会吸掉整个剩余空间
        .frame(height: cardHeight)
        // 窗口变宽后不再溢出 → 自动回收起态，否则会卡在一个只有几格的「假展开」
        .onChange(of: overflows) { _, nowOverflows in
            if !nowOverflows { expanded = false }
        }
        // 展开一会儿自动收起（点开扫一眼就够；**没有手动收起控件**——展开内容一定比可视宽更宽，
        // 尾部放什么都得滑到底才够得着）。收起态不计时；再展开会重新起算（onChange 先取消旧任务）。
        .onChange(of: showExpanded, initial: true) { _, nowExpanded in
            autoCollapseTask?.cancel()
            autoCollapseTask = nil
            guard nowExpanded else { return }
            autoCollapseTask = Task {
                try? await Task.sleep(for: ArtifactCardMetrics.autoCollapseDelay)
                guard !Task.isCancelled else { return }
                withAnimation(.easeOut(duration: 0.2)) { expanded = false }
            }
        }
    }

    private var collapsedRowView: some View {
        HStack(spacing: spacing) {
            ForEach(
                Array(items.prefix(collapsedRow.visible).enumerated()),
                id: \.element.id
            ) { index, item in
                if overflows, index == collapsedRow.visible - 1 {
                    deck(item)
                } else {
                    card(item)
                }
            }
        }
    }

    private var expandedRow: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: spacing) {
                ForEach(items) { item in
                    card(item)
                }
            }
        }
    }

    /// 收起态卡背的实际占宽（算式在 `ThumbRowLayout.deckWidth`，已有单测）。
    private var deckWidth: CGFloat {
        ThumbRowLayout.deckWidth(
            peek: collapsedRow.peek, layerPeek: deckPeek,
            hidden: items.count - collapsedRow.visible
        )
    }

    /// 展开热区宽：正常情况下只盖卡背、不压卡面；peek 被钳到 0（卡背不可见）时保留 20pt
    /// 兜底，否则这种极窄窗口里根本没法展开。
    private var deckTabWidth: CGFloat { deckWidth > 0 ? deckWidth : 20 }

    /// 收起态的最后一张：背后按实际藏卡数垫 1~2 层卡背，右缘卡背条（整卡高）可点展开。
    ///
    /// 卡面本身的交互保持原样（图片卡右下角的下载/停止不能被叠卡吞掉），展开入口只覆盖卡背
    /// 露出的那段、不压卡面——卡面 chevron 是「打开记录」，卡背才是「展开全部」，两个语义
    /// 不叠在一起。不再显示「＋N」——堆叠本身就是「还有」的提示；张数留在 tooltip / 无障碍文案里。
    private func deck(_ item: Item) -> some View {
        let layers = ThumbRowLayout.deckLayerCount(hidden: items.count - collapsedRow.visible)
        return ZStack(alignment: .topLeading) {
            // 每层卡背代表后面还藏着一张卡；只有一张藏着时别垫两层，否则 2 张收起后看着像 3 张。
            if layers > 1 {
                ghostLayer(offset: collapsedRow.peek, yInset: 4)
                ghostLayer(offset: collapsedRow.peek / 2, yInset: 2)
            } else {
                ghostLayer(offset: deckWidth, yInset: 2)
            }
            card(item)
                // 前卡不投外阴影（会把整叠的视觉高度撑高）；只描右缘一道极淡的接缝。
                .overlay {
                    RoundedRectangle(cornerRadius: cardCornerRadius)
                        .strokeBorder(
                            LinearGradient(
                                stops: [
                                    .init(color: .clear, location: 0),
                                    .init(color: .clear, location: 0.85),
                                    .init(color: Color("assistantText").opacity(0.14), location: 1),
                                ],
                                startPoint: .leading,
                                endPoint: .trailing
                            ),
                            lineWidth: 0.5
                        )
                        .allowsHitTesting(false)
                }
        }
        .frame(width: cardWidth + deckWidth, height: cardHeight, alignment: .leading)
        .overlay(alignment: .trailing) { deckTab }
    }

    /// 叠卡卡背：同宽、上下各缩一点（层越靠后缩得越多），向右错开。只露少量边，
    /// 纯提示「后面还有」，不承载内容。描边用上亮下暗的渐变 + 层间投影，才有厚度。
    private func ghostLayer(offset: CGFloat, yInset: CGFloat) -> some View {
        RoundedRectangle(cornerRadius: cardCornerRadius)
            .fill(Color("surfaceInput"))
            .overlay {
                RoundedRectangle(cornerRadius: cardCornerRadius)
                    .fill(Color("assistantText").opacity(0.04))
            }
            .overlay {
                if deckHovered {
                    RoundedRectangle(cornerRadius: cardCornerRadius)
                        .fill(Color("appAccent").opacity(0.18))
                }
            }
            .overlay {
                RoundedRectangle(cornerRadius: cardCornerRadius)
                    .strokeBorder(
                        LinearGradient(
                            colors: [
                                Color("assistantText").opacity(0.22),
                                Color("assistantText").opacity(0.08),
                            ],
                            startPoint: .top,
                            endPoint: .bottom
                        ),
                        lineWidth: 0.5
                    )
            }
            .frame(width: cardWidth, height: cardHeight - yInset * 2)
            .shadow(color: .black.opacity(colorScheme == .dark ? 0.35 : 0.06),
                    radius: 1.5, x: 1, y: 1)
            .offset(x: offset, y: yInset)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }

    /// 右缘的展开入口：只覆盖卡背露出的那条，整卡高；不显示数字，靠叠卡形态提示。
    /// hover 时卡背染主题色 + 手型光标，让这条窄热区看得出来。
    private var deckTab: some View {
        Button {
            withAnimation(.easeOut(duration: 0.2)) { expanded = true }
        } label: {
            Color.clear
                .frame(width: deckTabWidth, height: cardHeight)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { inside in
            withAnimation(.easeInOut(duration: 0.12)) { deckHovered = inside }
            #if os(macOS)
            if inside {
                NSCursor.pointingHand.push()
            } else {
                NSCursor.pop()
            }
            #endif
        }
        .onDisappear {
            #if os(macOS)
            if deckHovered { NSCursor.pop() }
            #endif
            deckHovered = false
        }
        .accessibilityIdentifier("chat.card-strip.deck")
        .accessibilityLabel("展开全部 \(items.count) 张卡片")
        .help("展开全部 \(items.count) 张")
    }
}

// MARK: - Previews

#if DEBUG
/// #Preview 里没有 @State，包一层拿绑定（比 @Previewable 更省事）
private struct ArtifactCardStripPreview: View {
    let refs: [DocumentRef]
    var width: CGFloat = 620
    @State var expanded: Bool

    var body: some View {
        ArtifactCardStrip(items: refs, expanded: $expanded) { ref in
            DocumentRefCard(ref: ref, onOpen: {})
        }
        .padding(.horizontal, 24)
        .padding(.vertical, 20)
        .frame(width: width)
        .background(Color("chatBackground"))
    }
}

private let previewRefs: [DocumentRef] = [
    DocumentRef(id: "1", title: "リオグランデ西新宿 · 入住与落地指南", preview: "**10/17 入住（15:00 后）— 10/21 退房，房间 102。** 现场照着做就行。"),
    DocumentRef(id: "2", title: "东京行程 · 落地动线", preview: "成田 → 新宿：N'EX 直达，出站东口步行 7 分钟。行李多就先寄存。"),
    DocumentRef(id: "3", title: "设备操作页", preview: "空调/热水器的遥控说明。不会用问房东。"),
    DocumentRef(id: "4", title: "周边吃饭清单", preview: "出站南口三家：一家荞麦、一家烧鸟、一家 24h 定食。"),
]

#Preview("3 张 · 收起") { ArtifactCardStripPreview(refs: Array(previewRefs.prefix(3)), expanded: false) }
#Preview("3 张 · 展开") { ArtifactCardStripPreview(refs: Array(previewRefs.prefix(3)), expanded: true) }
#Preview("2 张 · 窄窗（356）· 收起") { ArtifactCardStripPreview(refs: Array(previewRefs.prefix(2)), width: 356, expanded: false) }
#Preview("二阶窄窗（280）· 收起") { ArtifactCardStripPreview(refs: previewRefs, width: 280, expanded: false) }
#Preview("窄窗（420）· 收起") { ArtifactCardStripPreview(refs: previewRefs, width: 420, expanded: false) }
#endif
