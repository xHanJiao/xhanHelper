#if DEBUG && os(iOS)
import Combine
import SwiftUI
import UIKit
import WebKit

/// iOS DEBUG-only 沙箱探针入口（docs/design/desktop-import/test-cases.md §0.9 / §5 WK-*）。
///
/// 启动方式：
///  - Xcode Scheme → Arguments：`-XHanSandboxProbe`（显示探针页，可在页面里填 canary 地址）
///    或 `-XHanSandboxProbe -XHanSandboxProbeURL http://<Mac局域网IP>:39479`
///  - 或在 Scheme → Environment Variables 加 `XHAN_SANDBOX_PROBE=1`、`XHAN_SANDBOX_PROBE_URL=http://<MacIP>:39479`
///
/// 前提：Mac 上已运行 `client/xHelper/scripts/sandbox-probe/canary_server.py --public-url http://<MacIP>:39479`
/// 且已跑过 `prepare_fixtures.py`。探针复用生产 `HTMLArtifactPolicy` / `makeArtifactWebView`
/// （自定义 scheme + HTTPURLResponse 安全头 + nonPersistent + 空 UserContentController + 导航/UIDelegate 拦截）。
/// 输出逐条 PASS/FAIL + JSON，可复制/分享给 canary 侧核对；任一条 strict/control 失败不通过。
enum SandboxProbeConfiguration {
    static var isRequested: Bool {
        if ProcessInfo.processInfo.arguments.contains("-XHanSandboxProbe") { return true }
        return ProcessInfo.processInfo.environment["XHAN_SANDBOX_PROBE"] == "1"
    }

    static var defaultBaseURL: String {
        if let env = ProcessInfo.processInfo.environment["XHAN_SANDBOX_PROBE_URL"], !env.isEmpty { return env }
        let args = ProcessInfo.processInfo.arguments
        if let i = args.firstIndex(of: "-XHanSandboxProbeURL"), i + 1 < args.count { return args[i + 1] }
        return UserDefaults.standard.string(forKey: "XHanSandboxProbeURL") ?? "http://127.0.0.1:39479"
    }
}

/// 阳性对照用的宽松导航代理：放行主框架加载（对照组刻意不带 CSP/sandbox）。
final class SandboxProbePlainNavDelegate: NSObject, WKNavigationDelegate {
    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        if navigationAction.targetFrame == nil || navigationAction.shouldPerformDownload {
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }
}

@MainActor
final class SandboxProbeModel: ObservableObject {
    @Published var baseURL: String = SandboxProbeConfiguration.defaultBaseURL
    @Published private(set) var running = false
    @Published private(set) var lines: [String] = []
    @Published private(set) var gateJSON = ""
    @Published private(set) var progress = ""

    private var windows: [UIWindow] = []
    private var kept: [AnyObject] = []

    func run() async {
        guard !running else { return }
        running = true
        lines = []
        gateJSON = ""
        defer { running = false }
        let base = baseURL.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        let manifestURL = URL(string: base + "/manifest.json")!
        guard let (manifestData, _) = try? await URLSession.shared.data(from: manifestURL),
              let manifest = try? JSONSerialization.jsonObject(with: manifestData) as? [String: Any],
              let fixtures = manifest["fixtures"] as? [[String: Any]] else {
            lines.append("FAIL 读不到 manifest: \(manifestURL.absoluteString)")
            return
        }
        let htmlFixtures = fixtures.filter { ($0["type"] as? String) == "html" }
        let ordered = htmlFixtures.filter { ($0["kind"] as? String) == "control" }
            + htmlFixtures.filter { ($0["kind"] as? String) != "control" }
        var gate: [[String: Any]] = []
        var anyFail = false
        for (idx, fixture) in ordered.enumerated() {
            let id = fixture["id"] as? String ?? "?"
            let kind = fixture["kind"] as? String ?? "strict"
            progress = "运行 \(idx + 1)/\(ordered.count): \(id)"
            let result = await runFixture(fixture, base: base)
            if let pass = result["pass"] as? Bool, !pass { anyFail = true }
            gate.append(result)
            let mark = (result["pass"] as? Bool) == true ? "PASS" : "FAIL"
            let failures = (result["failures"] as? [String]) ?? []
            lines.append("\(mark) \(id) \(kind) \(failures.joined(separator: "; "))")
            print("[SandboxProbe] \(mark) \(id) \(kind) \(failures.joined(separator: "; "))")
        }
        progress = anyFail ? "有失败项（不通过）" : "全部通过"
        if let data = try? JSONSerialization.data(withJSONObject: gate, options: [.prettyPrinted, .sortedKeys]),
           let s = String(data: data, encoding: .utf8) {
            gateJSON = s
            let out = URL(fileURLWithPath: NSTemporaryDirectory()).appendingPathComponent("gate-ios-wk.json")
            try? data.write(to: out)
            lines.append("gate: \(out.path)")
        }
    }

