import SwiftUI
import WebKit

/// 右栏里的 HTML 产物页（Profile v1 运行时沙箱）。
///
/// 安全模型（docs/design/desktop-import/design.md §4.2–4.3）：
/// - canonical HTML 经自定义 scheme（`xhan-artifact://page/index.html`）以 HTTPURLResponse 下发，
///   响应头带硬编码 CSP / sandbox / Permissions-Policy / nosniff / no-store（meta CSP 仍在 HTML 里兜底）。
/// - `allowsContentJavaScript` 仅在 `spec.effectiveJS`（v1 && 全局 allow_scripts && 在线）时为 true；
///   v0 / kill switch / 离线缓存一律 false。
/// - 每个 WebView 独立 nonPersistent 数据存储、空 UserContentController、无 bridge。
/// - 导航守卫只放行初始页面与同文档锚点；新窗口 / 文件选择 / 弹窗 / 媒体权限全部拒绝。
/// - `image:` scheme 只允许本页 `image_ids` 白名单内的图片（再走带 Bearer 的取图缓存）。
///
/// 内存约定：**不要**把这个视图塞进 `RightSidebarTab.content` 的构造参数、也不要进
/// `keptAliveTabIds`——切走即销毁，切回来重新加载。
struct HTMLArtifactView: View {
    let spec: ArtifactRenderSpec
    @State private var loadFailed = false

    var body: some View {
        ZStack {
            // 不透明纸底：别让页面直接压在底图上（docs/bugs/030 那类灰闪）
            Color.white
            ArtifactWebView(spec: spec) { message in
                loadFailed = true
                ToastCenter.shared.show("页面渲染失败：\(message)")
            }
            if loadFailed {
                VStack(spacing: 8) {
                    Image(systemName: "exclamationmark.triangle")
                        .font(.system(size: 28))
                    Text("页面渲染失败")
                        .font(.system(size: 13, weight: .medium))
                }
                .foregroundColor(Color("assistantText").opacity(0.5))
                .allowsHitTesting(false)
            }
        }
        .onChange(of: spec.viewIdentity) { _, _ in loadFailed = false }
    }
}

// MARK: - 自定义 scheme：页面

/// 把规范化 HTML 以 HTTPURLResponse（带硬编码安全头）交给 WebKit。
/// 每个 WebView 一个 handler；stop 之后不能再回调，用 box 记状态。
@MainActor
final class ArtifactPageSchemeHandler: NSObject, WKURLSchemeHandler {
    private let htmlData: Data
    private let effectiveJS: Bool
    private var tasks: [ObjectIdentifier: SchemeTaskBox] = [:]

    init(html: String, effectiveJS: Bool) {
        self.htmlData = Data(html.utf8)
        self.effectiveJS = effectiveJS
        super.init()
    }

    func webView(_ webView: WKWebView, start urlSchemeTask: WKURLSchemeTask) {
        guard let url = urlSchemeTask.request.url, url.scheme?.lowercased() == ArtifactHTMLPolicy.pageScheme else {
            urlSchemeTask.didFailWithError(Self.badRequest)
            return
        }
        let key = ObjectIdentifier(urlSchemeTask)
        let box = SchemeTaskBox()
        tasks[key] = box
        let headers = ArtifactHTMLPolicy.pageResponseHeaders(effectiveJS: effectiveJS)
        let response = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: headers)
            ?? URLResponse(url: url, mimeType: "text/html", expectedContentLength: htmlData.count, textEncodingName: "utf-8")
        urlSchemeTask.didReceive(response)
        urlSchemeTask.didReceive(htmlData)
        urlSchemeTask.didFinish()
        tasks[key] = nil
        _ = box
    }

    func webView(_ webView: WKWebView, stop urlSchemeTask: WKURLSchemeTask) {
        let key = ObjectIdentifier(urlSchemeTask)
        tasks[key]?.stopped = true
        tasks[key] = nil
    }

    private static var badRequest: NSError {
        NSError(domain: "ArtifactPage", code: -1, userInfo: [NSLocalizedDescriptionKey: "非法页面请求"])
    }
}

