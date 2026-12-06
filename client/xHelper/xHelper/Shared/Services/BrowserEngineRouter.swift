import Foundation

/// 浏览器内核。`cef` = Chromium（主引擎，唯一默认）；`compat` = WKWebView（仅自动兜底：
/// 非 http(s) / PDF / CEF 起不来；2026-12-06 起没有用户手动切换入口）。
///
/// 引擎在 tab 创建时定死、之后不再变（D15 tab 粘性）——两个引擎的 cookie / 滚动 / 表单状态
/// 无法移植，切一次等于销毁重建。
enum BrowserEngine: String, CaseIterable {
    case cef
    case compat

    var displayName: String { self == .cef ? "Chromium" : "兼容（WebKit）" }
}

/// 「这个页面该用哪个引擎」的**唯一真相来源**（D15~D19）。
///
/// 规则错一次，用户遇到的是"视频放不了 / 怎么又没登录 / agent 动了我在看的页面"，
/// 所以判定、偏好、白名单全部收在这里，view / tool / 收藏历史都不许自己 if 域名。
/// 见 docs/design/mac-apps/browser-chromium-migration.md §9.2。
enum BrowserEngineRouter {

    /// 视频站域名（含短链）。codec 构建补齐后白名单默认关闭，列在这里只作回滚开关用；
    /// 需要让视频站重新默认落 WK 时，把 `videoWhitelistEnabled` 改回 true。
    static let videoHosts: [String] = [
        "bilibili.com", "douyin.com", "xiaohongshu.com",
        "b23.tv", "v.douyin.com", "xhslink.com",
    ]

    /// 白名单是否生效。2026-11-27 真机验收 codec 视频后关闭：视频站默认走 CEF；
    /// 改回 true 是回滚到「视频站默认 WK」的逃生口（D12）。
    static var videoWhitelistEnabled = false

    /// 本文件同时编进 SwiftPM 纯逻辑测试包（那边拿不到 `LocalPaths`），所以环境后缀在这里就地取。
    /// **必须与 `LocalPaths.scoped` 同形**（`<key>_<env>`）：dev / prod 分开存，避免串味。
    static var envSuffix: String {
        #if DEBUG
        "dev"
        #else
        "prod"
        #endif
    }

    /// 旧设置页「浏览器内核」的 key。2026-12-06 起 UI 已删，只剩迁移时要清掉的旧值。
    /// 正常构建默认恒为 CEF；WK 只保留自动兜底（PDF / 非 http(s) / CEF 起不来）。
    static var defaultEngineKey: String { "xhan_browser_engine_" + envSuffix }

    /// 默认引擎恒为 CEF。旧 key 不再参与判定，由 `migrateToCEFOnlyIfNeeded()` 清掉。
    static var defaultEngine: BrowserEngine { .cef }

    /// 一次性迁移：清掉旧「默认内核 + 站点偏好 + 换引擎提示计数」，之后全部走 CEF。
    /// 用按环境分开的 flag 保证只跑一次；在 `ContentView.onAppear`（macOS）调用。
    static func migrateToCEFOnlyIfNeeded() {
        let flag = "xhan_engine_cef_only_" + envSuffix
        guard !UserDefaults.standard.bool(forKey: flag) else { return }
        EnginePreferenceStore.reset()
        EngineHintGate.reset()
        UserDefaults.standard.removeObject(forKey: defaultEngineKey)
        UserDefaults.standard.set(true, forKey: flag)
    }

    static func isVideoHost(_ host: String?) -> Bool {
        guard let host = host?.lowercased() else { return false }
        return videoHosts.contains { host == $0 || host.hasSuffix("." + $0) }
    }

