import Foundation
import WebKit

#if os(macOS)
import AppKit
typealias XHPageView = NSView
#else
import UIKit
typealias XHPageView = UIView
#endif

/// 右侧栏浏览器面板依赖的**最小**内核面。
///
/// 刻意只放 UI 真正用到的能力（地址栏 / 前进后退 / 加载态 / 承载视图）。JS 求值、下载、
/// 页内查找、快照这些 WK 语义很重的能力走 `wkWebView` 过渡口：CEF 标签那里拿到 nil，
/// 调用方必须给出明确失败（不许当成空白页静默继续）。CEF 侧的工具接入在 B6/B7。
@MainActor
protocol BrowserPage: AnyObject {
    var engine: BrowserEngine { get }
    /// 无痕会话页：cookie/存储只在内存、不写历史、地址栏不提示历史
    var isIncognito: Bool { get }
    var url: URL? { get }
    var title: String? { get }
    var isLoading: Bool { get }
    var canGoBack: Bool { get }
    var canGoForward: Bool { get }

    /// 承载视图（SwiftUI 用 Representable 挂它）。WK 就是 webView 本身，CEF 是 CEF 挂子视图的容器。
    var hostingView: XHPageView { get }

    /// 过渡口：仅 `compat` 有值。见类型注释。
    var wkWebView: WKWebView? { get }

    /// 任一可视状态变化（url / title / 加载中 / 前进后退）时广播，宿主（面板 / TabSession）各自订阅。
    var stateObservers: BrowserPageState { get }
    /// 主框架加载结束（ok=false 为失败）。CEF 侧没有 delegate，用它对齐 agent open 的等待。
    var onLoadFinish: ((Bool) -> Void)? { get set }

    func load(_ url: URL)
    func loadHTMLString(_ html: String, baseURL: URL?)
    func reload()
    func stopLoading()
    func goBack()
    func goForward()
    /// 回收内核资源（WK 停加载；CEF 走 `CloseBrowser(force_close)`）
    func close()

    /// 页面缩放（1.0 = 100%）。WK 走 `pageZoom`；CEF 走 `SetZoomLevel`（CEF 自己按 origin 记）。
    var zoomScale: Double { get }
    func setZoomScale(_ scale: Double)

    /// 页内查找。WK 同步、CEF 异步；命中数通过 `onFindResult` 回报（-1 = 未知）。
    func find(_ text: String, forward: Bool, matchCase: Bool)
    func stopFinding(clearSelection: Bool)
    var onFindResult: ((Int) -> Void)? { get set }

    /// 与该 URL 相关的 cookie（已按 RFC 6265 域匹配 + secure 过滤）。
    /// 下载 / 原生请求靠它带登录态：WK 走 `HTTPCookieStore`，CEF 走 `CefCookieManager`（两套库互不相通）。
    func cookies(for url: URL) async -> [HTTPCookie]

    /// 是否支持进程内 CDP 通道（仅 CEF；WK compat 走旧 JS 路径）。
    var supportsCDP: Bool { get }
    /// 执行 JS 并取结果（agent 工具的快照/读正文/点击都靠它）。
    /// 返回 JSON 可序列化的对象；`undefined`/`null` 给 `NSNull`。
    /// CEF 走 CDP `Runtime.evaluate` + isolated world（主世界零注入）；WK 走 `WKWebView.evaluateJavaScript`。
    func evaluateJS(_ script: String) async throws -> Any
    /// 经 CEF 进程内 CDP 调一个方法（WK 抛 `.cdpUnsupported`）。返回 CDP result 字典。
    func cdpCall(method: String, params: [String: Any]) async throws -> [String: Any]

    /// 本页视频"播不了"的迹象（`no-h264` / `media-src-unsupported`），nil = 正常。
    /// 只有主引擎（CEF）会报：codec 构建缺 H.264（回退官方包或异常站点）时会静默黑屏。
    var mediaIssueReason: String? { get }
    /// 最近一次主框架加载失败的详情（CEF 是 `net::ERR_*` 原文；WK 的 delegate 自带 error，不用这个）。
    var lastLoadErrorText: String? { get }
}

/// 页面状态的一对多广播（面板要刷新地址栏，TabSession 要更新标题/host，两边都得收）。
@MainActor
final class BrowserPageState {
    private var handlers: [UUID: () -> Void] = [:]

