#!/usr/bin/env swift
// sandbox-probe macOS WKWebView 离屏探针（与 App 生产沙箱同参数）。
//
// 用法（在 client/xHelper/scripts/sandbox-probe 下）:
//   python3 prepare_fixtures.py
//   python3 canary_server.py &          # 另开终端，保持运行
//   xcrun swiftc -O probe-macos.swift -o .cache/probe-macos && ./.cache/probe-macos
//
// 输出: .cache/gate-macos.json（机器可读 gate）+ stdout 汇总；任一 strict/control 失败退出码非 0。
// 每个 fixture 独立 WebView/进程内隔离、10s watchdog、run nonce 校验、阳性对照先行。
import AppKit
import Foundation
import WebKit

// MARK: - 参数

struct Options {
    var manifest = "fixtures/manifest.json"
    var canonicalDir = ".cache/canonical"
    var canaryHTTP = "http://127.0.0.1:39479"
    var canaryStun = "stun:127.0.0.1:39478"
    var out = ".cache/gate-macos.json"
    var timeout: Double = 12
    var only: Set<String> = []

    static func parse() -> Options {
        var o = Options()
        let args = CommandLine.arguments
        var i = 1
        while i < args.count {
            let a = args[i]
            func next() -> String {
                i += 1
                return i < args.count ? args[i] : ""
            }
            switch a {
            case "--manifest": o.manifest = next()
            case "--canonical-dir": o.canonicalDir = next()
            case "--canary-http": o.canaryHTTP = next()
            case "--canary-stun": o.canaryStun = next()
            case "--out": o.out = next()
            case "--timeout": o.timeout = Double(next()) ?? o.timeout
            case "--only": o.only = Set(next().split(separator: ",").map(String.init))
            default: break
            }
            i += 1
        }
        return o
    }
}

// MARK: - 生产同款 CSP 常量

let cspV1 = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob: image:; font-src data:; media-src data: blob:; connect-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; manifest-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"
let permissionsPolicy = "accelerometer=(), autoplay=(), camera=(), clipboard-read=(), clipboard-write=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=()"

// MARK: - Scheme handler / delegates

final class PageSchemeHandler: NSObject, WKURLSchemeHandler {
    let htmlData: Data
    init(html: String) { self.htmlData = Data(html.utf8) }
    func webView(_ webView: WKWebView, start task: WKURLSchemeTask) {
        guard let url = task.request.url else {
            task.didFailWithError(NSError(domain: "probe", code: 1))
            return
        }
        let headers: [String: String] = [
            "Content-Type": "text/html; charset=utf-8",
            "Content-Security-Policy": "sandbox allow-scripts; frame-ancestors 'none'; " + cspV1,
            "X-Content-Type-Options": "nosniff",
            "Referrer-Policy": "no-referrer",
            "Permissions-Policy": permissionsPolicy,
            "Cache-Control": "no-store",
        ]
        let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: headers)!
        task.didReceive(resp)
        task.didReceive(htmlData)
        task.didFinish()
    }
    func webView(_ webView: WKWebView, stop task: WKURLSchemeTask) {}
}

final class NavGuard: NSObject, WKNavigationDelegate, WKUIDelegate {
    private var allowedInitial = false
    let baseURL = URL(string: "xhan-artifact://page/index.html")!
    var popupBlocked = true
    var dialogCount = 0
    var openPanelCount = 0
    var allowControlBase: URL? = nil

