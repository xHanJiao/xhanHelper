// 人物简卡 / 人物详情 / 聊天人物卡 离屏渲染自检 —— 把**真视图**渲成 PNG，看排布/配色/专属插画。
//
// 只编无网络叶子视图：PersonCardView / PersonDetailContent / PersonRefCard（+ 卡片基础组件），
// 不编 PersonViewModel / APIClient / PersonListView，避免 .task 发网络请求覆盖 mock。
// 离屏渲染的 .regularMaterial 材质不可信；布局 / token 可信，最终观感以 Xcode 真机为准。
//
// 用法：client/xHelper/scripts/snapshot-persons.sh [输出目录] [light|dark|both]

import SwiftUI
import AppKit

// MARK: - 快照最小替身（app 里这两个类型依赖较重；这里只提供视图用到的成员）

final class FontSizeManager {
    static let shared = FontSizeManager()
    var scaledSize: CGFloat { 17 }
}

enum ArtifactCardMetrics {
    static let width: CGFloat = 240
    static let height: CGFloat = 96
    static let cornerRadius: CGFloat = 16
    static let railWidth: CGFloat = 80
}

// MARK: - 假数据（别把真实内容放进仓库）

private let mockPeople: [AppPerson] = [
    AppPerson(
        id: "p1", name: "周明远", aliases: ["明远", "远哥"],
        circle: "家人", relation: "哥哥", isCore: true,
        summary: "用户的哥哥，现居上海，在一家建筑设计院做结构工程师；已婚，有一女，周末常带家人去郊外露营。",
        factCount: 12, lastMentionedAt: "2026-12-27T09:30:00Z", updatedAt: "2026-12-27T09:30:00Z"
    ),
    AppPerson(
        id: "p2", name: "林晚晴", aliases: ["晚晴"],
        circle: "同事", relation: "产品经理", isCore: false,
        summary: "同组产品经理，负责结算链路改造；说话直接，周二周四远程办公。",
        factCount: 4, lastMentionedAt: "2026-12-25T14:10:00Z", updatedAt: "2026-12-25T14:10:00Z"
    ),
    AppPerson(
        id: "p3", name: "老陈", aliases: ["陈师傅", "陈叔"],
        circle: "", relation: "楼下修车铺老板", isCore: false,
        summary: "小区门口修车铺老板，修自行车手艺好，周日下午常关门去钓鱼。",
        factCount: 2, lastMentionedAt: nil, updatedAt: "2026-12-20T08:00:00Z"
    ),
    AppPerson(
        id: "p4", name: "苏予安", aliases: ["予安", "安安"],
        circle: "朋友", relation: "大学室友", isCore: false,
        summary: "大学室友，现在在深圳做独立游戏；最近在筹备一个像素风项目，明年春天可能来出差。",
        factCount: 7, lastMentionedAt: "2026-12-22T20:45:00Z", updatedAt: "2026-12-22T20:45:00Z"
    ),
]

private let mockDetail = AppPersonDetail(
    id: "p1", name: "周明远", aliases: ["明远", "远哥"],
    circle: "家人", relation: "哥哥", isCore: true,
    summary: "用户的哥哥，现居上海，在一家建筑设计院做结构工程师；已婚，有一女，周末常带家人去郊外露营。",
    factTotal: 12,
    facts: [
        AppPersonFact(
            id: "f1", quote: "我哥最近在准备一建考试，晚上都在看书",
            topic: "近况", saidAt: "2026-12-27T09:30:00Z", sourceType: "message", eventID: nil
        ),
        AppPersonFact(
            id: "f2", quote: "我哥在建筑设计院做结构工程师",
            topic: "工作", saidAt: "2026-12-18T11:00:00Z", sourceType: "message", eventID: nil
        ),
        AppPersonFact(
            id: "f3", quote: "远哥下个月带侄女来杭州玩",
            topic: "行程", saidAt: "2026-12-12T21:15:00Z", sourceType: "message", eventID: nil
        ),
        AppPersonFact(
            id: "f4", quote: "我哥不吃香菜",
            topic: "偏好", saidAt: "2026-11-30T12:40:00Z", sourceType: "message", eventID: nil
        ),
    ],
    lastMentionedAt: "2026-12-27T09:30:00Z", updatedAt: "2026-12-27T09:30:00Z"
)

