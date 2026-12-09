// 卡片条（ArtifactCardStrip）与三张分栏卡离屏渲染自检 —— 把**真视图**渲成 PNG，看排布/收放/配色。
//
// 为什么用独立 swiftc 靶而不是 SPM target：这些视图要引 SwiftUI 与 asset catalog 里的 token 色，
// 而 SPM 的 target 之间文件不能重复归属（视图文件已被 app 用）。跟 `snapshot-reader.swift` 同款路子。
//
// 为什么用 NSHostingView 而不是 ImageRenderer：**ImageRenderer 不渲染 ScrollView**（展开态会是空白，
// 踩过）。NSHostingView 走真实视图树 + cacheDisplay，滚动区就是用户看到的那一段。
//
// 用法：client/xHelper/scripts/snapshot-cardstrip.sh [输出目录] [light|dark|both]
//       默认 $TMPDIR/cardstrip-snapshot + both。
//
// 只信**布局 / token**：离屏渲染的材质（.ultraThinMaterial 等）不可信；这里的卡片是纯色 + 描边，可信。

import SwiftUI
import AppKit

// MARK: - 假数据（别把真实文档内容放进仓库）

private let mockRefs: [DocumentRef] = [
    DocumentRef(
        id: "1",
        title: "リオグランデ西新宿 · 入住与落地指南",
        preview: "**10/17 入住（15:00 后）— 10/21 退房，房间 102。** 现场照着做就行。过程里两处没硬编：退房时间手册里确实没写。"
    ),
    DocumentRef(
        id: "2",
        title: "东京行程 · 落地动线",
        preview: "成田 → 新宿：N'EX 直达，出站东口步行 7 分钟。行李多就先在 B1 寄存柜放下再走。"
    ),
    DocumentRef(
        id: "3",
        title: "设备操作页",
        preview: "空调 / 热水器遥控说明。设备操作页没收，只留一句「不会用问房东」。"
    ),
    DocumentRef(
        id: "4",
        title: "周边吃饭清单",
        preview: "出站南口三家：一家荞麦、一家烧鸟、一家 24h 定食。深夜只有定食还开。"
    ),
    DocumentRef(
        id: "5",
        title: "交通卡与充值",
        preview: "Suica 在改札口旁边的机器上充值，只收现金；便利店也能充。"
    ),
    DocumentRef(
        id: "6",
        title: "退税备忘",
        preview: "同一家店当天满 5000 日元才能退；护照必须随身，别放酒店。"
    ),
    DocumentRef(
        id: "7",
        title: "紧急联络",
        preview: "房东手机 / 报警 110 / 火警 119。出事先拍现场照片。"
    ),
    DocumentRef(
        id: "8",
        title: "行李寄存与转运",
        preview: "黑猫宅急便：酒店前台填单，隔天到机场，最大 25kg 一件。"
    ),
]

private let mockHTML = SnapCard.html(
    title: "三方案对比",
    summary: "按成本、维护性、迁移难度横向对比，结论偏 B。"
)

private let mockImage = SnapCard.image(
    ImageCard(id: "img-1", mime: "image/jpeg", bytes: 180_000, width: 1152, height: 864,
              ratio: "4:3", resolution: "1K", prompt: "雪夜山谷里的小木屋，暖黄灯光倾在窗台", available: true)
)

private let mockBill = SnapCard.bill(
    BillRef(id: "bill-1", category: "餐饮/堂食", item: "午饭", amount: 28.5)
)

private let mockMemory = SnapCard.memory(
    MemoryRef(id: "mem-1", topic: "旅行", content: "计划十月去杭州，住西湖附近，行程四天。")
)

private let mockGenerating = SnapCard.image(
    ImageCard(id: "img-p", ratio: "4:3", resolution: "1K", localStatus: .generating)
)

private let mockError = SnapCard.image(
    ImageCard(id: "img-e", ratio: "4:3", resolution: "1K", localStatus: .error, localError: "生成超时")
)

private let mockUnavailable = SnapCard.image(
    ImageCard(id: "img-u", ratio: "4:3", resolution: "1K", available: false)
)

private enum SnapCard: Identifiable {
    case doc(DocumentRef)
    case html(title: String, summary: String)
    case image(ImageCard)
    case bill(BillRef)
    case memory(MemoryRef)

