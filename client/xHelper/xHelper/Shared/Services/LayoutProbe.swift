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
/// 键位由测试侧约定，新增时同步 `tests/test_layout.py` 与 `baseline/layout-bugs.json`。
@MainActor
final class LayoutProbe {
    static let shared = LayoutProbe()

    enum Key: String, CaseIterable {
        case middleCard = "middle_card"
        case rightSidebar = "right_sidebar"
        case rightSeam = "right_seam"
        case rightHandle = "right_handle"
        case topbarTrailing = "topbar_trailing"
        case topbarTrailingButtons = "topbar_trailing_buttons"
    }

    private var frames: [String: CGRect] = [:]

    private init() {}

    func set(_ key: Key, _ frame: CGRect) {
        set(key.rawValue, frame)
    }

    /// 动态键（如 `attachment.cell.0`）：只给组件级样例用，别把临时状态写进 Key 枚举。
    func set(_ key: String, _ frame: CGRect) {
        frames[key] = frame
    }

    func clear(_ key: Key) {
        clear(key.rawValue)
    }

    func clear(_ key: String) {
        frames.removeValue(forKey: key)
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