    @discardableResult
    func add(_ handler: @escaping () -> Void) -> UUID {
        let id = UUID()
        handlers[id] = handler
        return id
    }

    func remove(_ id: UUID) { handlers.removeValue(forKey: id) }

    func fire() { for handler in handlers.values { handler() } }
}

// MARK: - 兼容引擎（WKWebView）

@MainActor
final class WKPage: NSObject, BrowserPage {
    let engine: BrowserEngine = .compat
    let webView: WKWebView

    var onLoadFinish: ((Bool) -> Void)?
    let stateObservers = BrowserPageState()
    private var observations: [NSKeyValueObservation] = []
    /// 宿主刚发起的本地文件 load（每个 WK 页一个，见 LocalFileLoadGate）
    private var fileGate = LocalFileLoadGate()

    init(webView: WKWebView) {
        self.webView = webView
        super.init()
        observe(\.url)
        observe(\.title)
        observe(\.isLoading)
        observe(\.canGoBack)
        observe(\.canGoForward)
        observe(\.estimatedProgress)
    }

    private func observe<V>(_ keyPath: KeyPath<WKWebView, V>) {
        observations.append(webView.observe(keyPath, options: [.new]) { [weak self] _, _ in
            // KVO 回调线程不保证主线程
            Task { @MainActor in self?.stateObservers.fire() }
        })
    }

    var hostingView: XHPageView { webView }
    var wkWebView: WKWebView? { webView }
    /// 无痕 tab 用非持久 data store（弹窗继承 opener 的 configuration，自动一致）
    var isIncognito: Bool { !webView.configuration.websiteDataStore.isPersistent }
    var url: URL? { webView.url }
    var title: String? { webView.title }
    var isLoading: Bool { webView.isLoading }
    var canGoBack: Bool { webView.canGoBack }
    var canGoForward: Bool { webView.canGoForward }

    func load(_ url: URL) {
        if url.isFileURL {
            // 本地文件必须走 loadFileURL 才有读权限（URLRequest 会报 "not allowed to read"）；
            // 只授权文件所在目录，本地 HTML 的同目录资源够用，不放大到父目录。
            fileGate.arm(url)
            webView.loadFileURL(url, allowingReadAccessTo: url.deletingLastPathComponent())
        } else {
            webView.load(URLRequest(url: url, timeoutInterval: 15))
        }
    }

    /// 一次性放行：导航 delegate 用它判断这次 file: 是不是宿主刚发起的 load。
    /// 每页一个闸，别的 tab 同步打开文件不会覆盖。
    func takeLocalFileLoad(_ url: URL) -> Bool {
        fileGate.take(for: url)
    }
    func loadHTMLString(_ html: String, baseURL: URL?) { webView.loadHTMLString(html, baseURL: baseURL) }
    func reload() { webView.reload() }
    func stopLoading() { webView.stopLoading() }
    func goBack() { webView.goBack() }
    func goForward() { webView.goForward() }
    func close() { webView.stopLoading() }

    var zoomScale: Double { webView.pageZoom }
    func setZoomScale(_ scale: Double) { webView.pageZoom = scale }

    var onFindResult: ((Int) -> Void)?

    func find(_ text: String, forward: Bool, matchCase: Bool) {
        guard !text.isEmpty else {
            onFindResult?(0)
            return
        }
        let config = WKFindConfiguration()
        config.backwards = !forward
        config.caseSensitive = matchCase
        config.wraps = true
        webView.find(text, configuration: config) { [weak self] result in
            // WKFindResult 只有"命中与否"，没有计数 → 报 1/0
            self?.onFindResult?(result.matchFound ? 1 : 0)
        }
    }

    /// WK 没有 stopFinding，清掉选区即可（与 Safari 退出查找栏的观感一致）
    func stopFinding(clearSelection: Bool) {
        guard clearSelection else { return }
        webView.evaluateJavaScript("window.getSelection().removeAllRanges()", completionHandler: nil)
    }

    var supportsCDP: Bool { false }

    func evaluateJS(_ script: String) async throws -> Any {
        try await webView.evaluateJavaScript(script)
    }

    func cdpCall(method: String, params: [String: Any]) async throws -> [String: Any] {
        throw BrowserControlError.cdpUnsupported
    }