    var id: String {
        switch self {
        case .doc(let ref): return "doc:\(ref.id)"
        case .html(let title, _): return "html:\(title)"
        case .image(let card): return "img:\(card.id)"
        case .bill(let ref): return "bill:\(ref.id)"
        case .memory(let ref): return "mem:\(ref.id)"
        }
    }
}

/// 一张图：卡片 + 下面一行助手正文（给出聊天里的真实观感）
private struct ChatShot: View {
    let cards: [SnapCard]
    let width: CGFloat
    @State private var expanded: Bool

    init(cards: [SnapCard], width: CGFloat, expanded: Bool = false) {
        self.cards = cards
        self.width = width
        _expanded = State(initialValue: expanded)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            if cards.count == 1, let card = cards.first {
                cardView(card, compact: false)
                    .frame(maxWidth: .infinity, alignment: .leading)
            } else {
                ArtifactCardStrip(items: cards, expanded: $expanded) { card in
                    cardView(card, compact: true)
                }
            }
            Text("写好了：《リオグランデ西新宿 · 入住与落地指南》，七节按落地动线排，9 张图都嵌进去了。")
                .font(.system(size: 13.5))
                .foregroundColor(Color("assistantText"))
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 38)
        .padding(.vertical, 22)
        .frame(width: width, alignment: .leading)
        .background(Color("chatBackground"))
    }

    @ViewBuilder
    private func cardView(_ item: SnapCard, compact: Bool) -> some View {
        let width: CGFloat? = compact ? ArtifactCardMetrics.width : nil
        let height: CGFloat? = compact ? ArtifactCardMetrics.height : nil
        switch item {
        case .doc(let ref):
            DocumentRefCard(ref: ref, width: width, height: height, onOpen: {})
        case .html(let title, let summary):
            HTMLArtifactCard(title: title, summary: summary, width: width, height: height, onOpen: {})
        case .image(let card):
            ImageRefCardView(card: card, width: width, height: height, onOpen: {}, onStop: {}, onDownload: {})
        case .bill(let ref):
            BillRefCard(ref: ref, width: width, height: height, onOpen: {})
        case .memory(let ref):
            MemoryRefCard(ref: ref, width: width, height: height, onOpen: {})
        }
    }
}

// MARK: - 出图

private struct Shot {
    let name: String
    let cards: [SnapCard]
    let width: CGFloat
    let expanded: Bool
    let dark: Bool
}

@MainActor
private func render(_ shot: Shot, to dir: URL) -> Bool {
    let content = ChatShot(cards: shot.cards, width: shot.width, expanded: shot.expanded)
        .environment(\.colorScheme, shot.dark ? .dark : .light)

    let host = NSHostingView(rootView: content)
    host.appearance = NSAppearance(named: shot.dark ? .darkAqua : .aqua)
    let size = host.fittingSize
    host.frame = NSRect(origin: .zero, size: size)
    host.layoutSubtreeIfNeeded()

    // 2x 位图：默认 cacheDisplay 的 rep 是 1x，字会糊
    let scale: CGFloat = 2
    guard size.width > 0, size.height > 0, let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil,
        pixelsWide: Int(size.width * scale), pixelsHigh: Int(size.height * scale),
        bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
        colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0
    ) else {
        FileHandle.standardError.write(Data("建位图失败：\(shot.name)\n".utf8))
        return false
    }
    rep.size = size
    host.cacheDisplay(in: host.bounds, to: rep)

    guard let png = rep.representation(using: .png, properties: [:]) else {
        FileHandle.standardError.write(Data("编码失败：\(shot.name)\n".utf8))
        return false
    }
    let url = dir.appendingPathComponent("\(shot.name).png")
    do {
        try png.write(to: url)
        print("✓ \(url.path)  \(Int(size.width))×\(Int(size.height))")
        return true
    } catch {
        FileHandle.standardError.write(Data("写盘失败 \(shot.name): \(error)\n".utf8))
        return false
    }
}

private let validModes: Set<String> = ["light", "dark", "both"]

