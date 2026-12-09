#if os(macOS)
import Combine
import Foundation

/// 启动小贴士的运行时状态：本轮是否展示、展示哪一条、启动开关。
/// 每轮启动只展示一条并推进轮换；✕ 可选「不再显示」或「只关这次」，帮助里可重新打开。
@MainActor
final class LaunchTipsStore: ObservableObject {
    static let shared = LaunchTipsStore()

    private enum Key {
        static let enabled = LocalPaths.scoped("xhan_launch_tips_enabled")
        static let nextIndex = LocalPaths.scoped("xhan_launch_tips_next_index")
    }

    @Published private(set) var isPresented = false
    @Published private(set) var index = 0
    @Published var isEnabled: Bool {
        didSet {
            guard isEnabled != oldValue else { return }
            defaults.set(isEnabled, forKey: Key.enabled)
            if !isEnabled { isPresented = false }
        }
    }

    private let defaults: UserDefaults
    private var didPresent = false
    private var didConsume = false

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        if defaults.object(forKey: Key.enabled) == nil {
            isEnabled = true
        } else {
            isEnabled = defaults.bool(forKey: Key.enabled)
        }
    }

    var tip: LaunchTip { LaunchTips.tip(at: index) }

    /// 启动后调用一次：按持久化的下一序号展示并推进轮换。
    func presentForLaunch() {
        guard !didPresent, !didConsume,
              LaunchTips.shouldAutoShow(
                  enabled: isEnabled,
                  isUITestInstance: OnboardingCoach.isUITestInstance(
                      environment: ProcessInfo.processInfo.environment
                  )
              ) else { return }
        didPresent = true
        index = LaunchTips.normalized(defaults.integer(forKey: Key.nextIndex))
        defaults.set(LaunchTips.nextIndex(after: index), forKey: Key.nextIndex)
        isPresented = true
    }

    /// 发第一条消息 / 切到已有会话：本轮不再展示，但不改启动开关。
    func consume() {
        didConsume = true
        isPresented = false
    }

    /// ✕ →「只关这次」：本轮收起，启动开关保持不动。
    func dismissForLaunch() {
        isPresented = false
    }

    /// ✕ →「不再显示」：关掉并且不再在启动时显示。
    func dismissAndDisable() {
        isPresented = false
        isEnabled = false
    }

#if DEBUG
    /// 测试桥用：实例不自动弹，需能按需唤起并指定条目；不动轮换序号。
    func presentForTesting(index requested: Int? = nil) {
        index = LaunchTips.normalized(requested ?? defaults.integer(forKey: Key.nextIndex))
        isPresented = true
    }
#endif
}
#endif
