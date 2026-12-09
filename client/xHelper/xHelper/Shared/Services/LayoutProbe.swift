import Combine
import CoreGraphics
import Foundation

/// 布局探针的共享坐标空间名。挂在 `ContentView` 根视图上，子视图用 `.named(...)` 取坐标。
enum LayoutProbeSpace {
    static let name = "xhan.layout"
}

/// DEBUG 测试桥读取的几何快照。
///
/// 为什么不用 AX 容器：中栏卡片是 `.background` 画出来的，右栏/分隔线是普通容器，
/// SwiftUI 不保证它们进 AX 树；给它们硬塞 accessibilityElement 反而会改 VoiceOver 结构。
/// 这里只在视图树上量 frame，不改语义，也不碰命中/布局。
///
/// 键位由测试侧约定，新增时同步消费它的用例（`tests/test_layout.py` / `tests/test_deep_probe.py`）。
@MainActor
final class LayoutProbe: ObservableObject {
    static let shared = LayoutProbe()

    enum Key: String, CaseIterable {
        case middleCard = "middle_card"
        case rightSidebar = "right_sidebar"
        case rightSeam = "right_seam"
        case rightHandle = "right_handle"
        case topbarTrailing = "topbar_trailing"
        case topbarTrailingButtons = "topbar_trailing_buttons"
        case topbarConversation = "topbar_conversation"
        case coachCard = "coach_card"
        case launchTipCard = "launch_tip_card"
    }

    /// 只用于触发观察者重绘：探针本身不保存业务状态，保留字典按 key 读。
    @Published private(set) var revision = 0
    private var revisionScheduled = false
    private var frames: [String: CGRect] = [:]

    private init() {}

    func set(_ key: Key, _ frame: CGRect) {
        set(key.rawValue, frame)
    }

    /// 动态键（如 `attachment.cell.0`）：只给组件级样例用，别把临时状态写进 Key 枚举。
    func set(_ key: String, _ frame: CGRect) {
        guard frames[key] != frame else { return }
        frames[key] = frame
        bumpRevisionSoon()
    }

    func clear(_ key: Key) {
        clear(key.rawValue)
    }

    func clear(_ key: String) {
        guard frames.removeValue(forKey: key) != nil else { return }
        bumpRevisionSoon()
    }

    /// 探针在布局回调里写；延迟一拍再发布，避免在 view update 内触发观察者重绘。
    private func bumpRevisionSoon() {
        guard !revisionScheduled else { return }
        revisionScheduled = true
        Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: 16_000_000)
            guard let self else { return }
            self.revisionScheduled = false
            self.revision &+= 1
        }
    }

    /// 读单个 frame（新手引导等覆盖层按现有探针定位，不另建一套 anchor）。
    func frame(_ key: Key) -> CGRect? {
        frames[key.rawValue]
    }

    func frame(_ key: String) -> CGRect? {
        frames[key]
    }

    /// 转成 bridge 的 JSON 形状：`{ "middle_card": {x,y,width,height}, ... }`。
    func snapshot() -> [String: [String: Double]] {
        var out: [String: [String: Double]] = [:]
        for (key, frame) in frames {
            out[key] = [
                "x": Double(frame.minX),
                "y": Double(frame.minY),
                "width": Double(frame.width),
                "height": Double(frame.height),
            ]
        }
        return out
    }
}