    func cookies(for url: URL) async -> [HTTPCookie] {
        let all = await webView.configuration.websiteDataStore.httpCookieStore.allCookies()
        return BrowserCookieMatching.matching(all, for: url)
    }

    /// 兼容引擎自带完整解码器，不存在"静默播不了"
    var mediaIssueReason: String? { nil }
    var lastLoadErrorText: String? { nil }

    deinit {
        observations.forEach { $0.invalidate() }
    }
}

// MARK: - 主引擎（CEF）

#if os(macOS)
@MainActor
final class CefPage: NSObject, BrowserPage {
    let engine: BrowserEngine = .cef
    let isIncognito: Bool
    private let browserView: XHCefBrowserView
    private var currentURL: URL?
    private var currentTitle: String?
    private lazy var isolatedWorld = CDPIsolatedWorld(transport: CefPageCDPTransport(view: browserView))
    private var focusEmulationDone = false

    var onLoadFinish: ((Bool) -> Void)?
    /// `window.open` / `target=_blank` 的真弹窗（D20）：CEF 已经建好了 popup browser（保留
    /// `window.opener`），交来的是它的宿主视图。宿主必须**同步**把这个视图装进新 tab。
    var onPopupPageRequested: ((XHCefBrowserView, String) -> Void)?
    /// 页面自己 `window.close()` 了：宿主把 tab 关掉（别留一张死页面）
    var onPageClosedExternally: (() -> Void)?
    /// JS 对话框：kind 0=alert / 1=confirm / 2=prompt。reply **必须调一次**（否则页面一直等）。
    var onJSDialog: ((_ kind: Int, _ message: String, _ defaultText: String,
                     _ reply: @escaping (Bool, String?) -> Void) -> Void)?
    /// 用户点击下载：返回落盘路径（nil = 取消）。**必须同步返回**。
    var onDownloadPathRequested: ((_ suggestedName: String, _ url: String) -> String?)?
    /// 下载状态：state 0=下载中 / 1=完成 / 2=已取消
    var onDownloadUpdated: ((_ downloadId: Int64, _ state: Int, _ received: Int64, _ total: Int64,
                             _ fullPath: String, _ url: String) -> Void)?
    /// 右键「用百度搜索选中文字」
    var onContextSearch: ((String) -> Void)?
    /// 媒体检测第 2/3 层 →
    private(set) var mediaIssueReason: String?
    /// 最近一次主框架加载失败的详情（CEF 的 `net::ERR_*` 原文）。`OnLoadError` 先写这里、
    /// 再报 `onLoadFinish(false)`，宿主据此把具体原因拼进错误页。
    private(set) var lastLoadErrorText: String?
    /// 页面正被 CEF 宿主搬到主窗口覆盖层做 HTML5 全屏；SwiftUI 容器此时别把视图抢回来。
    private(set) var isPageFullscreen = false
    let stateObservers = BrowserPageState()

    /// `url == nil` 表示从空白页起（新标签页随后用 loadHTMLString 填）。
    /// 无痕调用方必须先 `XHCefRuntime.beginIncognitoSession()`（见 `TabSession.makePage`）。
    init(url: URL?, incognito: Bool = false) {
        currentURL = url
        isIncognito = incognito
        browserView = XHCefBrowserView(frame: .zero,
                                       urlString: url?.absoluteString ?? "about:blank",
                                       incognito: incognito)
        super.init()
        wireCallbacks()
    }

    /// 弹窗页：浏览器由 CEF 自己创建（只有那样才有真 `window.opener`），这里只接管回调。
    /// **不再调用 `load`**：CEF 建浏览器时已经按 `target_url` 开始加载了。
    init(popupView: XHCefBrowserView, url: URL?) {
        currentURL = url
        // 弹窗的隔离态以 CEF 实际继承的 RequestContext 为准
        isIncognito = popupView.isIncognito
        browserView = popupView
        super.init()
        wireCallbacks()
    }