    /// 判定顺序（§9.2.2）：
    /// 1 非 http(s) → compat；2 显式指定 → 用它；3 跟 opener；
    /// 4 域名偏好；5 视频白名单 → compat；6 默认引擎。
    ///
    /// - Parameter cefAvailable: CEF 起不来（缺 framework / Initialize 失败）时传 false，整体降级兼容引擎。
    static func resolveEngine(url: URL?,
                              override: BrowserEngine? = nil,
                              openerEngine: BrowserEngine? = nil,
                              cefAvailable: Bool = true) -> BrowserEngine {
        // 1. 本地文件 / PDF / about: 一律兼容引擎（不需要 Chrome 身份，且 CEF 的 PDF 能力未验证）
        let scheme = url?.scheme?.lowercased()
        if let scheme, scheme != "http", scheme != "https" { return .compat }
        if url == nil { return cefAvailable ? defaultEngine : .compat }

        // 2. agent / 用户显式指定
        if let override { return override }
        // 3. popup / window.open 跟 opener（跨引擎会断 window.opener + cookie 域，登录弹窗必挂）
        if let openerEngine { return openerEngine }
        // 4. 域名偏好（仅测试桥 / 旧数据；正常用户已无写入入口）
        if let preferred = EnginePreferenceStore.engine(for: url?.host) { return preferred }
        // 5. 视频站白名单
        if videoWhitelistEnabled, isVideoHost(url?.host) { return .compat }
        // 6. 默认
        if !cefAvailable { return .compat }
        return defaultEngine
    }

    /// 空白 tab 的第一次 http(s) 导航 = 这个 tab 的「创建 URL」（D15 补充规则）。
    ///
    /// 空 tab 建的时候还没有 URL，只能按默认引擎起；用户随后在新标签页点推荐磁贴 / 地址栏输入
    /// 才落到真实站点。不复算的话白名单与域名偏好整条被绕过（小红书落进 CEF）。
    /// 返回 nil = 不动（tab 粘性）；否则返回该换成的引擎。
    ///
    /// - Parameter cefUsable: 主引擎已确认起不来时传 false —— 偏好表里写着 cef 也不能换，
    ///   否则新 tab 会再降级回 compat，来回换。
    static func rerouteTarget(current: BrowserEngine, url: URL, cefUsable: Bool = true) -> BrowserEngine? {
        guard let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https" else { return nil }
        let resolved = resolveEngine(url: url, cefAvailable: cefUsable)
        guard resolved != current else { return nil }
        // 第 4 条（域名偏好）在降级判定之前，可能返回 cef —— 起不来就别换
        if resolved == .cef, !cefUsable { return nil }
        return resolved
    }
}

/// 本地文件导航的一次性闸（每个 WK 页一个实例）。
///
/// 只放行宿主主动发起的 `file://`（地址栏 / 打开文件）。网页里的 `file://` 链接和
/// 302 重定向不能借这个口子探测本地文件；它们继续被 `WKNavigationDelegate` 拦掉。
/// 首个主框架导航判定后无论是否命中都清空，避免指向错误目标的旧授权一直挂着。
struct LocalFileLoadGate {
    private var pendingPath: String?

    mutating func arm(_ url: URL) {
        pendingPath = url.isFileURL ? url.standardizedFileURL.path : nil
    }

    mutating func take(for url: URL) -> Bool {
        defer { pendingPath = nil }
        guard let pending = pendingPath, url.isFileURL else { return false }
        return url.standardizedFileURL.path == pending
    }
}

/// 按 eTLD+1 记住引擎偏好（D15 第 4 条：别烦用户）。
///
/// 2026-12-06 起正常用户已无写入入口（设置页/地址栏开关都删了）；保留给 UI 测试桥
/// (`set_engine`) 与旧数据迁移。`migrateToCEFOnlyIfNeeded()` 会一次性清空。
/// shortcut: 域名归并取"最后两段"，`a.co.uk` / `a.com.cn` 这类会被切开——B5 接偏好 UI 时
/// 若真碰到，再换成公共后缀表；现在没有写入入口（B5 才写），不影响行为。
enum EnginePreferenceStore {
    private static var key: String { "xhan_engine_preferences_" + BrowserEngineRouter.envSuffix }