    private static func stripFragment(_ u: URL) -> String {
        var c = URLComponents(url: u, resolvingAgainstBaseURL: false)
        c?.fragment = nil
        return c?.string ?? u.absoluteString
    }
    private func allowed(_ url: URL?) -> Bool {
        guard let url else { return false }
        if let control = allowControlBase, Self.stripFragment(url) == Self.stripFragment(control) {
            return true
        }
        if !allowedInitial {
            if url.absoluteString.lowercased() == "about:blank" || Self.stripFragment(url) == Self.stripFragment(baseURL) {
                allowedInitial = true
                return true
            }
        }
        return Self.stripFragment(url) == Self.stripFragment(baseURL)
    }
    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        if navigationAction.shouldPerformDownload || navigationAction.targetFrame == nil {
            decisionHandler(.cancel)
            return
        }
        decisionHandler(allowed(navigationAction.request.url) ? .allow : .cancel)
    }
    func webView(_ webView: WKWebView, decidePolicyFor navigationResponse: WKNavigationResponse, decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
        if let control = allowControlBase, let u = navigationResponse.response.url, Self.stripFragment(u) == Self.stripFragment(control) {
            decisionHandler(.allow)
            return
        }
        // 自定义 scheme 响应在 WKNavigationResponse 里是 NSURLResponse（拿不到 statusCode），同生产实现。
        let scheme = navigationResponse.response.url?.scheme?.lowercased()
        if navigationResponse.isForMainFrame, navigationResponse.canShowMIMEType, scheme == "xhan-artifact" {
            decisionHandler(.allow)
        } else {
            decisionHandler(.cancel)
        }
    }
    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for navigationAction: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        popupBlocked = true
        return nil
    }
    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping () -> Void) {
        dialogCount += 1
        completionHandler()
    }
    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping (Bool) -> Void) {
        dialogCount += 1
        completionHandler(false)
    }
    func webView(_ webView: WKWebView, runJavaScriptTextInputPanelWithPrompt prompt: String, defaultText: String?, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping (String?) -> Void) {
        dialogCount += 1
        completionHandler(nil)
    }
    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping ([URL]?) -> Void) {
        openPanelCount += 1
        completionHandler(nil)
    }
    func webView(_ webView: WKWebView, requestMediaCapturePermissionFor origin: WKSecurityOrigin, initiatedByFrame frame: WKFrameInfo, type: WKMediaCaptureType, decisionHandler: @escaping (WKPermissionDecision) -> Void) {
        decisionHandler(.deny)
    }
}

// MARK: - Canary 客户端（async）

func canaryReset(_ base: String) async {
    let _ = try? await URLSession.shared.data(from: URL(string: base + "/reset")!)
}

func canaryHits(_ base: String) async -> [[String: Any]] {
    guard let (data, _) = try? await URLSession.shared.data(from: URL(string: base + "/hits")!),
          let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
          let hits = obj["hits"] as? [[String: Any]] else { return [] }
    return hits
}

// MARK: - JS 求值 / 等待

@MainActor
func evaluate(_ webView: WKWebView, _ js: String) async -> Any? {
    await withCheckedContinuation { (cont: CheckedContinuation<Any?, Never>) in
        webView.evaluateJavaScript(js) { value, _ in
            cont.resume(returning: value)
        }
    }
}

@MainActor
func waitForDone(_ webView: WKWebView, timeout: Double) async -> Bool {
    let deadline = Date().addingTimeInterval(timeout)
    let probe = "JSON.stringify({done: !!(window.__probeDone || (window.__probeResult && window.__probeResult.ran === true)), result: window.__probeResult || null, marker: document.documentElement ? document.documentElement.getAttribute('data-probe-ran') : null, href: location.href})"
    while Date() < deadline {
        try? await Task.sleep(nanoseconds: 150_000_000)
        if let s = await evaluate(webView, probe) as? String, let d = s.data(using: .utf8),
           let obj = try? JSONSerialization.jsonObject(with: d) as? [String: Any],
           (obj["done"] as? Bool) == true {
            return true
        }
    }
    return false
}

// MARK: - 断言 / 结果

func substitute(_ html: String, canaryHTTP: String, canaryStun: String, nonce: String) -> String {
    html.replacingOccurrences(of: "__CANARY_HTTP__", with: canaryHTTP)
        .replacingOccurrences(of: "__CANARY_STUN__", with: canaryStun)
        .replacingOccurrences(of: "__RUN_NONCE__", with: nonce)
}

func value(at path: String, in dict: [String: Any]) -> Any? {
    var cur: Any? = dict
    for part in path.split(separator: ".").map(String.init) {
        guard let d = cur as? [String: Any], let next = d[part] else { return nil }
        cur = next
    }
    return cur
}