    private func wireCallbacks() {
        // 这些 block 由 ObjC 侧 RunOnMain 保证在主线程回调
        browserView.titleDidChange = { [weak self] title in
            MainActor.assumeIsolated {
                self?.currentTitle = title
                self?.stateObservers.fire()
            }
        }
        browserView.urlDidChange = { [weak self] urlString in
            MainActor.assumeIsolated {
                guard let self else { return }
                let next = URL(string: urlString)
                // 换站/换页后旧的"视频播不了"结论不再适用（提示条按 host 收，这里清结论）
                if next?.host != self.currentURL?.host { self.mediaIssueReason = nil }
                if next != self.currentURL { self.isolatedWorld.invalidate() }
                self.currentURL = next
                self.stateObservers.fire()
            }
        }
        browserView.stateDidChange = { [weak self] in
            MainActor.assumeIsolated { self?.stateObservers.fire() }
        }
        browserView.loadDidFinish = { [weak self] ok in
            MainActor.assumeIsolated {
                if ok { self?.lastLoadErrorText = nil }
                // 主框架导航/重载：isolated world 的 executionContextId 作废，下次求值重建
                self?.isolatedWorld.invalidate()
                self?.onLoadFinish?(ok)
            }
        }
        // 先于 loadDidFinish(NO) 到达；只记详情，失败收口仍走 loadDidFinish 那条既有链路
        browserView.loadDidFail = { [weak self] code, text, _ in
            MainActor.assumeIsolated {
                self?.lastLoadErrorText = text.isEmpty ? "错误码 \(code)" : text
            }
        }
        browserView.popupPageRequested = { [weak self] popupView, urlString in
            MainActor.assumeIsolated { self?.onPopupPageRequested?(popupView, urlString) }
        }
        browserView.pageClosedExternally = { [weak self] in
            MainActor.assumeIsolated { self?.onPageClosedExternally?() }
        }
        browserView.findResultCount = { [weak self] count in
            MainActor.assumeIsolated { self?.onFindResult?(Int(count)) }
        }
        browserView.jsDialogRequested = { [weak self] kind, message, defaultText, reply in
            MainActor.assumeIsolated {
                guard let self, let handler = self.onJSDialog else {
                    reply(false, nil)   // 没接线：按"取消"放行，绝不能让页面干等
                    return
                }
                handler(Int(kind), message, defaultText) { ok, text in reply(ok, text) }
            }
        }
        browserView.downloadPathRequested = { [weak self] suggestedName, urlString in
            MainActor.assumeIsolated {
                self?.onDownloadPathRequested?(suggestedName, urlString)
            }
        }
        browserView.downloadUpdated = { [weak self] downloadId, state, received, total, fullPath, urlString in
            MainActor.assumeIsolated {
                self?.onDownloadUpdated?(downloadId, Int(state), received, total, fullPath, urlString)
            }
        }
        browserView.contextSearchRequested = { [weak self] text in
            MainActor.assumeIsolated { self?.onContextSearch?(text) }
        }
        browserView.mediaIssueReported = { [weak self] reason in
            MainActor.assumeIsolated {
                guard let self, self.mediaIssueReason != reason else { return }
                self.mediaIssueReason = reason
                self.stateObservers.fire()
            }
        }
        browserView.fullscreenDidChange = { [weak self] fullscreen in
            MainActor.assumeIsolated {
                guard let self else { return }
                self.isPageFullscreen = fullscreen
                self.stateObservers.fire()
            }
        }
    }

    var hostingView: XHPageView { browserView }
    var wkWebView: WKWebView? { nil }
    var url: URL? { currentURL }
    var title: String? { currentTitle }
    var isLoading: Bool { browserView.isLoading }
    var canGoBack: Bool { browserView.canGoBack }
    var canGoForward: Bool { browserView.canGoForward }

    func load(_ url: URL) {
        currentURL = url
        lastLoadErrorText = nil
        browserView.loadURLString(url.absoluteString)
    }
    func loadHTMLString(_ html: String, baseURL: URL?) {
        lastLoadErrorText = nil
        browserView.loadHTMLString(html)
    }
    func reload() { browserView.reload() }
    func stopLoading() { browserView.stopLoading() }
    func goBack() { browserView.goBack() }
    func goForward() { browserView.goForward() }
    func close() { browserView.closeBrowser() }

    var zoomScale: Double { browserView.zoomScale }
    func setZoomScale(_ scale: Double) { browserView.setZoomScale(scale) }

    var onFindResult: ((Int) -> Void)?

    func find(_ text: String, forward: Bool, matchCase: Bool) {
        // ObjC 的 findString:forward:matchCase: 在 Swift 侧被自动改名为 find(_:forward:matchCase:)
        browserView.find(text, forward: forward, matchCase: matchCase)
    }