    static func hostKey(_ host: String?) -> String? {
        guard let host = host?.lowercased(), !host.isEmpty else { return nil }
        let parts = host.split(separator: ".")
        guard parts.count > 2 else { return host }
        return parts.suffix(2).joined(separator: ".")
    }

    static func engine(for host: String?) -> BrowserEngine? {
        guard let k = hostKey(host),
              let raw = (UserDefaults.standard.dictionary(forKey: key) as? [String: String])?[k] else { return nil }
        return BrowserEngine(rawValue: raw)
    }

    /// 清掉全部站点偏好（迁移 / 测试桥）：之后按域名规则 + 默认引擎走。
    static func reset() {
        UserDefaults.standard.removeObject(forKey: key)
    }

    static func setEngine(_ engine: BrowserEngine?, for host: String?) {
        guard let k = hostKey(host) else { return }
        var all = (UserDefaults.standard.dictionary(forKey: key) as? [String: String]) ?? [:]
        if let engine {
            all[k] = engine.rawValue
        } else {
            all.removeValue(forKey: k)
        }
        UserDefaults.standard.set(all, forKey: key)
    }
}

/// 跨引擎提示的频率闸（§9.2.3）：同一 host **24h 内最多提示 2 次**。
///
/// 纯逻辑 + 显式 `now`（可单测）；存储与偏好表同形（按 eTLD+1、带环境后缀）。
/// 只负责"还能不能弹"，弹过之后由调用方 `record`。
enum EngineHintGate {
    static let maxPerWindow = 2
    static let window: TimeInterval = 24 * 3600

    private static var key: String { "xhan_engine_hint_" + BrowserEngineRouter.envSuffix }

    /// host → [上次弹出的 epoch 秒, 窗口内已弹次数]
    private static func load() -> [String: [String: Double]] {
        (UserDefaults.standard.dictionary(forKey: key) as? [String: [String: Double]]) ?? [:]
    }

    private static func count(_ entry: [String: Double]?, now: Date) -> Int {
        guard let last = entry?["t"], now.timeIntervalSince1970 - last < window else { return 0 }
        return Int(entry?["n"] ?? 0)
    }

    /// 现在还能不能对该 host 提示（只读，不记账）
    static func canShow(host: String?, now: Date = Date()) -> Bool {
        guard let k = EnginePreferenceStore.hostKey(host) else { return false }
        return count(load()[k], now: now) < maxPerWindow
    }

    /// 真的弹了才记账（窗口过期自动从 0 计）
    static func record(host: String?, now: Date = Date()) {
        guard let k = EnginePreferenceStore.hostKey(host) else { return }
        var all = load()
        let used = count(all[k], now: now)
        all[k] = ["t": now.timeIntervalSince1970, "n": Double(used + 1)]
        UserDefaults.standard.set(all, forKey: key)
    }

    /// 测试/调试用：清掉全部计数
    static func reset() { UserDefaults.standard.removeObject(forKey: key) }
}

enum BrowserCookieMatching {
    static func matching(_ cookies: [HTTPCookie], for url: URL) -> [HTTPCookie] {
        guard let host = url.host?.lowercased() else { return [] }
        let isHTTPS = url.scheme == "https"
        let requestPath = url.path.isEmpty ? "/" : url.path
        return cookies.filter { c in
            if c.isSecure && !isHTTPS { return false }
            let d = c.domain.lowercased()
            let domain = d.hasPrefix(".") ? String(d.dropFirst()) : d
            guard host == domain || host.hasSuffix("." + domain) else { return false }
            // RFC 6265 §5.1.4：cookie-path 是请求路径的前缀（"/" 恒匹配；其余要求边界是 "/"）
            let p = c.path.isEmpty ? "/" : c.path
            if p == "/" { return true }
            guard requestPath.hasPrefix(p) else { return false }
            return requestPath.count == p.count || p.hasSuffix("/") || requestPath[requestPath.index(requestPath.startIndex, offsetBy: p.count)] == "/"
        }
    }
}