// MARK: - 导航守卫 / UIDelegate

@MainActor
final class ArtifactNavigationGuard: NSObject, WKNavigationDelegate {
    var onFail: ((String) -> Void)?
    private var policy = ArtifactNavigationPolicy()

    func webView(_ webView: WKWebView,
                 decidePolicyFor navigationAction: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        // 下载 / 新窗口（targetFrame=nil）/ 表单提交以外的任何跨文档导航一律取消
        if navigationAction.shouldPerformDownload || navigationAction.targetFrame == nil {
            decisionHandler(.cancel)
            return
        }
        if policy.allows(navigationAction.request.url) {
            decisionHandler(.allow)
        } else {
            decisionHandler(.cancel)
        }
    }

    func webView(_ webView: WKWebView,
                 decidePolicyFor navigationResponse: WKNavigationResponse,
                 decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
        // 注意：自定义 scheme 的响应在 WKNavigationResponse 里是 NSURLResponse（不是 HTTPURLResponse，
        // 拿不到 statusCode；实测 macOS 27.3 WebKit）。只校验 main-frame、可展示类型、协议 scheme；
        // 响应头（CSP/sandbox/Permissions-Policy）仍由 WKURLSchemeTask 的 HTTPURLResponse 生效。
        guard navigationResponse.isForMainFrame,
              navigationResponse.canShowMIMEType,
              navigationResponse.response.url?.scheme?.lowercased() == ArtifactHTMLPolicy.pageScheme else {
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        let ns = error as NSError
        if ns.code == NSURLErrorCancelled { return }
        onFail?(ns.localizedDescription)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        let ns = error as NSError
        if ns.code == NSURLErrorCancelled { return }
        onFail?(ns.localizedDescription)
    }
}

@MainActor
final class ArtifactUIDelegate: NSObject, WKUIDelegate {
    func webView(_ webView: WKWebView,
                 createWebViewWith configuration: WKWebViewConfiguration,
                 for navigationAction: WKNavigationAction,
                 windowFeatures: WKWindowFeatures) -> WKWebView? {
        nil // 禁止 window.open / target=_blank
    }

    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping () -> Void) {
        completionHandler() // 不弹窗
    }

    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping (Bool) -> Void) {
        completionHandler(false)
    }

    func webView(_ webView: WKWebView, runJavaScriptTextInputPanelWithPrompt prompt: String,
                 defaultText: String?, initiatedByFrame frame: WKFrameInfo,
                 completionHandler: @escaping (String?) -> Void) {
        completionHandler(nil)
    }

    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping ([URL]?) -> Void) {
        completionHandler(nil) // 原生文件选择面板硬拒
    }

    func webView(_ webView: WKWebView, requestMediaCapturePermissionFor origin: WKSecurityOrigin,
                 initiatedByFrame frame: WKFrameInfo, type: WKMediaCaptureType,
                 decisionHandler: @escaping (WKPermissionDecision) -> Void) {
        decisionHandler(.deny)
    }

    #if os(iOS)
    func webView(_ webView: WKWebView, requestDeviceOrientationAndMotionPermissionFor origin: WKSecurityOrigin,
                 initiatedByFrame frame: WKFrameInfo, decisionHandler: @escaping (WKPermissionDecision) -> Void) {
        decisionHandler(.deny)
    }
    #endif
}

// MARK: - WKWebView 包装

private struct ArtifactWebView: View {
    let spec: ArtifactRenderSpec
    let onFail: (String) -> Void

    var body: some View {
        #if os(macOS)
        ArtifactNSView(spec: spec, onFail: onFail).id(spec.viewIdentity)
        #else
        ArtifactUIView(spec: spec, onFail: onFail).id(spec.viewIdentity)
        #endif
    }
}

final class ArtifactCoordinator {
    let spec: ArtifactRenderSpec
    let navigationGuard = ArtifactNavigationGuard()
    let uiDelegate = ArtifactUIDelegate()
    var pageHandler: ArtifactPageSchemeHandler?
    var imageHandler: ArtifactImageSchemeHandler?

