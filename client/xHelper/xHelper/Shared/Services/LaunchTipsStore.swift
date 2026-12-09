#if os(macOS)
import Combine
import Foundation

/// 启动小贴士的运行时状态：本轮是否展示、展示哪一条、启动开关。
/// 每次启动随机展示一条没出过的；7 条出完即止，不重置。✕ 仅收起本轮。
@MainActor
final class LaunchTipsStore: ObservableObject {
    static let shared = LaunchTipsStore()

    private enum Key {
        static let enabled = LocalPaths.scoped("xhan_launch_tips_enabled")
        static let shown = LocalPaths.scoped("xhan_launch_tips_shown")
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

    /// 启动后调用一次：从未出过的里随机展示一条；全部出过则不展示。
    func presentForLaunch() {
        guard !didPresent, !didConsume,
              LaunchTips.shouldAutoShow(
                  enabled: isEnabled,
                  isUITestInstance: OnboardingCoach.isUITestInstance(
                      environment: ProcessInfo.processInfo.environment
                  )
              ),
              let picked = LaunchTips.pick(shown: shownIDs, randomIndex: { Int.random(in: 0..<$0) })
        else { return }
        didPresent = true
        index = picked.id
        shownIDs = shownIDs.union([picked.id])
        isPresented = true
    }

    /// 已展示过的条目（跨启动）。写回时排序，便于调试与迁移。
    private var shownIDs: Set<Int> {
        get { Set(defaults.array(forKey: Key.shown) as? [Int] ?? []) }
        set { defaults.set(newValue.sorted(), forKey: Key.shown) }
    }

    /// 发第一条消息 / 切到已有会话：本轮不再展示，但不改启动开关。
    func consume() {
        didConsume = true
        isPresented = false
    }

    /// ✕：本轮收起，启动开关保持不动。
    func dismissForLaunch() {
        isPresented = false
    }

#if DEBUG
    /// 测试桥用：实例不自动弹，需能按需唤起并指定条目；不消耗「已展示」。
    func presentForTesting(index requested: Int? = nil) {
        index = LaunchTips.normalized(requested ?? index)
        isPresented = true
    }
#endif
}
#endif