@MainActor
private func run(outDir: URL, mode: String) -> Bool {
    do {
        try FileManager.default.createDirectory(at: outDir, withIntermediateDirectories: true)
    } catch {
        FileHandle.standardError.write(Data("建目录失败: \(error)\n".utf8))
        return false
    }

    let three: [SnapCard] = [.doc(mockRefs[0]), mockHTML, mockImage]
    let four: [SnapCard] = [.doc(mockRefs[0]), .doc(mockRefs[1]), mockHTML, mockImage]
    let eight: [SnapCard] = mockRefs.prefix(6).map { SnapCard.doc($0) } + [mockHTML, mockImage]

    var shots: [Shot] = []
    if mode == "light" || mode == "both" {
        shots += [
            Shot(name: "01-单张-文档-620", cards: [.doc(mockRefs[0])], width: 620, expanded: false, dark: false),
            Shot(name: "02-单张-灵阅-620", cards: [mockHTML], width: 620, expanded: false, dark: false),
            Shot(name: "03-单张-图片-已生成-620", cards: [mockImage], width: 620, expanded: false, dark: false),
            Shot(name: "03a-单张-图片-生成中-620", cards: [mockGenerating], width: 620, expanded: false, dark: false),
            Shot(name: "03b-单张-图片-失败-620", cards: [mockError], width: 620, expanded: false, dark: false),
            Shot(name: "03c-单张-图片-已清理-620", cards: [mockUnavailable], width: 620, expanded: false, dark: false),
            Shot(name: "03d-单张-账单-620", cards: [mockBill], width: 620, expanded: false, dark: false),
            Shot(name: "03e-单张-记忆-620", cards: [mockMemory], width: 620, expanded: false, dark: false),
            Shot(name: "04-三张-收起-620", cards: three, width: 620, expanded: false, dark: false),
            Shot(name: "05-三张-展开-860-横向可滑(无收起控件)", cards: three, width: 860, expanded: true, dark: false),
            Shot(name: "06-四张-收起-420窄", cards: four, width: 420, expanded: false, dark: false),
            // 复现「只剩一个 ＋N 格、一张卡都没有」那个宽度（可用宽 ≈ 280 = 356 - 2*38）
            Shot(name: "07-四张-收起-356超窄-至少一张卡", cards: four, width: 356, expanded: false, dark: false),
            Shot(name: "08-八张-收起-900", cards: eight, width: 900, expanded: false, dark: false),
            Shot(name: "08a-五张-混排-账单记忆-900", cards: [.doc(mockRefs[0]), mockHTML, mockImage, mockBill, mockMemory], width: 900, expanded: false, dark: false),
            Shot(name: "08b-两张-账单记忆-条内-620", cards: [mockBill, mockMemory], width: 620, expanded: false, dark: false),
        ]
    }
    if mode == "dark" || mode == "both" {
        shots += [
            Shot(name: "09-三张-收起-620-深色", cards: three, width: 620, expanded: false, dark: true),
            Shot(name: "10-三张-展开-860-深色", cards: three, width: 860, expanded: true, dark: true),
            Shot(name: "11-单张-图片-620-深色", cards: [mockImage], width: 620, expanded: false, dark: true),
            Shot(name: "11a-单张-账单-620-深色", cards: [mockBill], width: 620, expanded: false, dark: true),
            Shot(name: "11b-单张-记忆-620-深色", cards: [mockMemory], width: 620, expanded: false, dark: true),
        ]
    }

    var ok = true
    for shot in shots where !render(shot, to: outDir) { ok = false }

    if shots.isEmpty {
        FileHandle.standardError.write(Data("没有任何镜头——mode=\(mode) 是不是写错了？可用：\(validModes.sorted())\n".utf8))
        return false
    }
    return ok
}

// MARK: - main

let args = CommandLine.arguments
let outDir = URL(fileURLWithPath: args.count > 1 ? args[1] : (NSTemporaryDirectory() + "cardstrip-snapshot"))
let mode = args.count > 2 ? args[2] : "both"
guard validModes.contains(mode) else {
    FileHandle.standardError.write(Data("未知 mode '\(mode)'，可用：\(validModes.sorted())\n".utf8))
    exit(2)
}
// 退出码要真的反映成败：否则渲不出图脚本也返回 0，自检就成了假绿（踩过这种坑）
exit(MainActor.assumeIsolated { run(outDir: outDir, mode: mode) } ? 0 : 1)
