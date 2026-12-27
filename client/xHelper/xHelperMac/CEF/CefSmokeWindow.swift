#if DEBUG
import SwiftUI
import AppKit

/// CEF 合成冒烟入口（**隐藏调试口，无菜单项**）：⌃⌥⌘B。
///
/// 只验「能不能内嵌」这件门：窗口叠加与他人视图共存、输入法候选、⌘ 快捷键不被吞、
/// 底图/材质上有没有灰闪或黑帧。浏览器功能一律不在这里验（那是 B2 之后的事）。
/// 依据：docs/design/mac-apps/browser-chromium-migration.md 第十三章 + docs/bugs/030。
@MainActor
final class CefSmokeWindowController: NSObject, NSWindowDelegate {
    static let shared = CefSmokeWindowController()

    private var window: NSWindow?
    private var browserView: XHCefBrowserView?
    private var addressField: NSTextField?
    private var parkedProbeView: XHCefBrowserView?

    func show(urlString: String? = nil) {
        present(urlString: urlString, probeRoot: nil)
    }

    private func present(urlString: String?, probeRoot: URL?) {
        if let window {
            window.makeKeyAndOrderFront(nil)
            return
        }

        guard XHCefRuntime.initialize(in: (probeRoot ?? LocalPaths.dataRoot).path) else {
            if probeRoot != nil {
                // 探针无人值守：弹模态就把进程锁死在弹窗上，报告永远不落盘
                finishProbe(#"{"error":"cef init failed"}"#)
            } else {
                let alert = NSAlert()
                alert.messageText = "CEF 起不来"
                alert.informativeText = "原因在 Console 里（过滤 [cef]）：缺 framework / 缺 Helper / CefInitialize 失败"
                alert.runModal()
            }
            return
        }

        let content = NSView(frame: NSRect(x: 0, y: 0, width: 1100, height: 760))
        let field = NSTextField(string: urlString ?? "https://www.baidu.com")
        field.placeholderString = "输入地址，回车打开"
        field.target = self
        field.action = #selector(openTypedURL)

        let browser = XHCefBrowserView(frame: .zero, urlString: field.stringValue)
        browser.titleDidChange = { [weak self] title in
            MainActor.assumeIsolated {
                self?.window?.title = "CEF 冒烟 · \(title)"
            }
        }
        browser.loadDidFinish = { ok in
            // 冒烟只看控制台：加载失败要能一眼看见，别静默白屏
            NSLog("[cef-smoke] loadDidFinish ok=%@", ok ? "1" : "0")
        }

        for view in [field, browser] {
            view.translatesAutoresizingMaskIntoConstraints = false
            content.addSubview(view)
        }
        NSLayoutConstraint.activate([
            field.topAnchor.constraint(equalTo: content.topAnchor, constant: 8),
            field.leadingAnchor.constraint(equalTo: content.leadingAnchor, constant: 8),
            field.trailingAnchor.constraint(equalTo: content.trailingAnchor, constant: -8),
            browser.topAnchor.constraint(equalTo: field.bottomAnchor, constant: 8),
            browser.leadingAnchor.constraint(equalTo: content.leadingAnchor),
            browser.trailingAnchor.constraint(equalTo: content.trailingAnchor),
            browser.bottomAnchor.constraint(equalTo: content.bottomAnchor),
        ])

        let window = NSWindow(
            contentRect: content.frame,
            styleMask: [.titled, .closable, .resizable, .miniaturizable],
            backing: .buffered,
            defer: false
        )
        window.title = "CEF 冒烟"
        window.contentView = content
        window.delegate = self
        window.center()
        window.makeKeyAndOrderFront(nil)

        self.window = window
        self.addressField = field
        self.browserView = browser
    }

    @objc private func openTypedURL() {
        guard let addressField else { return }
        browserView?.loadURLString(addressField.stringValue)
    }

    // MARK: - 回归探针（scripts/cef-regression.sh）

    /// `--cef-probe[=url]`：加载一个会回显请求头的地址，把页面里看到的伪装结果落盘后退出。
    /// 伪装只能靠两头取证：服务端收到了什么头（httpbin 回显）+ 页面里 `navigator`/`window.chrome`
    /// 长什么样。CEF 执行 JS 没有返回值，所以走 `console.log("XHPROBE:…")` 回传。
    func runProbe(urlString: String) {
        // 探针用**独立 profile**：日常那个实例可能正开着，CEF 不能两个进程共用一份 cache_path
        // （cookie/History 会互相踩）。探针不需要登录态，干净 profile 反而更稳。
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("xh-cef-probe")
        present(urlString: urlString, probeRoot: root)
        guard let browserView else {
            finishProbe(#"{"error":"cef browser view missing"}"#)
            return
        }
        window?.title = "CEF 探针"

        browserView.loadDidFinish = { [weak self, weak browserView] ok in
            MainActor.assumeIsolated {
                NSLog("[cef-probe] load ok=%@", ok ? "1" : "0")
                guard let self, let browserView else { return }
                guard ok else {
                    self.finishProbe(#"{"error":"load failed"}"#)
                    return
                }
                Task { @MainActor in
                    let res = await self.cdpEval(browserView, Self.probeScript)
                    if let payload = self.cdpValueString(res) {
                        self.finishProbe(payload)
                    } else {
                        let err = (res["error"] as? String) ?? "probe CDP eval failed"
                        self.finishProbe(self.jsonString(["error": err]) ?? #"{"error":"probe CDP eval failed"}"#)
                    }
                }
            }
        }

        // 无人值守跑：20s 没回传就自己收摊，别留个窗口卡住脚本
        DispatchQueue.main.asyncAfter(deadline: .now() + 20) { [weak self] in
            self?.finishProbe(#"{"error":"timeout"}"#)
        }
    }

    // MARK: - DevTools 探针（第一问题调研：CDP 通道 / CSP / trusted input）

    /// `--cef-devtools-probe=<url>`：打开给定页，依次跑 CefV8Context::Eval、CDP Runtime.evaluate、
    /// DOM/AX/DOMSnapshot、Input.*、isolated world，把结果落盘 `cef-devtools-probe.json` 后退出。
    func runDevToolsProbe(urlString: String) {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("xh-cef-devtools-probe")
        try? FileManager.default.removeItem(at: root)
        present(urlString: urlString, probeRoot: root)
        guard let browserView else {
            finishProbe(#"{"error":"cef browser view missing"}"#, fileName: "cef-devtools-probe.json")
            return
        }
        window?.title = "CEF DevTools 探针"

        browserView.loadDidFinish = { [weak self, weak browserView] ok in
            MainActor.assumeIsolated {
                guard let self, let browserView else { return }
                guard ok else {
                    self.finishProbe(#"{"error":"load failed"}"#, fileName: "cef-devtools-probe.json")
                    return
                }
                Task { @MainActor in
                    var report = await self.collectDevToolsProbe(browserView: browserView)
                    report["parkedTab"] = await self.collectParkedProbe(urlString: urlString)
                    self.writeProbeReport(report, fileName: "cef-devtools-probe.json")
                }
            }
        }

        // 无人值守：40s 没跑完就自己收摊
        DispatchQueue.main.asyncAfter(deadline: .now() + 40) { [weak self] in
            self?.finishProbe(#"{"error":"timeout"}"#, fileName: "cef-devtools-probe.json")
        }
    }

    private func jsonObject(_ text: String?) -> Any? {
        guard let text, let data = text.data(using: .utf8) else { return nil }
        return try? JSONSerialization.jsonObject(with: data, options: .fragmentsAllowed)
    }

    private func jsonString(_ value: Any) -> String? {
        guard JSONSerialization.isValidJSONObject(value) || value is String || value is NSNumber else {
            return nil
        }
        guard let data = try? JSONSerialization.data(withJSONObject: value, options: .fragmentsAllowed) else {
            return nil
        }
        return String(data: data, encoding: .utf8)
    }

    private func devTools(_ view: XHCefBrowserView,
                          _ method: String,
                          _ params: [String: Any] = [:]) async -> [String: Any] {
        let paramsJSON: String
        if params.isEmpty {
            paramsJSON = ""
        } else {
            guard let s = jsonString(params) else {
                return ["ok": false, "error": "params 不是合法 JSON 对象"]
            }
            paramsJSON = s
        }
        do {
            let resultJSON: String? = try await withCheckedThrowingContinuation { continuation in
                view.devToolsCallMethod(method, paramsJSON: paramsJSON) { resultJSON, error in
                    if let error {
                        continuation.resume(throwing: NSError(domain: "probe", code: 1,
                                                              userInfo: [NSLocalizedDescriptionKey: error]))
                    } else {
                        continuation.resume(returning: resultJSON)
                    }
                }
            }
            return ["ok": true, "result": jsonObject(resultJSON) ?? NSNull()]
        } catch {
            return ["ok": false, "error": error.localizedDescription]
        }
    }

    private func cdpEval(_ view: XHCefBrowserView, _ expression: String,
                         contextID: Int? = nil, userGesture: Bool = false) async -> [String: Any] {
        var params: [String: Any] = [
            "expression": expression,
            "returnByValue": true,
            "awaitPromise": true,
        ]
        if let contextID { params["contextId"] = contextID }
        if userGesture { params["userGesture"] = true }
        return await devTools(view, "Runtime.evaluate", params)
    }

    private func cdpValueString(_ res: [String: Any]) -> String? {
        guard let root = res["result"] as? [String: Any],
              let inner = root["result"] as? [String: Any] else { return nil }
        return inner["value"] as? String
    }

    private func collectDevToolsProbe(browserView view: XHCefBrowserView) async -> [String: Any] {
        var out: [String: Any] = [:]
        out["timestamp"] = ISO8601DateFormatter().string(from: Date())

        // CDP：全程不调用任何 *.enable（旧 xh_eval / EvalWrapper 通道已删除）
        out["cdpRuntimeEvalSimple"] = await cdpEval(view, "1+1")
        out["cdpRuntimeEvalWrapperEval"] = await cdpEval(
            view,
            "(function(){try{var __r=(0,eval)('1+1');return JSON.stringify({ok:true,json:JSON.stringify(__r)});}catch(e){return JSON.stringify({ok:false,error:String(e&&e.message||e)});}})()")
        out["cdpPageState"] = await cdpEval(
            view,
            "JSON.stringify({href:location.href,pageScriptRan:window.__pageScriptRan,pageEvalBlocked:window.__pageEvalBlocked,ready:document.readyState})")
        out["domGetDocument"] = await devTools(view, "DOM.getDocument", ["depth": -1])
        out["domSnapshotCapture"] = await devTools(view, "DOMSnapshot.captureSnapshot", ["computedStyles": []])
        out["axFullTree"] = await devTools(view, "Accessibility.getFullAXTree")
        let frameTree = await devTools(view, "Page.getFrameTree")
        out["pageFrameTree"] = frameTree

        var frameID: String?
        if let root = frameTree["result"] as? [String: Any],
           let tree = root["frameTree"] as? [String: Any],
           let frame = tree["frame"] as? [String: Any] {
            frameID = frame["id"] as? String
        }
        if let frameID {
            let iso = await devTools(view, "Page.createIsolatedWorld", [
                "frameId": frameID,
                "worldName": "xhan-probe",
                "grantUniveralAccess": true,
            ])
            out["createIsolatedWorld"] = iso
            if let root = iso["result"] as? [String: Any],
               let ctx = root["executionContextId"] as? Int {
                out["isolatedDomText"] = await cdpEval(
                    view, "document.getElementById('btn').textContent", contextID: ctx)
                out["isolatedEval"] = await cdpEval(
                    view,
                    "(function(){try{return 'eval='+(0,eval)('1+1')}catch(e){return 'ERR:'+e.message}})()",
                    contextID: ctx)
            }
        }

        // 4) CDP Input：点击（trusted?）+ 输入框
        if let rectJSON = cdpValueString(await cdpEval(
            view, "JSON.stringify(document.getElementById('btn').getBoundingClientRect())")),
           let rect = jsonObject(rectJSON) as? [String: Any],
           let x0 = (rect["x"] as? NSNumber)?.doubleValue,
           let y0 = (rect["y"] as? NSNumber)?.doubleValue,
           let w = (rect["width"] as? NSNumber)?.doubleValue,
           let h = (rect["height"] as? NSNumber)?.doubleValue {
            let x = x0 + w / 2
            let y = y0 + h / 2
            out["inputMouseMoved"] = await devTools(view, "Input.dispatchMouseEvent", [
                "type": "mouseMoved", "x": x, "y": y,
            ])
            out["inputMousePressed"] = await devTools(view, "Input.dispatchMouseEvent", [
                "type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1,
            ])
            try? await Task.sleep(for: .milliseconds(60))
            out["inputMouseReleased"] = await devTools(view, "Input.dispatchMouseEvent", [
                "type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1,
            ])
            try? await Task.sleep(for: .milliseconds(100))
            out["cdpInputClickState"] = await cdpEval(
                view,
                "JSON.stringify({ev:window.__ev,clicked:window.__clicked||0,ua:{active:navigator.userActivation.isActive,has:navigator.userActivation.hasBeenActive}})")
        }

        if let rectJSON = cdpValueString(await cdpEval(
            view, "JSON.stringify(document.getElementById('inp').getBoundingClientRect())")),
           let rect = jsonObject(rectJSON) as? [String: Any],
           let x0 = (rect["x"] as? NSNumber)?.doubleValue,
           let y0 = (rect["y"] as? NSNumber)?.doubleValue,
           let w = (rect["width"] as? NSNumber)?.doubleValue,
           let h = (rect["height"] as? NSNumber)?.doubleValue {
            let x = x0 + w / 2
            let y = y0 + h / 2
            _ = await devTools(view, "Input.dispatchMouseEvent", [
                "type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1,
            ])
            _ = await devTools(view, "Input.dispatchMouseEvent", [
                "type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1,
            ])
            out["inputInsertText"] = await devTools(view, "Input.insertText", ["text": "hello中文"])
            try? await Task.sleep(for: .milliseconds(60))
            out["cdpInputValue"] = await cdpEval(view, "document.getElementById('inp').value")
        }

        // 5) 可见性 / 焦点 / 焦点模拟
        out["visibilityBefore"] = await cdpEval(
            view, "JSON.stringify({vis:document.visibilityState,hidden:document.hidden,focus:document.hasFocus()})")
        out["emulationFocus"] = await devTools(view, "Emulation.setFocusEmulationEnabled", ["enabled": true])
        out["visibilityAfter"] = await cdpEval(
            view, "JSON.stringify({vis:document.visibilityState,hidden:document.hidden,focus:document.hasFocus()})")
        return out
    }

    /// 停进 parking window 的后台标签（真实 agent 标签同款承载方式）跑最小探针。
    private func collectParkedProbe(urlString: String) async -> [String: Any] {
        let parked = XHCefBrowserView(frame: .zero, urlString: urlString)
        parkedProbeView = parked
        let loaded: Bool = await withCheckedContinuation { continuation in
            parked.loadDidFinish = { ok in
                DispatchQueue.main.async {
                    guard parked.loadDidFinish != nil else { return }
                    parked.loadDidFinish = nil
                    continuation.resume(returning: ok)
                }
            }
            parked.parkForProbe()
            DispatchQueue.main.asyncAfter(deadline: .now() + 12) {
                guard parked.loadDidFinish != nil else { return }
                parked.loadDidFinish = nil
                continuation.resume(returning: false)
            }
        }
        if !loaded {
            return ["ok": false, "error": "parked load failed/timeout"]
        }
        var out: [String: Any] = [:]
        out["pageState"] = await cdpEval(
            parked,
            "JSON.stringify({vis:document.visibilityState,hidden:document.hidden,focus:document.hasFocus(),href:location.href,pageEvalBlocked:window.__pageEvalBlocked})")
        out["runtimeEvalSimple"] = await cdpEval(parked, "1+1")
        out["domGetDocument"] = await devTools(parked, "DOM.getDocument", ["depth": 2])
        if let rectJSON = cdpValueString(await cdpEval(
            parked, "JSON.stringify(document.getElementById('btn').getBoundingClientRect())")),
           let rect = jsonObject(rectJSON) as? [String: Any],
           let x0 = (rect["x"] as? NSNumber)?.doubleValue,
           let y0 = (rect["y"] as? NSNumber)?.doubleValue,
           let w = (rect["width"] as? NSNumber)?.doubleValue,
           let h = (rect["height"] as? NSNumber)?.doubleValue {
            let x = x0 + w / 2
            let y = y0 + h / 2
            out["inputMouseMoved"] = await devTools(parked, "Input.dispatchMouseEvent", [
                "type": "mouseMoved", "x": x, "y": y,
            ])
            out["inputMousePressed"] = await devTools(parked, "Input.dispatchMouseEvent", [
                "type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1,
            ])
            try? await Task.sleep(for: .milliseconds(60))
            out["inputMouseReleased"] = await devTools(parked, "Input.dispatchMouseEvent", [
                "type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1,
            ])
            try? await Task.sleep(for: .milliseconds(150))
            out["clickState"] = await cdpEval(
                parked,
                "JSON.stringify({ev:window.__ev,clicked:window.__clicked||0,ua:{active:navigator.userActivation.isActive,has:navigator.userActivation.hasBeenActive}})")
        }
        out["emulationFocus"] = await devTools(parked, "Emulation.setFocusEmulationEnabled", ["enabled": true])
        out["pageStateAfterFocus"] = await cdpEval(
            parked,
            "JSON.stringify({vis:document.visibilityState,hidden:document.hidden,focus:document.hasFocus()})")
        parked.closeBrowser()
        parkedProbeView = nil
        return out
    }

    // MARK: - 指纹探针（第三问题调研：UA-CH / worker / ServiceWorker / 窗口几何 / CDP 原生覆盖）

    /// `--cef-fingerprint-probe=<url>`：打开本地 fixture 页，收集主世界 / isolated world /
    /// 跨端口 iframe / worker / ServiceWorker 的 UA/UA-CH/窗口尺寸/原生形态与请求头回显，
    /// 再试一次 CDP `Emulation.setUserAgentOverride` 后重载复测，落盘 `cef-fingerprint-probe.json`。
    func runFingerprintProbe(urlString: String) {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("xh-cef-fingerprint-probe")
        try? FileManager.default.removeItem(at: root)
        present(urlString: urlString, probeRoot: root)
        guard let browserView else {
            finishProbe(#"{"error":"cef browser view missing"}"#, fileName: "cef-fingerprint-probe.json")
            return
        }
        window?.title = "CEF 指纹探针"

        browserView.loadDidFinish = { [weak self, weak browserView] ok in
            MainActor.assumeIsolated {
                guard let self, let browserView else { return }
                browserView.loadDidFinish = nil
                guard ok else {
                    self.finishProbe(#"{"error":"load failed"}"#, fileName: "cef-fingerprint-probe.json")
                    return
                }
                Task { @MainActor in
                    let report = await self.collectFingerprintProbe(browserView: browserView, urlString: urlString)
                    self.writeProbeReport(report, fileName: "cef-fingerprint-probe.json")
                }
            }
        }

        // 无人值守：60s 没跑完就自己收摊
        DispatchQueue.main.asyncAfter(deadline: .now() + 60) { [weak self] in
            self?.finishProbe(#"{"error":"timeout"}"#, fileName: "cef-fingerprint-probe.json")
        }
    }

    /// Runtime.evaluate 的返回是 devTools 的 {ok, result} 外壳；这里统一拆出 JSON 对象或错误。
    private func parsedJSONResult(_ res: [String: Any]) -> [String: Any] {
        if (res["ok"] as? Bool) == false {
            return ["error": res["error"] ?? "devtools error"]
        }
        guard let root = res["result"] as? [String: Any] else { return ["error": "bad devtools result"] }
        if let exception = root["exceptionDetails"] {
            return ["error": "exception", "details": exception]
        }
        guard let inner = root["result"] as? [String: Any] else {
            return ["error": "missing result", "raw": root]
        }
        if let value = inner["value"] as? [String: Any] { return value }
        if let text = inner["value"] as? String {
            if let obj = jsonObject(text) as? [String: Any] { return obj }
            return ["value": text]
        }
        if let value = inner["value"] { return ["value": value] }
        if let un = inner["unserializableValue"] { return ["unserializableValue": un] }
        return ["error": "no value", "raw": inner]
    }

    private func waitForProbeReady(_ view: XHCefBrowserView, hrefContains: String?,
                                   timeout: Double = 10) async -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            let info = parsedJSONResult(await cdpEval(
                view,
                "JSON.stringify({ready:document.readyState,has:typeof window.__xhProbe==='function',href:location.href})"))
            if (info["ready"] as? String) == "complete", (info["has"] as? Bool) == true {
                if let expected = hrefContains {
                    if let href = info["href"] as? String, href.contains(expected) { return true }
                } else {
                    return true
                }
            }
            try? await Task.sleep(for: .milliseconds(200))
        }
        return false
    }

    private func appendQuery(_ url: String, key: String, value: String) -> String {
        let sep = url.contains("?") ? "&" : "?"
        return url + sep + key + "=" + value
    }

    private func collectPageFingerprint(_ view: XHCefBrowserView) async -> [String: Any] {
        return parsedJSONResult(await cdpEval(view, "window.__xhProbe()"))
    }

    /// isolated world 里没有主世界的 JS 伪装补丁，能看到 NavigatorUAData/window 的原生实现。
    private func collectIsolatedWorldFingerprint(_ view: XHCefBrowserView) async -> [String: Any] {
        let frameTree = await devTools(view, "Page.getFrameTree")
        guard (frameTree["ok"] as? Bool) == true,
              let root = frameTree["result"] as? [String: Any],
              let tree = root["frameTree"] as? [String: Any],
              let frame = tree["frame"] as? [String: Any],
              let frameID = frame["id"] as? String else {
            return ["error": "no frame id", "raw": frameTree]
        }
        let worldName = "xhan-fp-probe-\(Int(Date().timeIntervalSince1970 * 1000))"
        let iso = await devTools(view, "Page.createIsolatedWorld", [
            "frameId": frameID,
            "worldName": worldName,
            "grantUniveralAccess": true,
        ])
        guard (iso["ok"] as? Bool) == true,
              let isoRoot = iso["result"] as? [String: Any],
              let ctx = isoRoot["executionContextId"] as? Int else {
            return ["error": "createIsolatedWorld failed", "raw": iso]
        }
        var out = parsedJSONResult(await cdpEval(view, Self.isolatedFingerprintJS, contextID: ctx))
        out["contextId"] = ctx
        return out
    }

    private func applyFingerprintUserAgentOverride(_ view: XHCefBrowserView,
                                                    before: [String: Any]) async -> [String: Any] {
        guard let selfInfo = before["self"] as? [String: Any] else {
            return ["ok": false, "error": "before.self missing"]
        }
        let ua = selfInfo["ua"] as? String ?? ""
        let uad = selfInfo["uad"] as? [String: Any] ?? [:]
        let he = selfInfo["he"] as? [String: Any] ?? [:]
        let brands = uad["brands"] ?? []
        let fullVersionList = he["fullVersionList"] ?? brands
        let platform = he["platform"] as? String ?? (uad["platform"] as? String ?? "macOS")
        let platformVersion = he["platformVersion"] as? String ?? ""
        let fullVersion = he["uaFullVersion"] as? String ?? ""
        let langs = selfInfo["langs"] as? [String] ?? ["zh-CN", "zh"]
        var metadata: [String: Any] = [
            "brands": brands,
            "fullVersionList": fullVersionList,
            "fullVersion": fullVersion,
            "platform": platform,
            "platformVersion": platformVersion,
            "architecture": he["architecture"] as? String ?? "arm",
            "model": he["model"] as? String ?? "",
            "mobile": uad["mobile"] as? Bool ?? false,
            "bitness": he["bitness"] as? String ?? "64",
            "wow64": he["wow64"] as? Bool ?? false,
        ]
        if let ff = he["formFactors"] { metadata["formFactors"] = ff }
        let params: [String: Any] = [
            "userAgent": ua,
            "acceptLanguage": langs.joined(separator: ","),
            "platform": platform,
            "userAgentMetadata": metadata,
        ]
        let res = await devTools(view, "Emulation.setUserAgentOverride", params)
        if (res["ok"] as? Bool) == false {
            let net = await devTools(view, "Network.setUserAgentOverride", params)
            return ["ok": net["ok"] ?? false, "emulation": res, "networkFallback": net, "params": params]
        }
        return ["ok": res["ok"] ?? false, "emulation": res, "params": params]
    }

    private func collectFingerprintProbe(browserView view: XHCefBrowserView,
                                         urlString: String) async -> [String: Any] {
        var report: [String: Any] = [:]
        report["timestamp"] = ISO8601DateFormatter().string(from: Date())
        report["url"] = urlString
        report["beforeReady"] = await waitForProbeReady(view, hrefContains: nil)
        var before = await collectPageFingerprint(view)
        before["isolated"] = await collectIsolatedWorldFingerprint(view)
        report["before"] = before

        let override = await applyFingerprintUserAgentOverride(view, before: before)
        report["emulationSetUserAgentOverride"] = override

        if (override["ok"] as? Bool) == true {
            let afterURL = appendQuery(urlString, key: "fp_after", value: "1")
            report["pageNavigateAfterOverride"] = await devTools(view, "Page.navigate", ["url": afterURL])
            let ready = await waitForProbeReady(view, hrefContains: "fp_after=1", timeout: 12)
            report["afterReady"] = ready
            var after = await collectPageFingerprint(view)
            after["isolated"] = await collectIsolatedWorldFingerprint(view)
            report["afterOverride"] = after

            // 顺带探一下 CDP device metrics 对原生 outerWidth/outerHeight 有没有作用（isolated world 看原生值）。
            let metrics = await devTools(view, "Emulation.setDeviceMetricsOverride", [
                "width": 1000, "height": 700, "deviceScaleFactor": 1, "mobile": false,
                "screenWidth": 1440, "screenHeight": 900, "positionX": 120, "positionY": 80,
            ])
            report["emulationDeviceMetrics"] = metrics
            if let iso = after["isolated"] as? [String: Any], let ctx = iso["contextId"] as? Int {
                report["deviceMetricsIsolatedDims"] = parsedJSONResult(await cdpEval(
                    view,
                    "JSON.stringify({inner:[innerWidth,innerHeight],outer:[outerWidth,outerHeight],screenX:screenX,screenY:screenY,screenLeft:screenLeft,screenTop:screenTop,screen:[screen.width,screen.height]})",
                    contextID: ctx))
            }
            _ = await devTools(view, "Emulation.clearDeviceMetricsOverride")
        } else {
            report["afterOverride"] = ["skipped": true]
        }
        return report
    }

    private static let isolatedFingerprintJS = #"""
    (async function () {
      function nat(f) {
        try { return typeof f === 'function' && /\[native code\]/.test(Function.prototype.toString.call(f)); }
        catch (e) { return 'ERR:' + e; }
      }
      function desc(o, k) {
        try {
          if (!o) return null;
          var d = Object.getOwnPropertyDescriptor(o, k);
          if (!d) return null;
          var out = { enumerable: d.enumerable, configurable: d.configurable, hasGet: !!d.get, hasSet: !!d.set };
          if (d.get) out.getNative = nat(d.get);
          if (d.value !== undefined) {
            out.valueType = typeof d.value;
            if (typeof d.value === 'function') out.valueNative = nat(d.value);
          }
          return out;
        } catch (e) { return 'ERR:' + e; }
      }
      function safe(fn) { try { return fn(); } catch (e) { return 'ERR:' + e; } }
      var u = navigator.userAgentData;
      var he = null;
      try {
        he = u && u.getHighEntropyValues ? await u.getHighEntropyValues(
          ['brands', 'architecture', 'bitness', 'model', 'platformVersion', 'uaFullVersion',
           'fullVersionList', 'wow64', 'formFactors']) : null;
      } catch (e) { he = 'ERR:' + e; }
      return JSON.stringify({
        ua: navigator.userAgent,
        langs: navigator.languages,
        lang: navigator.language,
        intl: safe(function () { return Intl.DateTimeFormat().resolvedOptions().locale; }),
        uad: u ? {
          brands: u.brands, mobile: u.mobile, platform: u.platform,
          tag: Object.prototype.toString.call(u),
          instanceof: typeof NavigatorUAData === 'function' ? (u instanceof NavigatorUAData) : null,
          own: Object.getOwnPropertyNames(u),
          ctor: u.constructor && u.constructor.name
        } : null,
        he: he,
        uadJSON: u ? safe(function () { return JSON.stringify(u); }) : null,
        native: {
          brands: typeof NavigatorUAData !== 'undefined' ? desc(NavigatorUAData.prototype, 'brands') : null,
          mobile: typeof NavigatorUAData !== 'undefined' ? desc(NavigatorUAData.prototype, 'mobile') : null,
          platform: typeof NavigatorUAData !== 'undefined' ? desc(NavigatorUAData.prototype, 'platform') : null,
          getHighEntropyValues: typeof NavigatorUAData !== 'undefined' ? desc(NavigatorUAData.prototype, 'getHighEntropyValues') : null,
          toJSON: typeof NavigatorUAData !== 'undefined' ? desc(NavigatorUAData.prototype, 'toJSON') : null,
          navigatorUserAgentData: typeof Navigator !== 'undefined' ? desc(Navigator.prototype, 'userAgentData') : null,
          outerWidthWindow: desc(window, 'outerWidth'),
          outerWidthProto: typeof Window !== 'undefined' ? desc(Window.prototype, 'outerWidth') : null,
          hasOwnOuterWidth: Object.prototype.hasOwnProperty.call(window, 'outerWidth'),
          outerHeightWindow: desc(window, 'outerHeight'),
          screenXWindow: desc(window, 'screenX'),
          screenXProto: typeof Window !== 'undefined' ? desc(Window.prototype, 'screenX') : null,
          screenYWindow: desc(window, 'screenY'),
          screenLeftWindow: desc(window, 'screenLeft'),
          screenTopWindow: desc(window, 'screenTop'),
          screenWidthProto: typeof Screen !== 'undefined' ? desc(Screen.prototype, 'width') : null
        },
        dims: {
          inner: [innerWidth, innerHeight],
          outer: [outerWidth, outerHeight],
          screenX: screenX, screenY: screenY,
          screenLeft: screenLeft, screenTop: screenTop,
          screen: [screen.width, screen.height],
          avail: [screen.availWidth, screen.availHeight, screen.availLeft, screen.availTop],
          dpr: devicePixelRatio
        },
        chrome: window.chrome ? {
          keys: Object.keys(window.chrome),
          runtime: !!window.chrome.runtime,
          desc: desc(window, 'chrome'),
          loadTimesNative: nat(window.chrome.loadTimes),
          csiNative: nat(window.chrome.csi)
        } : null,
        webdriver: {
          in: 'webdriver' in navigator,
          value: navigator.webdriver === undefined ? null : navigator.webdriver,
          protoDesc: typeof Navigator !== 'undefined' ? desc(Navigator.prototype, 'webdriver') : null,
          own: Object.prototype.hasOwnProperty.call(navigator, 'webdriver')
        }
      });
    })()
    """#

    // MARK: - 无痕会话隔离探针（--cef-incognito-probe=<本地 fixture URL>）

    private var popupContinuation: CheckedContinuation<(view: XHCefBrowserView, loaded: Bool)?, Never>?
    private var popupDidResume = false

    /// `--cef-incognito-probe=<url>`：验证普通/无痕 context 双向隔离、多张无痕共享会话、
    /// window.open 继承同会话与 opener、cookie 按 browser context 取、关完重开即清。
    /// fixture 由 scripts/cef-regression.sh 起（能发 Set-Cookie 的本地 HTTP server）。
    func runIncognitoProbe(urlString: String) {
        let fileName = "cef-incognito-probe.json"
        guard let pageURL = URL(string: urlString), let scheme = pageURL.scheme,
              let host = pageURL.host else {
            finishProbe(#"{"error":"bad probe url"}"#, fileName: fileName)
            return
        }
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("xh-cef-incognito-probe")
        try? FileManager.default.removeItem(at: root)
        guard XHCefRuntime.initialize(in: root.path) else {
            finishProbe(#"{"error":"cef init failed"}"#, fileName: fileName)
            return
        }
        let content = NSView(frame: NSRect(x: 0, y: 0, width: 960, height: 640))
        let win = NSWindow(contentRect: content.frame,
                           styleMask: [.titled, .closable, .resizable],
                           backing: .buffered, defer: false)
        win.title = "CEF 无痕探针"
        win.contentView = content
        win.center()
        win.makeKeyAndOrderFront(nil)
        self.window = win

        let port = pageURL.port.map { ":\($0)" } ?? ""
        let origin = "\(scheme)://\(host)\(port)"
        Task { @MainActor in
            let report = await self.collectIncognitoProbe(content: content, pageURL: urlString, origin: origin)
            self.writeProbeReport(report, fileName: fileName)
        }
        // 无人值守：90s 没跑完就自己收摊
        DispatchQueue.main.asyncAfter(deadline: .now() + 90) { [weak self] in
            self?.finishProbe(#"{"error":"timeout"}"#, fileName: fileName)
        }
    }

    private func startProbeView(_ view: XHCefBrowserView, in container: NSView,
                                frame: NSRect, timeout: Double = 20) async -> Bool {
        await withCheckedContinuation { continuation in
            view.frame = frame
            view.loadDidFinish = { ok in
                DispatchQueue.main.async {
                    guard view.loadDidFinish != nil else { return }
                    view.loadDidFinish = nil
                    continuation.resume(returning: ok)
                }
            }
            container.addSubview(view)
            DispatchQueue.main.asyncAfter(deadline: .now() + timeout) {
                guard view.loadDidFinish != nil else { return }
                view.loadDidFinish = nil
                continuation.resume(returning: false)
            }
        }
    }

    private func navigateProbeView(_ view: XHCefBrowserView, to url: String,
                                   timeout: Double = 20) async -> Bool {
        await withCheckedContinuation { continuation in
            view.loadDidFinish = { ok in
                DispatchQueue.main.async {
                    guard view.loadDidFinish != nil else { return }
                    view.loadDidFinish = nil
                    continuation.resume(returning: ok)
                }
            }
            view.loadURLString(url)
            DispatchQueue.main.asyncAfter(deadline: .now() + timeout) {
                guard view.loadDidFinish != nil else { return }
                view.loadDidFinish = nil
                continuation.resume(returning: false)
            }
        }
    }

    private func evalProbeObject(_ view: XHCefBrowserView, _ body: String) async -> [String: Any] {
        let res = await cdpEval(view, "(async function(){" + body + "})()")
        return parsedJSONResult(res)
    }

    private func cookieNames(_ view: XHCefBrowserView, url: String) async -> [String] {
        await withCheckedContinuation { (continuation: CheckedContinuation<[String], Never>) in
            view.cookies(forURLString: url) { cookies in
                let names = cookies.compactMap { $0["name"] as? String }
                DispatchQueue.main.async { continuation.resume(returning: names) }
            }
        }
    }

    private func resumePopup(view: XHCefBrowserView?, loaded: Bool) {
        guard !popupDidResume, let continuation = popupContinuation else { return }
        popupDidResume = true
        popupContinuation = nil
        continuation.resume(returning: view.map { ($0, loaded) })
    }

    /// 从 opener 触发 window.open；等 popup 宿主视图创建并加载完成（超时返回 nil / loaded=false）。
    private func openProbePopup(from opener: XHCefBrowserView, in container: NSView,
                                frame: NSRect, url: String) async -> (view: XHCefBrowserView, loaded: Bool)? {
        guard !url.contains("'") else { return nil }
        let result: (view: XHCefBrowserView, loaded: Bool)? = await withCheckedContinuation { (continuation: CheckedContinuation<(view: XHCefBrowserView, loaded: Bool)?, Never>) in
            popupContinuation = continuation
            popupDidResume = false
            opener.popupPageRequested = { [weak self, weak container] popupView, _ in
                popupView.frame = frame
                popupView.loadDidFinish = { [weak self, weak popupView] ok in
                    Task { @MainActor in
                        guard let self, let popupView else { return }
                        popupView.loadDidFinish = nil
                        self.resumePopup(view: popupView, loaded: ok)
                    }
                }
                container?.addSubview(popupView)
                Task { @MainActor [weak self] in
                    try? await Task.sleep(for: .seconds(20))
                    self?.resumePopup(view: nil, loaded: false)
                }
            }
            Task { @MainActor [weak self, weak opener] in
                guard let self, let opener else { return }
                _ = await self.cdpEval(opener, "window.open('\(url)', 'xh_probe_popup'); 'opened'",
                                       userGesture: true)
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + 15) { [weak self] in
                self?.resumePopup(view: nil, loaded: false)
            }
        }
        opener.popupPageRequested = nil
        return result
    }

    private func collectIncognitoProbe(content: NSView, pageURL: String, origin: String) async -> [String: Any] {
        var report: [String: Any] = [
            "timestamp": ISO8601DateFormatter().string(from: Date()),
            "url": pageURL,
        ]
        let normal = XHCefBrowserView(frame: .zero, urlString: pageURL)
        guard await startProbeView(normal, in: content,
                                   frame: NSRect(x: 0, y: 0, width: 300, height: 300)) else {
            report["error"] = "normal load failed"
            return report
        }
        report["normalSet"] = await evalProbeObject(normal, """
            document.cookie = 'xh_norm=normval; path=/';
            localStorage.setItem('xh_norm', 'normval');
            return JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_norm')});
            """)

        let began = XHCefRuntime.beginIncognitoSession()
        report["beginIncognito"] = began
        guard began else {
            report["error"] = "beginIncognitoSession failed"
            return report
        }
        let incogA = XHCefBrowserView(frame: .zero, urlString: pageURL, incognito: true)
        guard await startProbeView(incogA, in: content,
                                   frame: NSRect(x: 310, y: 0, width: 300, height: 300)) else {
            report["error"] = "incognito A load failed"
            return report
        }
        report["incognitoAInitial"] = await evalProbeObject(incogA, """
            return JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_norm')});
            """)
        report["incognitoASet"] = await evalProbeObject(incogA, """
            document.cookie = 'xh_inc=incval; path=/';
            localStorage.setItem('xh_inc', 'incval');
            return JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_inc')});
            """)
        try? await Task.sleep(for: .milliseconds(200))

        let incogB = XHCefBrowserView(frame: .zero, urlString: pageURL, incognito: true)
        guard await startProbeView(incogB, in: content,
                                   frame: NSRect(x: 620, y: 0, width: 300, height: 300)) else {
            report["error"] = "incognito B load failed"
            return report
        }
        report["incognitoB"] = await evalProbeObject(incogB, """
            return JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_inc')});
            """)
        report["normalAfterIncognito"] = await evalProbeObject(normal, """
            return JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_inc')});
            """)

        let popupURL = origin + "/popup"
        let popup = await openProbePopup(from: incogA, in: content,
                                         frame: NSRect(x: 0, y: 320, width: 300, height: 300), url: popupURL)
        report["popupOpened"] = popup != nil
        report["popupLoaded"] = popup?.loaded ?? false
        var popupView: XHCefBrowserView?
        if let popup {
            popupView = popup.view
            report["popup"] = await evalProbeObject(popup.view, """
                return JSON.stringify({
                  opener: !!window.opener,
                  cookie: document.cookie,
                  ls: localStorage.getItem('xh_inc')
                });
                """)
        }

        // 服务端 Set-Cookie（HttpOnly）+ cookiesForURLString 按 browser 的 RequestContext 取
        let normalCookieURL = origin + "/set-cookie?name=xh_norm_http&value=normhttp&http=1"
        let incogCookieURL = origin + "/set-cookie?name=xh_inc_http&value=inchttp&http=1"
        report["normalNavigatedSetCookie"] = await navigateProbeView(normal, to: normalCookieURL)
        report["incogNavigatedSetCookie"] = await navigateProbeView(incogA, to: incogCookieURL)
        try? await Task.sleep(for: .milliseconds(200))
        report["cookiesForNormal"] = await cookieNames(normal, url: pageURL)
        report["cookiesForIncognito"] = await cookieNames(incogA, url: pageURL)

        // 关完无痕（end）再开（begin）：旧 cookie/localStorage 读不到；普通会话不受影响
        incogA.popupPageRequested = nil
        incogA.closeBrowser()
        incogB.closeBrowser()
        popupView?.closeBrowser()
        try? await Task.sleep(for: .milliseconds(500))
        XHCefRuntime.endIncognitoSession()
        report["reBeginIncognito"] = XHCefRuntime.beginIncognitoSession()
        let incogC = XHCefBrowserView(frame: .zero, urlString: pageURL, incognito: true)
        guard await startProbeView(incogC, in: content,
                                   frame: NSRect(x: 310, y: 320, width: 300, height: 300)) else {
            report["error"] = "incognito C load failed"
            return report
        }
        report["afterResetIncognito"] = await evalProbeObject(incogC, """
            return JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_inc')});
            """)
        report["afterResetCookiesIncognito"] = await cookieNames(incogC, url: pageURL)
        report["afterResetNormal"] = await evalProbeObject(normal, """
            return JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_norm')});
            """)
        report["afterResetCookiesNormal"] = await cookieNames(normal, url: pageURL)
        incogC.closeBrowser()
        return report
    }

    private func writeProbeReport(_ report: [String: Any], fileName: String) {
        guard let data = try? JSONSerialization.data(withJSONObject: report, options: [.prettyPrinted, .sortedKeys]),
              let text = String(data: data, encoding: .utf8) else {
            finishProbe(#"{"error":"report not serializable"}"#, fileName: fileName)
            return
        }
        finishProbe(text, fileName: fileName)
    }

    private var probeFinished = false

    private func finishProbe(_ payload: String, fileName: String = "cef-probe.json") {
        guard !probeFinished else { return }
        probeFinished = true
        let path = LocalPaths.dataRoot.appendingPathComponent(fileName)
        do {
            try payload.write(to: path, atomically: true, encoding: .utf8)
            NSLog("[cef-probe] 报告已写 %@", path.path)
        } catch {
            NSLog("[cef-probe] 写报告失败：%@", error.localizedDescription)
        }
        NSApp.terminate(nil)
    }

    private static let probeScript = """
    (async function () {
      var u = navigator.userAgentData || {};
      var v = document.createElement('video');
      var he = null;
      try {
        he = await u.getHighEntropyValues(['architecture', 'bitness', 'model', 'platformVersion',
                                           'uaFullVersion', 'fullVersionList', 'wow64', 'formFactors']);
      } catch (e) { he = 'ERR:' + e; }
      function _nat(f) {
        try { return typeof f === 'function' && /\\[native code\\]/.test(Function.prototype.toString.call(f)); } catch (e) { return false; }
      }
      function _desc(o, k) {
        try {
          if (!o) return null;
          var d = Object.getOwnPropertyDescriptor(o, k);
          if (!d) return null;
          var out = { hasGet: !!d.get };
          if (d.get) out.getNative = _nat(d.get);
          if (d.value !== undefined) {
            out.valueType = typeof d.value;
            if (typeof d.value === 'function') out.valueNative = _nat(d.value);
          }
          return out;
        } catch (e) { return 'ERR:' + e; }
      }
      var worker = null;
      try {
        var src = '(async function(){var he=null;try{if(navigator.userAgentData&&navigator.userAgentData.getHighEntropyValues){he=await navigator.userAgentData.getHighEntropyValues(["architecture","bitness","model","platformVersion","uaFullVersion","fullVersionList","wow64","formFactors"]);}}catch(e){he="ERR:"+e;}postMessage({lang:navigator.language,langs:navigator.languages,intl:Intl.DateTimeFormat().resolvedOptions().locale,ua:navigator.userAgent,uad:navigator.userAgentData?{brands:navigator.userAgentData.brands,mobile:navigator.userAgentData.mobile,platform:navigator.userAgentData.platform}:null,he:he});})()';
        var w = new Worker(URL.createObjectURL(new Blob([src], {type: 'text/javascript'})));
        worker = await new Promise(function (resolve, reject) {
          w.onmessage = function (e) { resolve(e.data); };
          w.onerror = function (e) { reject('ERR:' + (e.message || e)); };
          setTimeout(function () { reject('timeout'); }, 3000);
        });
        w.terminate();
      } catch (e) { worker = 'ERR:' + e; }
      var data = {
        ua: navigator.userAgent,
        langs: navigator.languages,
        lang: navigator.language,
        intl: Intl.DateTimeFormat().resolvedOptions().locale,
        uad: u.brands ? {
          brands: u.brands, mobile: u.mobile, platform: u.platform,
          tag: Object.prototype.toString.call(u),
          instanceof: typeof NavigatorUAData === 'function' ? (u instanceof NavigatorUAData) : null,
          brandsFrozen: Object.isFrozen(u.brands),
          brandsSame: u.brands === u.brands,
          brandsElementSame: u.brands[0] === u.brands[0],
          own: Object.getOwnPropertyNames(u),
          ctor: u.constructor && u.constructor.name
        } : null,
        he: he,
        heBrandsSame: he && he.brands ? he.brands === u.brands : null,
        heBrandsFrozen: he && he.brands ? Object.isFrozen(he.brands) : null,
        heFullFrozen: he && he.fullVersionList ? Object.isFrozen(he.fullVersionList) : null,
        uadJSON: u.brands ? JSON.stringify(u) : null,
        uadNative: {
          brands: typeof NavigatorUAData !== 'undefined' ? _desc(NavigatorUAData.prototype, 'brands') : null,
          mobile: typeof NavigatorUAData !== 'undefined' ? _desc(NavigatorUAData.prototype, 'mobile') : null,
          platform: typeof NavigatorUAData !== 'undefined' ? _desc(NavigatorUAData.prototype, 'platform') : null,
          getHighEntropyValues: typeof NavigatorUAData !== 'undefined' ? _desc(NavigatorUAData.prototype, 'getHighEntropyValues') : null,
          toJSON: typeof NavigatorUAData !== 'undefined' ? _desc(NavigatorUAData.prototype, 'toJSON') : null,
          navigatorUserAgentData: typeof Navigator !== 'undefined' ? _desc(Navigator.prototype, 'userAgentData') : null
        },
        dims: {
          inner: [innerWidth, innerHeight],
          outer: [outerWidth, outerHeight],
          delta: [outerWidth - innerWidth, outerHeight - innerHeight],
          screenX: screenX, screenY: screenY,
          screenLeft: screenLeft, screenTop: screenTop,
          availLeft: screen.availLeft, availTop: screen.availTop,
          availWidth: screen.availWidth, availHeight: screen.availHeight,
          screen: [screen.width, screen.height]
        },
        chrome: window.chrome ? Object.keys(window.chrome) : null,
        chromeRuntime: !!(window.chrome && window.chrome.runtime),
        worker: worker,
        media: {
          h264: v.canPlayType('video/mp4; codecs="avc1.42E01E"'),
          aac: v.canPlayType('video/mp4; codecs="mp4a.40.2"'),
          hevc: v.canPlayType('video/mp4; codecs="hvc1.1.6.L93.B0"'),
          mseH264: window.MediaSource ? MediaSource.isTypeSupported('video/mp4; codecs="avc1.42E01E"') : false
        },
        body: (document.body && document.body.innerText || "").slice(0, 4000)
      };
      return JSON.stringify(data);
    })()
    """

    func windowWillClose(_ notification: Notification) {
        // 冒烟只有一个 browser：关窗即回收，顺带验 CloseBrowser(force_close) → OnBeforeClose → Shutdown 这条路
        browserView?.closeBrowser()
        browserView = nil
        addressField = nil
        window = nil
    }
}
#endif
