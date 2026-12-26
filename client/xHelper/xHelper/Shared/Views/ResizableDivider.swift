import SwiftUI
import Combine
import Foundation

#if os(macOS)
/// 可复用「可调宽分隔线」模块的共享坐标系名（SeamMarker 与 ResizableDivider 共用）。
enum ResizeDividerSpace {
    static let name = "resizable-divider-content"
}

/// 拖拽调宽的共享状态。手柄上报实时宽度（按 id 存取，支持多个分隔线），
/// 也上报缝的 x 坐标；ResizableDivider 观察此状态绘制幽灵线/定位手柄——
/// 不触发整窗/聊天区重渲染。
final class ResizeGhostState: ObservableObject {
    @Published var widths: [String: Double] = [:]
    /// 缝在容器坐标系里的 x（SeamMarker 上报）。
    @Published var seams: [String: CGFloat] = [:]
    /// 中缝坐标上报闸门（不发布）：异步落地时只有最新上报才能写 seams。
    private var seamGate = SeamReportGate()

    /// 记录一次中缝坐标上报，下一拍再发布。
    /// 不能拿已发布的 `seams` 做派发前去重：发布晚一拍，过渡布局的旧坐标可能已排队、
    /// 把最终坐标的更新挡掉后又落地（docs/bugs/104）。
    func reportSeam(id: String, x: CGFloat) {
        seamGate.record(id: id, x: x)
        DispatchQueue.main.async { [weak self] in
            guard let self,
                  self.seamGate.shouldPublish(id: id, x: x, published: self.seams[id]) else { return }
            self.seams[id] = x
        }
    }
}

/// 1pt 透明分隔线标记：维持面板间缝隙，并把自身 x 坐标（content 坐标系）上报，
/// 供 ResizableDivider 在容器 overlay 中定位浮层手柄。
struct SeamMarker: View {
    let id: String
    @ObservedObject var ghost: ResizeGhostState

    var body: some View {
        Rectangle()
            .fill(Color.clear)
            .frame(width: 1)
            .background(
                // 位置变化（含视图重建后的初始布局）都要上报。写 ghost 而不是 ContentView
                // 的状态：只让手柄重算，不重渲染整窗（093）；同步发布会被布局回调丢弃（094）。
                Color.clear
                    .onGeometryChange(for: CGFloat.self) { proxy in
                        proxy.frame(in: .named(ResizeDividerSpace.name)).minX
                    } action: { new in
                        ghost.reportSeam(id: id, x: new)
                    }
            )
    }
}

/// 幽灵线：2pt 强调色竖线，底部 16pt 留白（线不到底）。
struct ResizeGhostLine: View {
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Rectangle()
                .fill(XHColor.appAccent.opacity(0.7))
                .frame(width: 2)
            Spacer(minLength: 16) // 底部留白，线不到底
        }
        .allowsHitTesting(false)
    }
}

/// 可复用「可调宽分隔线」：浮层手柄 + 幽灵线，放在容器 overlay 里。
///
/// 用法：
///   1) 在 HStack 两个面板之间放 `SeamMarker(id: "right", ghost: state)`（维持 1pt 缝隙并上报 x）
///   2) 对容器 `.coordinateSpace(name: ResizeDividerSpace.name)`
///   3) 在容器 `.overlay(alignment: .topLeading)` 里放本组件
///
/// 消费方提供共享 `ResizeGhostState`（本组件观察它，只重渲染自身；
/// 消费方/聊天区不观察 → 拖拽不触发整窗重渲染）。
struct ResizableDivider: View {
    /// 幽灵线槽位 key（同一状态可驱动多个分隔线）。
    let id: String
    /// 提交的目标宽度绑定。
    @Binding var width: Double
    var minWidth: Double
    var maxWidth: Double
    /// 面板从右缘延伸（右侧栏）时为 true：拖左变宽，幽灵线方向相反。
    var reversed: Bool = false
    /// 共享状态（幽灵线 + 每个缝的 x）。
    @ObservedObject var ghost: ResizeGhostState
    /// 拖拽开始回调（透传给 ResizeHandle）。
    var onDragStart: () -> Void = {}

    /// 缝的位置由 SeamMarker 上报（同 ghost），这里只读。
    private var seamX: CGFloat { ghost.seams[id] ?? 0 }

    var body: some View {
        ZStack(alignment: .topLeading) {
            ResizeHandle(
                width: width,
                minWidth: minWidth,
                maxWidth: maxWidth,
                reversed: reversed,
                onLiveChange: { ghost.widths[id] = $0 },
                onCommit: { final in
                    ghost.widths[id] = nil
                    width = final
                },
                onDragStart: onDragStart
            )
            .offset(x: seamX - 7.5)
            .accessibilityElement()
            .accessibilityLabel("调整右侧栏宽度")
            .accessibilityValue("\(Int(width)) 点")
            .accessibilityAdjustableAction { direction in
                let step = 16.0
                switch direction {
                case .increment: width = min(width + step, maxWidth)
                case .decrement: width = max(width - step, minWidth)
                @unknown default: break
                }
            }
            .accessibilityIdentifier("layout.seam.\(id)")

            if let live = ghost.widths[id] {
                let delta = reversed ? (width - live) : (live - width)
                ResizeGhostLine()
                    .offset(x: seamX + delta)
            }
        }
    }
}

#endif

/// 不可拖拽分隔线：与 ResizableDivider 同款视觉（1pt 渐变竖线，常显淡色），
/// 但不响应拖拽、不绑定坐标。用于顶栏等「需要视觉分隔但不调宽」的场景。
///
/// 放在 `#if os(macOS)` 之外：TopBarView（Shared，iOS 也会编译）无条件用它，
/// 留在守卫里会让整个 iOS 目标编译不过（纯 SwiftUI，本来就不需要分平台）。
struct UnresizableDivider: View {
    var height: CGFloat
    init(height: CGFloat = Layout.topBarCapsuleHeight) { self.height = height }

    var body: some View {
        Rectangle()
            .fill(Color.clear)
            .frame(width: 5, height: height)
            .overlay(alignment: .center) {
                Rectangle()
                    .fill(
                        LinearGradient(
                            colors: [
                                .clear,
                                Color.primary.opacity(0.25),
                                .clear
                            ],
                            startPoint: .top,
                            endPoint: .bottom
                        )
                    )
                    .frame(width: 1)
            }
    }
}