    init(spec: ArtifactRenderSpec, onFail: @escaping (String) -> Void) {
        self.spec = spec
        navigationGuard.onFail = onFail
    }
}

@MainActor
func makeArtifactWebView(spec: ArtifactRenderSpec, coordinator: ArtifactCoordinator) -> WKWebView {
    let config = WKWebViewConfiguration()
    // 每个 WebView 独立内存数据存储：跨页/跨实例不残留 cookie/localStorage/IndexedDB
    config.websiteDataStore = .nonPersistent()
    let prefs = WKWebpagePreferences()
    prefs.allowsContentJavaScript = spec.effectiveJS
    config.defaultWebpagePreferences = prefs
    config.preferences.javaScriptCanOpenWindowsAutomatically = false
    // UserContentController 保持空（不注册任何 bridge / message handler）
    let pageHandler = ArtifactPageSchemeHandler(html: spec.html, effectiveJS: spec.effectiveJS)
    coordinator.pageHandler = pageHandler
    config.setURLSchemeHandler(pageHandler, forURLScheme: ArtifactHTMLPolicy.pageScheme)
    let imageHandler = ArtifactImageService.shared.makeHandler(allowedImageIDs: spec.allowedImageIDs)
    coordinator.imageHandler = imageHandler
    config.setURLSchemeHandler(imageHandler, forURLScheme: ArtifactImageSchemeHandler.scheme)

    let webView = WKWebView(frame: .zero, configuration: config)
    webView.navigationDelegate = coordinator.navigationGuard
    webView.uiDelegate = coordinator.uiDelegate
    webView.allowsBackForwardNavigationGestures = false
    #if os(macOS)
    webView.setValue(false, forKey: "drawsBackground")
    webView.allowsMagnification = true
    #else
    webView.allowsLinkPreview = false
    #endif
    // 页面通过自定义 scheme 下发（HTTPURLResponse 头 + 响应字节），不经过网络
    webView.load(URLRequest(url: ArtifactHTMLPolicy.pageURL))
    return webView
}

#if os(macOS)
private struct ArtifactNSView: NSViewRepresentable {
    let spec: ArtifactRenderSpec
    let onFail: (String) -> Void

    func makeCoordinator() -> ArtifactCoordinator { ArtifactCoordinator(spec: spec, onFail: onFail) }

    func makeNSView(context: Context) -> WKWebView {
        makeArtifactWebView(spec: spec, coordinator: context.coordinator)
    }

    func updateNSView(_ webView: WKWebView, context: Context) {
        // 视图以 .id(spec) 标识：spec 变化时 SwiftUI 会重建整个 representable/WebView，
        // 这里不能用旧 config 热改 allowsContentJavaScript/CSP 响应头。
    }

    static func dismantleNSView(_ webView: WKWebView, coordinator: ArtifactCoordinator) {
        webView.stopLoading()
        webView.navigationDelegate = nil
        webView.uiDelegate = nil
    }
}
#else
private struct ArtifactUIView: UIViewRepresentable {
    let spec: ArtifactRenderSpec
    let onFail: (String) -> Void

    func makeCoordinator() -> ArtifactCoordinator { ArtifactCoordinator(spec: spec, onFail: onFail) }

    func makeUIView(context: Context) -> WKWebView {
        makeArtifactWebView(spec: spec, coordinator: context.coordinator)
    }

    func updateUIView(_ webView: WKWebView, context: Context) {}

    static func dismantleUIView(_ webView: WKWebView, coordinator: ArtifactCoordinator) {
        webView.stopLoading()
        webView.navigationDelegate = nil
        webView.uiDelegate = nil
    }
}
#endif

#Preview("页面") {
    let html = ArtifactHTMLPolicy.prepareHTML(
        "<html><body><h1>预览</h1><p>内容</p></body></html>", policyVersion: 1)
    HTMLArtifactView(spec: ArtifactRenderSpec(html: html, policyVersion: 1, effectiveJS: false, imageIDs: []))
        .frame(width: 700, height: 500)
}