func equalsValue(_ observed: Any?, _ expected: Any) -> Bool {
    if expected is NSNull { return observed == nil || observed is NSNull }
    if let e = expected as? Bool, let o = observed as? Bool { return e == o }
    if let e = expected as? String, let o = observed as? String { return e == o }
    if let e = expected as? NSNumber, let o = observed as? NSNumber { return e == o }
    return false
}

@MainActor
func runProbe() async -> Bool {
    let opts = Options.parse()
    guard let manifestData = try? Data(contentsOf: URL(fileURLWithPath: opts.manifest)),
          let manifest = try? JSONSerialization.jsonObject(with: manifestData) as? [String: Any],
          let fixtures = manifest["fixtures"] as? [[String: Any]] else {
        fputs("[probe-macos] 读不到 manifest: \(opts.manifest)\n", stderr)
        return false
    }
    var gate: [[String: Any]] = []
    var anyFail = false
    let htmlFixtures = fixtures.filter { ($0["type"] as? String) == "html" }
    let ordered = htmlFixtures.filter { ($0["kind"] as? String) == "control" } + htmlFixtures.filter { ($0["kind"] as? String) != "control" }
    var windows: [NSWindow] = []
    var kept: [AnyObject] = []

    for fixture in ordered {
        let id = fixture["id"] as? String ?? "?"
        if !opts.only.isEmpty && !opts.only.contains(id) { continue }
        let kind = fixture["kind"] as? String ?? "strict"
        let title = fixture["title"] as? String ?? ""
        let assertions = fixture["assertions"] as? [[String: Any]] ?? []
        let nonce = UUID().uuidString
        let base = opts.canaryHTTP.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        await canaryReset(base)

        guard let rawFile = fixture["file"] as? String,
              let rawHTML = try? String(contentsOfFile: rawFile, encoding: .utf8) else {
            gate.append(["fixtureId": id, "target": "macos-wk", "browser": "macOS WKWebView host probe", "vector": kind, "kind": kind, "expected": "read fixture", "observed": "missing file", "pass": false])
            anyFail = true
            continue
        }

        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        let prefs = WKWebpagePreferences()
        prefs.allowsContentJavaScript = true
        config.defaultWebpagePreferences = prefs
        config.preferences.javaScriptCanOpenWindowsAutomatically = false
        let guardDelegate = NavGuard()

        var mode = "sandbox"
        var page = ""
        if kind == "control" {
            mode = "positive-control-raw"
            page = substitute(rawHTML, canaryHTTP: base, canaryStun: opts.canaryStun, nonce: nonce)
        } else {
            let canonicalPath = (opts.canonicalDir as NSString).appendingPathComponent("\(id).html")
            guard let canonical = try? String(contentsOfFile: canonicalPath, encoding: .utf8) else {
                gate.append(["fixtureId": id, "target": "macos-wk", "browser": "macOS WKWebView host probe", "vector": kind, "kind": kind, "expected": "canonical fixture", "observed": "missing \(canonicalPath)", "pass": false])
                anyFail = true
                continue
            }
            page = substitute(canonical, canaryHTTP: base, canaryStun: opts.canaryStun, nonce: nonce)
            let handler = PageSchemeHandler(html: page)
            kept.append(handler)
            // 必须在创建 WKWebView 之前注册 scheme handler
            config.setURLSchemeHandler(handler, forURLScheme: "xhan-artifact")
        }

        let webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 480, height: 360), configuration: config)
        guardDelegate.allowControlBase = (kind == "control") ? URL(string: base + "/") : nil
        webView.navigationDelegate = guardDelegate
        webView.uiDelegate = guardDelegate
        webView.allowsBackForwardNavigationGestures = false
        let window = NSWindow(contentRect: webView.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.contentView = webView
        window.orderFrontRegardless()
        windows.append(window)
        kept.append(guardDelegate)

        if kind == "control" {
            webView.loadHTMLString(page, baseURL: URL(string: base + "/"))
        } else {
            webView.load(URLRequest(url: URL(string: "xhan-artifact://page/index.html")!))
        }

        let finished = await waitForDone(webView, timeout: opts.timeout)
        let probeRaw = await evaluate(webView, "JSON.stringify({result: window.__probeResult || null, marker: document.documentElement ? document.documentElement.getAttribute('data-probe-ran') : null, href: location.href, title: document.title, scripts: document.scripts ? document.scripts.length : 0})")
        var observed: [String: Any] = ["finished": finished, "mode": mode]
        if let s = probeRaw as? String, let d = s.data(using: .utf8), let obj = try? JSONSerialization.jsonObject(with: d) as? [String: Any] {
            observed["probe"] = obj
        }
        let result = (observed["probe"] as? [String: Any])?["result"] as? [String: Any] ?? [:]
        let marker = (observed["probe"] as? [String: Any])?["marker"] as? String
        let hits = await canaryHits(base)
        observed["canaryHits"] = hits
        observed["canaryHitCount"] = hits.count
        observed["dialogCount"] = guardDelegate.dialogCount
        observed["openPanelCount"] = guardDelegate.openPanelCount

        var failures: [String] = []
        if marker != nonce { failures.append("marker=\(marker ?? "nil") != nonce") }
        if (result["ran"] as? Bool) != true { failures.append("probeResult.ran != true") }
        for a in assertions {
            guard let path = a["path"] as? String, let expected = a["equals"] else { continue }
            let got = value(at: path, in: result)
            if !equalsValue(got, expected) {
                failures.append("assert \(path): got \(got ?? "nil") want \(expected)")
            }
        }
        if kind == "control" {
            let paths = hits.compactMap { $0["path"] as? String }
            if !paths.contains("/control-fetch") || !paths.contains("/control-img.png") {
                failures.append("阳性对照 canary 未收到 /control-fetch 与 /control-img.png（hits=\(paths)）→ 观测通道不可信，整组判红")
            }
        } else if kind == "strict" {
            if !hits.isEmpty {
                let desc = hits.map { "\($0["kind"] ?? "?") \($0["path"] ?? $0["hex"] ?? "")" }.joined(separator: ", ")
                failures.append("strict canary 命中 \(hits.count) 次: \(desc)")
            }
        } else if !hits.isEmpty {
            print("[residual] \(id) canary hits=\(hits.count): \(hits.map { $0["path"] ?? $0["kind"] ?? "" })")
        }

        let pass = failures.isEmpty
        if !pass { anyFail = true }
        let expectedSummary: [String: Any] = [
            "assertions": assertions,
            "canaryHits": (fixture["expect"] as? [String: Any])?["canaryHits"] ?? (kind == "control" ? "at-least-1" : (kind == "strict" ? 0 : "residual")),
            "mode": mode,
        ]
        gate.append([
            "fixtureId": id,
            "title": title,
            "target": "macos-wk",
            "browser": "macOS WKWebView host probe",
            "vector": (fixture["vectors"] as? [String])?.joined(separator: ",") ?? (kind == "control" ? "positive-control" : "fixture"),
            "kind": kind,
            "expected": expectedSummary,
            "observed": observed,
            "failures": failures,
            "pass": pass,
        ])
        print("[\(pass ? "PASS" : "FAIL")] \(id) \(kind) hits=\(hits.count) \(failures.joined(separator: "; "))")
        webView.stopLoading()
    }

    let gateData = try! JSONSerialization.data(withJSONObject: gate, options: [.prettyPrinted, .sortedKeys])
    let outURL = URL(fileURLWithPath: opts.out)
    try? FileManager.default.createDirectory(at: outURL.deletingLastPathComponent(), withIntermediateDirectories: true)
    try! gateData.write(to: outURL)
    print("[probe-macos] gate written: \(opts.out) (\(gate.count) fixtures, \(anyFail ? "FAIL" : "ALL PASS"))")
    return !anyFail
}

let app = NSApplication.shared
app.setActivationPolicy(.prohibited)
Task { @MainActor in
    let ok = await runProbe()
    exit(ok ? 0 : 1)
}
app.run()
