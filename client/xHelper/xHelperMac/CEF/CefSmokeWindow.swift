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

        browserView.loadDidFinish = { [weak self] ok in
            MainActor.assumeIsolated {
                NSLog("[cef-probe] load ok=%@", ok ? "1" : "0")
                guard ok else {
                    self?.finishProbe(#"{"error":"load failed"}"#)
                    return
                }
                browserView.evaluateJavaScript(Self.probeScript)
            }
        }
        browserView.probeReported = { [weak self] payload in
            MainActor.assumeIsolated { self?.finishProbe(payload) }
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

    private func evalRaw(_ view: XHCefBrowserView, _ script: String) async -> [String: Any] {
        do {
            let value: Any? = try await withCheckedThrowingContinuation { continuation in
                view.evaluateJavaScriptRaw(script) { value, error in
                    if let error {
                        continuation.resume(throwing: NSError(domain: "probe", code: 1,
                                                              userInfo: [NSLocalizedDescriptionKey: error]))
                    } else {
                        continuation.resume(returning: value)
                    }
                }
            }
            return ["ok": true, "value": value ?? NSNull()]
        } catch {
            return ["ok": false, "error": error.localizedDescription]
        }
    }

    private func evalWrapper(_ view: XHCefBrowserView, _ script: String) async -> [String: Any] {
        do {
            let value: Any? = try await withCheckedThrowingContinuation { continuation in
                view.evaluateJavaScript(script) { value, error in
                    if let error {
                        continuation.resume(throwing: NSError(domain: "probe", code: 1,
                                                              userInfo: [NSLocalizedDescriptionKey: error]))
                    } else {
                        continuation.resume(returning: value)
                    }
                }
            }
            return ["ok": true, "value": value ?? NSNull()]
        } catch {
            return ["ok": false, "error": error.localizedDescription]
        }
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
                         contextID: Int? = nil) async -> [String: Any] {
        var params: [String: Any] = [
            "expression": expression,
            "returnByValue": true,
            "awaitPromise": true,
        ]
        if let contextID { params["contextId"] = contextID }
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

        // 1) 旧的 CEF Eval 通道（EvalWrapper 里有 (0,eval)）
        out["evalWrapper"] = await evalWrapper(view, "(function(){return 'wrapper-ok'})()")
        // 2) 不走 wrapper、直接 CefV8Context::Eval（脚本自己给信封）
        out["evalRawSimple"] = await evalRaw(
            view,
            "(function(){try{var __r=1+1;return JSON.stringify({ok:true,json:JSON.stringify(__r)});}catch(e){return JSON.stringify({ok:false,error:String(e&&e.message||e)});}})()")
        out["evalRawNestedEval"] = await evalRaw(
            view,
            "(function(){try{var __r=(0,eval)('1+1');return JSON.stringify({ok:true,json:JSON.stringify(__r)});}catch(e){return JSON.stringify({ok:false,error:String(e&&e.message||e)});}})()")

        // 3) CDP：全程不调用任何 *.enable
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
      var worker = null;
      try {
        var src = "postMessage({lang:navigator.language,langs:navigator.languages,intl:Intl.DateTimeFormat().resolvedOptions().locale})";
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
      console.log("XHPROBE:" + JSON.stringify(data));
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