private let mockRef = PersonRef(
    id: "p1", name: "周明远", relation: "哥哥", circle: "家人", action: "created"
)

// MARK: - 镜头

private struct GridShot: View {
    var body: some View {
        CardGridView(items: mockPeople, maxColumns: 3, minCardWidth: 260) { person in
            PersonCardView(person: person)
        }
        .frame(width: 860, height: 380)
        .background(XHColor.chatBackground)
    }
}

private struct DetailShot: View {
    var body: some View {
        ZStack {
            XHColor.chatBackground
            Color.black.opacity(0.2)
            DetailSheet(onClose: {}) {
                PersonDetailContent(
                    detail: mockDetail,
                    isLoadingMoreFacts: false,
                    factsMoreError: nil,
                    onLoadMoreFacts: {}
                )
            }
            .frame(width: 560)
            .clipShape(RoundedRectangle(cornerRadius: 16))
        }
        .frame(width: 720, height: 600)
    }
}

private struct ChatCardShot: View {
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            PersonRefCard(ref: mockRef, onOpen: {})
            Text("已经记下你哥哥的信息，之后聊到他我会记得。")
                .font(.system(size: 13.5))
                .foregroundColor(XHColor.assistantText)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 38)
        .padding(.vertical, 22)
        .frame(width: 620, alignment: .leading)
        .background(XHColor.chatBackground)
    }
}

// MARK: - 出图

@MainActor
private func render<V: View>(_ view: V, name: String, dark: Bool, to dir: URL) -> Bool {
    let content = view.environment(\.colorScheme, dark ? .dark : .light)
    let host = NSHostingView(rootView: content)
    host.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
    let size = host.fittingSize
    host.frame = NSRect(origin: .zero, size: size)
    host.layoutSubtreeIfNeeded()

    let scale: CGFloat = 2
    guard size.width > 0, size.height > 0, let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil,
        pixelsWide: Int(size.width * scale), pixelsHigh: Int(size.height * scale),
        bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
        colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0
    ) else {
        FileHandle.standardError.write(Data("建位图失败：\(name)\n".utf8))
        return false
    }
    rep.size = size
    host.cacheDisplay(in: host.bounds, to: rep)

    guard let png = rep.representation(using: .png, properties: [:]) else {
        FileHandle.standardError.write(Data("编码失败：\(name)\n".utf8))
        return false
    }
    let url = dir.appendingPathComponent("\(name).png")
    do {
        try png.write(to: url)
        print("✓ \(url.path)  \(Int(size.width))×\(Int(size.height))")
        return true
    } catch {
        FileHandle.standardError.write(Data("写盘失败 \(name): \(error)\n".utf8))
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
    var ok = true
    if mode == "light" || mode == "both" {
        ok = render(GridShot(), name: "01-人物简卡网格", dark: false, to: outDir) && ok
        ok = render(DetailShot(), name: "02-人物详情弹层", dark: false, to: outDir) && ok
        ok = render(ChatCardShot(), name: "03-聊天人物卡", dark: false, to: outDir) && ok
    }
    if mode == "dark" || mode == "both" {
        ok = render(GridShot(), name: "01-人物简卡网格-深色", dark: true, to: outDir) && ok
        ok = render(DetailShot(), name: "02-人物详情弹层-深色", dark: true, to: outDir) && ok
        ok = render(ChatCardShot(), name: "03-聊天人物卡-深色", dark: true, to: outDir) && ok
    }
    if !validModes.contains(mode) {
        FileHandle.standardError.write(Data("未知 mode '\(mode)'，可用：\(validModes.sorted())\n".utf8))
        return false
    }
    return ok
}

let args = CommandLine.arguments
let outDir = URL(fileURLWithPath: args.count > 1 ? args[1] : (NSTemporaryDirectory() + "persons-snapshot"))
let mode = args.count > 2 ? args[2] : "both"
guard validModes.contains(mode) else {
    FileHandle.standardError.write(Data("未知 mode '\(mode)'，可用：\(validModes.sorted())\n".utf8))
    exit(2)
}
exit(MainActor.assumeIsolated { run(outDir: outDir, mode: mode) } ? 0 : 1)