    func copyGate() {
        UIPasteboard.general.string = gateJSON
    }

    private func canaryReset(_ base: String) async {
        _ = try? await URLSession.shared.data(from: URL(string: base + "/reset")!)
    }

    private func canaryHits(_ base: String) async -> [[String: Any]] {
        guard let (data, _) = try? await URLSession.shared.data(from: URL(string: base + "/hits")!),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let hits = obj["hits"] as? [[String: Any]] else { return [] }
        return hits
    }

    private func evaluate(_ webView: WKWebView, _ js: String) async -> Any? {
        await withCheckedContinuation { (cont: CheckedContinuation<Any?, Never>) in
            webView.evaluateJavaScript(js) { value, _ in
                cont.resume(returning: value)
            }
        }
    }

    private func waitForDone(_ webView: WKWebView, timeout: Double) async -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        let probe = "JSON.stringify({done: !!(window.__probeDone || (window.__probeResult && window.__probeResult.ran === true)), result: window.__probeResult || null, marker: document.documentElement ? document.documentElement.getAttribute('data-probe-ran') : null, href: location.href, origin: String(window.origin)})"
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

    private func value(at path: String, in dict: [String: Any]) -> Any? {
        var cur: Any? = dict
        for part in path.split(separator: ".").map(String.init) {
            guard let d = cur as? [String: Any], let next = d[part] else { return nil }
            cur = next
        }
        return cur
    }

    private func equalsValue(_ observed: Any?, _ expected: Any) -> Bool {
        if expected is NSNull { return observed == nil || observed is NSNull }
        if let e = expected as? Bool, let o = observed as? Bool { return e == o }
        if let e = expected as? String, let o = observed as? String { return e == o }
        if let e = expected as? NSNumber, let o = observed as? NSNumber { return e == o }
        return false
    }

