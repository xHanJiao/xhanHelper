#if os(macOS)
import Combine
import Foundation

/// 启动小贴士的运行时状态：本轮是否展示、展示哪一条、启动开关、服务端目录与缓存。
/// 每次启动随机展示一条没出过的；7 条出完即止，不重置。✕ 仅收起本轮。
@MainActor
final class LaunchTipsStore: ObservableObject {
    // `shared` 在 LaunchTipsStoreApp.swift（依赖 LocalPaths，纯逻辑包不编它）。

    @Published private(set) var catalog: TipsCatalog
    @Published private(set) var isPresented = false
    @Published private(set) var index = 0
    @Published var isEnabled: Bool {
        didSet {
            guard isEnabled != oldValue else { return }
            defaults.set(isEnabled, forKey: enabledKey)
            if !isEnabled { isPresented = false }
        }
    }

    private let defaults: UserDefaults
    private let enabledKey: String
    private let shownKey: String
    private let catalogKey: String
    private var didPresent = false
    private var didConsume = false

    init(defaults: UserDefaults = .standard, enabledKey: String, shownKey: String, catalogKey: String) {
        self.defaults = defaults
        self.enabledKey = enabledKey
        self.shownKey = shownKey
        self.catalogKey = catalogKey
        if defaults.object(forKey: enabledKey) == nil {
            isEnabled = true
        } else {
            isEnabled = defaults.bool(forKey: enabledKey)
        }
        catalog = Self.loadCachedCatalog(defaults: defaults, key: catalogKey) ?? .bundled
    }

    var tip: LaunchTip {
        LaunchTips.tip(at: index, in: catalog) ?? TipsCatalog.bundled.tips[0]
    }

    /// 启动后调用一次：开关开着、当前是新对话空白页、还有没出过的，就随机展示一条。
    /// UI 测试实例由调用方判定后传入，测试桥模拟启动时可以按普通用户处理。
    func presentForLaunch(isBlank: Bool, isUITestInstance: Bool) {
        guard !didPresent, !didConsume, isBlank,
              LaunchTips.shouldAutoShow(enabled: isEnabled, isUITestInstance: isUITestInstance),
              let picked = LaunchTips.pick(from: catalog, shown: shownIDs, randomIndex: { Int.random(in: 0..<$0) })
        else { return }
        didPresent = true
        index = catalog.tips.firstIndex(where: { $0.id == picked.id }) ?? 0
        shownIDs = shownIDs.union([picked.id])
        isPresented = true
    }

    /// 应用服务端目录：校验通过才替换，并写入缓存供下次启动先用。
    /// 返回 false 表示目录不合法、本次忽略。
    @discardableResult
    func applyRemote(_ remote: TipsCatalog) -> Bool {
        guard remote.isValid else { return false }
        catalog = remote
        do {
            defaults.set(try JSONEncoder().encode(remote), forKey: catalogKey)
        } catch {
            print("[launch-tips] 目录缓存编码失败：\(error)")
        }
        return true
    }

    /// 发第一条消息 / 切到已有会话：本轮不再展示，但不改启动开关。
    func consume() {
        didConsume = true
        isPresented = false
    }

    /// ✕ / 点卡片外 / Esc：本轮收起，启动开关保持不动。
    func dismissForLaunch() {
        isPresented = false
    }

    /// 已展示过的条目 id（跨启动）。写回时排序，便于调试与迁移。
    private var shownIDs: Set<String> {
        get { Set(defaults.stringArray(forKey: shownKey) ?? []) }
        set { defaults.set(newValue.sorted(), forKey: shownKey) }
    }

    private static func loadCachedCatalog(defaults: UserDefaults, key: String) -> TipsCatalog? {
        guard let data = defaults.data(forKey: key) else { return nil }
        do {
            let cached = try JSONDecoder().decode(TipsCatalog.self, from: data)
            guard cached.isValid else {
                print("[launch-tips] 缓存目录不合法，回退内置目录")
                return nil
            }
            return cached
        } catch {
            print("[launch-tips] 缓存目录解析失败：\(error)")
            return nil
        }
    }

#if DEBUG
    /// 测试桥用：按需唤起指定条目，不消耗「已展示」。
    func presentForTesting(index requested: Int? = nil) {
        index = LaunchTips.normalized(requested ?? index, count: catalog.tips.count)
        isPresented = true
    }

    /// 测试桥用：清掉本进程的「本轮已展示 / 已消耗」，模拟下一次启动。
    func resetPresentationForTesting() {
        didPresent = false
        didConsume = false
        isPresented = false
    }

    /// 测试桥用：清掉跨启动的「已展示条目」，让一轮用例能重新出满 7 条。
    func resetShownForTesting() {
        shownIDs = []
    }

    /// 测试桥用：已展示过的条目 id（跨启动）。
    var shownIDsForTesting: [String] { shownIDs.sorted() }
#endif
}
#endif