    func stopFinding(clearSelection: Bool) {
        browserView.stopFinding(clearSelection)
    }

    /// 取消进行中的下载（store 的「取消」按钮 → 这里 → CEF）
    func cancelDownload(_ downloadId: Int64) {
        browserView.cancelDownload(downloadId)
    }

    var supportsCDP: Bool { true }

    func evaluateJS(_ script: String) async throws -> Any {
        try await isolatedWorld.evaluate(script)
    }

    func cdpCall(method: String, params: [String: Any]) async throws -> [String: Any] {
        try await cefDevToolsCall(browserView, method: method, params: params)
    }

    /// 后台 agent 标签（parked / 工作区）补 `document.hasFocus()`：不改标签承载架构，用户标签不调用。
    func enableBackgroundFocusEmulation() async throws {
        guard !focusEmulationDone else { return }
        _ = try await cdpCall(method: "Emulation.setFocusEmulationEnabled",
                              params: CDPParams.setFocusEmulationEnabled(true))
        focusEmulationDone = true
    }

    /// CEF 的 cookie 在自己的库里（`CefCookieManager`），WK 的 `HTTPCookieStore` 取不到。
    func cookies(for url: URL) async -> [HTTPCookie] {
        let raw = await withCheckedContinuation { (cont: CheckedContinuation<[[String: Any]], Never>) in
            browserView.cookies(forURLString: url.absoluteString) { dicts in
                cont.resume(returning: dicts)
            }
        }
        let cookies: [HTTPCookie] = raw.compactMap { item in
            var props: [HTTPCookiePropertyKey: Any] = [
                .name: item["name"] as? String ?? "",
                .value: item["value"] as? String ?? "",
            ]
            guard let name = props[.name] as? String, !name.isEmpty else { return nil }
            if let domain = item["domain"] as? String, !domain.isEmpty { props[.domain] = domain }
            // CEF 偶尔给空 path；HTTPCookie 不接受空 path（会返回 nil）
            let path = item["path"] as? String
            props[.path] = (path?.isEmpty == false) ? path! : "/"
            // NSNumber → Bool 的宽松桥接不可靠；Secure 判错的方向是"把 Secure cookie 发到 http"（安全侧）
            if (item["secure"] as? NSNumber)?.boolValue == true { props[.secure] = "TRUE" }
            guard let cookie = HTTPCookie(properties: props) else {
                LogBuffer.shared.diag("[Browser] CEF cookie 转 HTTPCookie 失败 domain=\(props[.domain] as? String ?? "nil") name=\(name)")
                return nil
            }
            return cookie
        }
        return BrowserCookieMatching.matching(cookies, for: url)
    }
}

/// 把 ObjC `devToolsCallMethod:paramsJSON:completion:` 包成 async 的 CDP 调用：
/// 成功解析 CDP result JSON 字典；ObjC 侧报错明确抛出，不静默吞。
private func cefDevToolsCall(_ view: XHCefBrowserView,
                             method: String,
                             params: [String: Any]) async throws -> [String: Any] {
    let paramsJSON: String
    if params.isEmpty {
        paramsJSON = ""
    } else {
        guard JSONSerialization.isValidJSONObject(params),
              let data = try? JSONSerialization.data(withJSONObject: params),
              let text = String(data: data, encoding: .utf8) else {
            throw BrowserControlError.invalidParams("params 不是合法 JSON 对象")
        }
        paramsJSON = text
    }
    let resultJSON: String? = try await withCheckedThrowingContinuation { continuation in
        view.devToolsCallMethod(method, paramsJSON: paramsJSON) { result, error in
            if let error {
                continuation.resume(throwing: BrowserControlError.cdpError(error))
            } else {
                continuation.resume(returning: result)
            }
        }
    }
    return try CDPResponseParser.parseEnvelope(resultJSON: resultJSON, error: nil)
}

private final class CefPageCDPTransport: BrowserCDPTransport {
    private let view: XHCefBrowserView

    init(view: XHCefBrowserView) {
        self.view = view
    }

    func cdpCall(method: String, params: [String: Any]) async throws -> [String: Any] {
        try await cefDevToolsCall(view, method: method, params: params)
    }
}
#endif