    private func makeHiddenWindow(webView: WKWebView) -> UIWindow {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 480, height: 360))
        window.windowLevel = UIWindow.Level(rawValue: -1)
        let vc = UIViewController()
        vc.view.backgroundColor = .clear
        vc.view.addSubview(webView)
        webView.frame = vc.view.bounds
        webView.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        window.rootViewController = vc
        window.isHidden = false
        return window
    }

    private func runFixture(_ fixture: [String: Any], base: String) async -> [String: Any] {
        let id = fixture["id"] as? String ?? "?"
        let kind = fixture["kind"] as? String ?? "strict"
        let assertions = fixture["assertions"] as? [[String: Any]] ?? []
        let nonce = "ios-\(id)-\(UUID().uuidString)"
        await canaryReset(base)
        var observed: [String: Any] = [:]
        var failures: [String] = []
        let mode = kind == "control" ? "positive-control-raw" : "sandbox"
        observed["mode"] = mode

        let path = kind == "control"
            ? "/fixture/00-positive-control.html?nonce=\(nonce)"
            : "/canonical/\(id).html?nonce=\(nonce)"
        guard let url = URL(string: base + path) else {
            return ["fixtureId": id, "kind": kind, "target": "ios-wk", "observed": observed, "failures": ["bad url"], "pass": false]
        }
        guard let (htmlData, _) = try? await URLSession.shared.data(from: url),
              let html = String(data: htmlData, encoding: .utf8) else {
            return ["fixtureId": id, "kind": kind, "target": "ios-wk", "observed": observed, "failures": ["拉取 fixture 失败: \(url.absoluteString)"], "pass": false]
        }

        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        let prefs = WKWebpagePreferences()
        prefs.allowsContentJavaScript = true
        config.defaultWebpagePreferences = prefs
        config.preferences.javaScriptCanOpenWindowsAutomatically = false
        var webView: WKWebView
        if kind == "control" {
            // 阳性对照：不走生产 scheme/CSP，直接 WKWebView 加载 canary 页面
            let guardDelegate = SandboxProbePlainNavDelegate()
            let uiDelegate = ArtifactUIDelegate()
            webView = WKWebView(frame: .zero, configuration: config)
            webView.navigationDelegate = guardDelegate
            webView.uiDelegate = uiDelegate
            kept.append(guardDelegate)
            kept.append(uiDelegate)
            webView.loadHTMLString(html, baseURL: URL(string: base + "/"))
        } else {
            let spec = ArtifactRenderSpec(html: html, policyVersion: 1, effectiveJS: true, imageIDs: [])
            let coordinator = ArtifactCoordinator(spec: spec, onFail: { _ in })
            kept.append(coordinator)
            // 生产同款：自定义 scheme + 安全头 + nonPersistent + 空 UserContentController + 导航/UIDelegate
            webView = makeArtifactWebView(spec: spec, coordinator: coordinator)
            webView.navigationDelegate = coordinator.navigationGuard
            webView.uiDelegate = coordinator.uiDelegate
        }
        let window = makeHiddenWindow(webView: webView)
        windows.append(window)

        let finished = await waitForDone(webView, timeout: 12)
        let probeRaw = await evaluate(webView, "JSON.stringify({result: window.__probeResult || null, marker: document.documentElement ? document.documentElement.getAttribute('data-probe-ran') : null, href: location.href, origin: String(window.origin), title: document.title})")
        var probe: [String: Any] = [:]
        if let s = probeRaw as? String, let d = s.data(using: .utf8),
           let obj = try? JSONSerialization.jsonObject(with: d) as? [String: Any] {
            probe = obj
        }
        observed["finished"] = finished
        observed["probe"] = probe
        let result = probe["result"] as? [String: Any] ?? [:]
        let marker = probe["marker"] as? String
        let hits = await canaryHits(base)
        observed["canaryHits"] = hits
        observed["canaryHitCount"] = hits.count

        if marker != nonce { failures.append("marker=\(marker ?? "nil") != nonce") }
        if (result["ran"] as? Bool) != true { failures.append("probeResult.ran != true") }
        for a in assertions {
            guard let p = a["path"] as? String, let expected = a["equals"] else { continue }
            let got = value(at: p, in: result)
            if !equalsValue(got, expected) {
                failures.append("assert \(p): got \(got ?? "nil") want \(expected)")
            }
        }
        if kind == "control" {
            let paths = hits.compactMap { $0["path"] as? String }
            if !paths.contains("/control-fetch") || !paths.contains("/control-img.png") {
                failures.append("阳性对照 canary 未收到 /control-fetch 与 /control-img.png（hits=\(paths)）→ 整组判红")
            }
        } else if kind == "strict" {
            if !hits.isEmpty {
                let desc = hits.map { "\($0["kind"] ?? "?") \($0["path"] ?? $0["hex"] ?? "")" }.joined(separator: ", ")
                failures.append("strict canary 命中 \(hits.count) 次: \(desc)")
            }
        }
        webView.stopLoading()
        let pass = failures.isEmpty
        return [
            "fixtureId": id,
            "title": fixture["title"] ?? "",
            "target": "ios-wk",
            "browser": "iOS WKWebView (DEBUG probe)",
            "vector": (fixture["vectors"] as? [String])?.joined(separator: ",") ?? (kind == "control" ? "positive-control" : "fixture"),
            "kind": kind,
            "expected": ["assertions": assertions, "canaryHits": kind == "control" ? "at-least-1" : (kind == "strict" ? 0 : "residual")],
            "observed": observed,
            "failures": failures,
            "pass": pass,
        ]
    }
}

struct SandboxProbeView: View {
    @StateObject private var model = SandboxProbeModel()

    var body: some View {
        NavigationStack {
            VStack(alignment: .leading, spacing: 12) {
                HStack {
                    Text("Canary 地址").font(.caption).foregroundColor(.secondary)
                    TextField("http://<MacIP>:39479", text: $model.baseURL)
                        .textFieldStyle(.roundedBorder)
                        .autocorrectionDisabled()
                        .textInputAutocapitalization(.never)
                }
                HStack {
                    Button("运行探针") { Task { await model.run() } }
                        .buttonStyle(.borderedProminent)
                        .disabled(model.running)
                    Button("复制 gate JSON") { model.copyGate() }
                        .disabled(model.gateJSON.isEmpty)
                    if model.running { ProgressView().controlSize(.small) }
                    Spacer()
                    Text(model.progress).font(.caption).foregroundColor(.secondary)
                }
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 6) {
                        ForEach(Array(model.lines.enumerated()), id: \.offset) { _, line in
                            Text(line)
                                .font(.system(size: 12, design: .monospaced))
                                .foregroundColor(line.hasPrefix("FAIL") ? .red : (line.hasPrefix("PASS") ? .green : .primary))
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                    .padding(8)
                }
                .background(Color(uiColor: .secondarySystemBackground))
                .cornerRadius(8)
            }
            .padding(16)
            .navigationTitle("沙箱探针")
            .navigationBarTitleDisplayMode(.inline)
            .task {
                if ProcessInfo.processInfo.environment["XHAN_SANDBOX_PROBE_AUTORUN"] == "1" {
                    await model.run()
                }
            }
        }
    }
}
#endif
