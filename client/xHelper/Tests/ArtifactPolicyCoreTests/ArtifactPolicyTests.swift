import XCTest
@testable import ArtifactPolicyCore

final class ArtifactPolicyTests: XCTestCase {
    // S-01：payload 字段解码（缺省/非法按 0/禁 JS；类型严格）
    func testArtifactPayloadDecodeDefaultsAndStrictTypes() throws {
        let json = #"{"id":"a1","title":"t","summary":"s","html":"<p>x</p>"}"#
        let base = try JSONDecoder().decode(ArtifactPayload.self, from: Data(json.utf8))
        XCTAssertEqual(base.resolvedPolicyVersion, 0)
        XCTAssertFalse(base.resolvedEffectiveJS)
        XCTAssertEqual(base.resolvedMeta.imageIDs, [])

        let v1 = #"{"id":"a1","title":"t","summary":"s","html":"<p>x</p>","policy_version":1,"effective_js":true,"image_ids":["123E4567-E89B-42D3-A456-426614174000"]}"#
        let dec = try JSONDecoder().decode(ArtifactPayload.self, from: Data(v1.utf8))
        XCTAssertEqual(dec.resolvedPolicyVersion, 1)
        XCTAssertTrue(dec.resolvedEffectiveJS)
        XCTAssertEqual(dec.resolvedMeta.imageIDs, ["123e4567-e89b-42d3-a456-426614174000"])

        // 非法类型 → 解码失败（不静默把 "true" 当 true）
        let bad = #"{"id":"a1","title":"t","summary":"s","html":"","policy_version":"1","effective_js":"true"}"#
        XCTAssertThrowsError(try JSONDecoder().decode(ArtifactPayload.self, from: Data(bad.utf8)))

        // policy_version=0 时 effective_js=true 也被压回禁 JS
        let zero = #"{"id":"a1","title":"t","summary":"s","html":"","policy_version":0,"effective_js":true}"#
        let z = try JSONDecoder().decode(ArtifactPayload.self, from: Data(zero.utf8))
        XCTAssertFalse(z.resolvedEffectiveJS)

        // 响应头解析：缺失/非法按 0/禁 JS
        let meta = ArtifactHTMLMeta.fromHeaders(policyVersion: "abc", effectiveJS: "yes", imageIDs: "bad,123e4567-e89b-42d3-a456-426614174000", etag: "\"e\"")
        XCTAssertEqual(meta.policyVersion, 0)
        XCTAssertFalse(meta.effectiveJS)
        XCTAssertEqual(meta.imageIDs, ["123e4567-e89b-42d3-a456-426614174000"])
        let meta2 = ArtifactHTMLMeta.fromHeaders(policyVersion: "1", effectiveJS: "1", imageIDs: "", etag: nil)
        XCTAssertTrue(meta2.effectiveJS)
        // 304 保留缓存模式（缺头继承）
        let cached = ArtifactHTMLMeta(policyVersion: 1, effectiveJS: true, imageIDs: ["123e4567-e89b-42d3-a456-426614174000"], etag: "\"v1\"")
        let kept = ArtifactHTMLMeta.forResponse(statusCode: 304, policyVersion: nil, effectiveJS: nil, imageIDs: nil, etag: nil, cached: cached)
        XCTAssertEqual(kept.policyVersion, 1)
        XCTAssertTrue(kept.effectiveJS)
        XCTAssertEqual(kept.etag, "\"v1\"")
        // 200 缺头不回退缓存
        let fresh = ArtifactHTMLMeta.forResponse(statusCode: 200, policyVersion: nil, effectiveJS: nil, imageIDs: nil, etag: nil, cached: cached)
        XCTAssertEqual(fresh.policyVersion, 0)
        XCTAssertFalse(fresh.effectiveJS)
        XCTAssertTrue(fresh.imageIDs.isEmpty)
    }

    // P1 回归：viewIdentity 用整页摘要，同长度/同首尾/中间不同也必须不同
    func testRenderSpecIdentityDetectsMiddleChange() {
        let prefix = "<!doctype html><html><head><meta charset=\"utf-8\"/><meta http-equiv=\"Content-Security-Policy\" content=\"" + ArtifactCSP.v1 + "\"/></head><body>"
        let suffix = "</body></html>"
        let a = ArtifactRenderSpec(html: prefix + "color:#333;" + String(repeating: "x", count: 500) + suffix, policyVersion: 1, effectiveJS: false, imageIDs: [])
        let b = ArtifactRenderSpec(html: prefix + "color:#444;" + String(repeating: "x", count: 500) + suffix, policyVersion: 1, effectiveJS: false, imageIDs: [])
        XCTAssertEqual(a.html.count, b.html.count)
        XCTAssertNotEqual(a.viewIdentity, b.viewIdentity)
        XCTAssertEqual(a.contentDigest.count, 64)
        let c = ArtifactRenderSpec(html: a.html, policyVersion: 1, effectiveJS: true, imageIDs: [])
        XCTAssertNotEqual(a.viewIdentity, c.viewIdentity)
        let d = ArtifactRenderSpec(html: a.html, policyVersion: 1, effectiveJS: false, imageIDs: ["123e4567-e89b-42d3-a456-426614174000"])
        XCTAssertNotEqual(a.viewIdentity, d.viewIdentity)
        // policy_version=0 时 effective_js 被压回 false
        let v0 = ArtifactRenderSpec(html: "<p>x</p>", policyVersion: 0, effectiveJS: true, imageIDs: [])
        XCTAssertFalse(v0.effectiveJS)
    }

    // S-02：基线占位填充只替换占位，不误伤脚本里的 </head>
    func testBaselinePlaceholderFillOnly() {
        let html = #"<!doctype html><html><head><meta charset="utf-8"><style id="xh-baseline"></style><script>var s="</head>";</script></head><body><p>x</p></body></html>"#
        let out = ArtifactHTMLPolicy.prepareHTML(html, policyVersion: 1)
        XCTAssertTrue(out.contains("<style id=\"xh-baseline\">\(artifactBaselineCSS)</style>"))
        XCTAssertTrue(out.contains("<script>var s=\"</head>\";</script>"))
        XCTAssertEqual(out.components(separatedBy: "<style id=\"xh-baseline\">").count - 1, 1)
        // 没有占位的 v1 HTML 原样返回（不再额外拼标签）
        let noPh = "<html><head></head><body>x</body></html>"
        XCTAssertEqual(ArtifactHTMLPolicy.prepareHTML(noPh, policyVersion: 1), noPh)
        // v0 老页沿用旧注入（head 开头插 charset+baseline）
        let legacy = "<html><head><title>T</title></head><body>x</body></html>"
        let v0 = ArtifactHTMLPolicy.prepareHTML(legacy, policyVersion: 0)
        XCTAssertTrue(v0.contains("<head><meta charset=\"utf-8\"><style>\(artifactBaselineCSS)</style><title>T</title>"))
    }

    // S-03：静态导出选择 static=1；CSP 头分版本
    func testStaticExportAndCSPHeaders() {
        XCTAssertEqual(ArtifactHTMLPolicy.staticExportPath(id: "a1"), "/api/artifacts/a1/html?static=1")
        let v1 = ArtifactHTMLPolicy.contentSecurityPolicy(effectiveJS: true)
        XCTAssertTrue(v1.hasPrefix("sandbox allow-scripts; frame-ancestors 'none'; "))
        XCTAssertTrue(v1.contains("script-src 'unsafe-inline'"))
        let off = ArtifactHTMLPolicy.contentSecurityPolicy(effectiveJS: false)
        XCTAssertTrue(off.hasPrefix("sandbox; frame-ancestors 'none'; "))
        XCTAssertTrue(off.contains("script-src 'none'"))
        let headers = ArtifactHTMLPolicy.pageResponseHeaders(effectiveJS: false)
        XCTAssertEqual(headers["X-Content-Type-Options"], "nosniff")
        XCTAssertEqual(headers["Cache-Control"], "no-store")
        XCTAssertEqual(headers["Referrer-Policy"], "no-referrer")
        XCTAssertEqual(headers["Permissions-Policy"], ArtifactCSP.permissionsPolicy)
        XCTAssertTrue(headers["Content-Security-Policy"]?.contains("script-src 'none'") == true)
        XCTAssertTrue(ArtifactCSP.permissionsPolicy.contains("camera=()"))
        XCTAssertTrue(ArtifactCSP.permissionsPolicy.contains("usb=()"))
    }

    // S-04：image 白名单解析/校验（UUID + 本页白名单）
    func testImageWhitelist() {
        let good = "123e4567-e89b-42d3-a456-426614174000"
        let other = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        let allowed: Set<String> = [good]
        XCTAssertTrue(ArtifactHTMLPolicy.isAllowedImageID(good.uppercased(), whitelist: allowed))
        XCTAssertFalse(ArtifactHTMLPolicy.isAllowedImageID(other, whitelist: allowed))
        XCTAssertFalse(ArtifactHTMLPolicy.isAllowedImageID("not-a-uuid", whitelist: allowed))
        XCTAssertEqual(ArtifactHTMLPolicy.allowedImageID(from: URL(string: "image:\(good)"), whitelist: allowed), good)
        XCTAssertNil(ArtifactHTMLPolicy.allowedImageID(from: URL(string: "image:\(other)"), whitelist: allowed))
        XCTAssertNil(ArtifactHTMLPolicy.allowedImageID(from: URL(string: "https://evil/x.png"), whitelist: allowed))
        XCTAssertNil(ArtifactHTMLPolicy.allowedImageID(from: URL(string: "image:../x"), whitelist: allowed))
        XCTAssertEqual(ArtifactHTMLPolicy.normalizedImageIDs([good, good, "x", other]).count, 2)
    }

    // S-05：导航策略 URL 矩阵
    func testNavigationPolicyMatrix() {
        let base = ArtifactHTMLPolicy.pageURL
        var p = ArtifactNavigationPolicy(baseURL: base)
        XCTAssertTrue(p.allows(base)) // 初始加载
        XCTAssertTrue(p.allows(URL(string: "xhan-artifact://page/index.html#sec2"))) // 页内锚点
        for bad in ["https://evil.example/", "http://evil.example/", "file:///etc/passwd", "data:text/html,<p>x</p>", "blob:https://x/1", "javascript:alert(1)", "xhanhelper://document/1", "image:123e4567-e89b-42d3-a456-426614174000", "about:blank"] {
            XCTAssertFalse(p.allows(URL(string: bad)), "跨文档导航应取消: \(bad)")
        }
        XCTAssertFalse(p.allows(nil))
        // about:blank 只作为首次加载白名单
        var p2 = ArtifactNavigationPolicy(baseURL: base)
        XCTAssertTrue(p2.allows(URL(string: "about:blank")))
        XCTAssertFalse(p2.allows(URL(string: "about:blank")))
        XCTAssertFalse(p2.allows(URL(string: "xhan-artifact://page/other.html")))
        XCTAssertFalse(p2.allows(URL(string: "xhan-artifact://page/index.html/extra")))
    }

    // S-08（纯逻辑部分）：离线一律禁 JS；在线按服务端 effective_js；kill switch 关后回静态
    func testCacheDisplaySpecs() {
        let html = "<html><head><style id=\"xh-baseline\"></style></head><body><script>x()</script></body></html>"
        let meta = ArtifactHTMLMeta(policyVersion: 1, effectiveJS: true, imageIDs: ["123e4567-e89b-42d3-a456-426614174000"])
        let offline = ArtifactHTMLPolicy.displaySpec(html: html, meta: meta, online: false)
        XCTAssertFalse(offline.effectiveJS)
        XCTAssertTrue(offline.html.contains(artifactBaselineCSS))
        XCTAssertEqual(offline.policyVersion, 1)
        let online = ArtifactHTMLPolicy.displaySpec(html: html, meta: meta, online: true)
        XCTAssertTrue(online.effectiveJS)
        let killed = ArtifactHTMLPolicy.displaySpec(html: html, meta: ArtifactHTMLMeta(policyVersion: 1, effectiveJS: false), online: true)
        XCTAssertFalse(killed.effectiveJS)
        let v0 = ArtifactHTMLPolicy.displaySpec(html: html, meta: ArtifactHTMLMeta(policyVersion: 0, effectiveJS: true), online: true)
        XCTAssertFalse(v0.effectiveJS)
        XCTAssertEqual(online.allowedImageIDs, ["123e4567-e89b-42d3-a456-426614174000"])
    }

    // S-06：导入结果 / warnings 解码与展示文案
    func testImportResponseDecodeAndWarnings() throws {
        let json = #"{"document":{"id":"d1","title":"笔记","tags":"导入","audience":"finished","status":0,"conversation_id":null,"created_at":"2026-12-21T10:00:00Z"},"warnings":[{"code":"removed_external_image","message":"已移除外链图片","count":2}]}"#
        let resp = try JSONDecoder().decode(DocumentImportResponse.self, from: Data(json.utf8))
        XCTAssertEqual(resp.document.title, "笔记")
        XCTAssertEqual(resp.document.audience, "finished")
        XCTAssertNil(resp.document.conversationId)
        XCTAssertEqual(resp.warnings.first?.displayText, "已移除外链图片（2）")
        XCTAssertEqual(resp.warnings.first?.id, "removed_external_image|已移除外链图片")

        let artJSON = #"{"artifact":{"id":"a1","title":"页","summary":"摘要","tags":"导入","policy_version":1,"effective_js":false,"conversation_id":"","created_at":"2026-12-21T10:00:00Z"},"warnings":[]}"#
        let art = try JSONDecoder().decode(ArtifactImportResponse.self, from: Data(artJSON.utf8))
        XCTAssertEqual(art.artifact.policyVersion, 1)
        XCTAssertEqual(art.artifact.effectiveJS, false)
        XCTAssertEqual(art.artifact.conversationId, "")
        XCTAssertTrue(art.warnings.isEmpty)
    }

    // S-07：导入队列（扩展名分流、≤30、并发 ≤2、取消、重复、部分失败、重试）
    func testImportPlannerRoutingAndLimit() {
        var urls: [URL] = []
        for i in 0..<35 { urls.append(URL(fileURLWithPath: "/tmp/f\(i).md")) }
        urls.append(URL(fileURLWithPath: "/tmp/page.html"))
        urls.append(URL(fileURLWithPath: "/tmp/page.htm"))
        urls.append(URL(fileURLWithPath: "/tmp/bad.txt"))
        let plan = ImportPlanner.makePlan(urls: urls)
        XCTAssertEqual(plan.jobs.count, 30)
        XCTAssertEqual(plan.jobs.filter { $0.kind == .document }.count, 30)
        XCTAssertEqual(plan.rejections.filter { $0.reason.contains("最多") }.count, 5 + 2) // 35-30 md + 2 html
        XCTAssertEqual(plan.rejections.filter { $0.reason.contains("不支持") }.count, 1)
        XCTAssertEqual(ImportPlanner.kind(for: URL(fileURLWithPath: "/tmp/X.MARKDOWN")), .document)
        XCTAssertEqual(ImportPlanner.kind(for: URL(fileURLWithPath: "/tmp/X.HTML")), .artifact)
        XCTAssertNil(ImportPlanner.kind(for: URL(fileURLWithPath: "/tmp/x.pdf")))
        // 面板级类型过滤
        let docOnly = ImportPlanner.makePlan(urls: [URL(fileURLWithPath: "/tmp/a.md"), URL(fileURLWithPath: "/tmp/b.html")], allowedKinds: [.document])
        XCTAssertEqual(docOnly.jobs.map(\.fileName), ["a.md"])
        XCTAssertEqual(docOnly.rejections.count, 1)
        // 重名文件不去重（服务端也不去重）
        let dup = ImportPlanner.makePlan(urls: [URL(fileURLWithPath: "/tmp/x.md"), URL(fileURLWithPath: "/tmp/x.md")])
        XCTAssertEqual(dup.jobs.count, 2)
        XCTAssertNotEqual(dup.jobs[0].id, dup.jobs[1].id)
    }

    func testImportRunnerConcurrencyPartialFailureAndRetry() async {
        let jobs = (0..<7).map { ImportJob(id: "j\($0)", url: URL(fileURLWithPath: "/tmp/f\($0).md"), kind: .document, fileName: "f\($0).md") }
        let plan = ImportPlan(jobs: jobs, rejections: [ImportRejection(fileName: "bad.txt", reason: "不支持的文件类型")])
        final class Tracker {
            var active = 0
            var maxActive = 0
        }
        let tracker = Tracker()
        let runner = ImportBatchRunner(maxConcurrency: 2) { job in
            tracker.active += 1
            tracker.maxActive = max(tracker.maxActive, tracker.active)
            try? await Task.sleep(nanoseconds: 20_000_000)
            tracker.active -= 1
            if job.fileName == "f2.md" { return .failure("服务端拒绝") }
            if job.fileName == "f5.md" { return .failure("网络错误") }
            return .success(warnings: job.fileName == "f0.md" ? [ImportWarning(code: "x", message: "提示", count: 1)] : [])
        }
        let result = await runner.run(plan: plan)
        XCTAssertLessThanOrEqual(tracker.maxActive, 2)
        XCTAssertEqual(result.succeeded, 5)
        XCTAssertEqual(result.failedJobs.count, 2)
        XCTAssertEqual(result.failures.count, 3) // 2 请求失败 + 1 校验拒绝
        XCTAssertEqual(result.summaryText, "成功 5 / 失败 3")
        XCTAssertEqual(result.warnings.count, 1)
        XCTAssertEqual(result.rejections.count, 1)

        // 重试：只重跑失败项，已成功保留
        let retryRunner = ImportBatchRunner(maxConcurrency: 2) { job in
            .success(warnings: [])
        }
        let retried = await retryRunner.retry(result: result)
        XCTAssertEqual(retried.succeeded, 7)
        XCTAssertTrue(retried.failedJobs.isEmpty)
        XCTAssertEqual(retried.failures.count, 1) // 校验拒绝不可重试，仍保留
        XCTAssertEqual(retried.rejections.count, 1)
    }

    func testImportRunnerCancellation() async {
        let jobs = (0..<10).map { ImportJob(id: "j\($0)", url: URL(fileURLWithPath: "/tmp/f\($0).md"), kind: .document, fileName: "f\($0).md") }
        let plan = ImportPlan(jobs: jobs, rejections: [])
        let runner = ImportBatchRunner(maxConcurrency: 1) { _ in
            try? await Task.sleep(nanoseconds: 40_000_000)
            return .success(warnings: [])
        }
        let task = Task { await runner.run(plan: plan) }
        try? await Task.sleep(nanoseconds: 20_000_000)
        task.cancel()
        let result = await task.value
        XCTAssertLessThan(result.succeeded, 10)
        XCTAssertGreaterThan(result.succeeded, 0)
        XCTAssertTrue(result.failures.contains { $0.message == "已取消" })
    }

    // S-11 / S-12：导出走 static=1、WebView 接线与 UIDelegate/导航开关清单（源码守卫）
    func testSourceWiringChecklist() throws {
        var dir = URL(fileURLWithPath: #filePath)
        var root: URL?
        for _ in 0..<12 {
            dir = dir.deletingLastPathComponent()
            if FileManager.default.fileExists(atPath: dir.appendingPathComponent("client/xHelper/xHelper/Shared").path) {
                root = dir
                break
            }
        }
        let repo = try XCTUnwrap(root, "找不到仓库根")
        func read(_ rel: String) throws -> String {
            try String(contentsOf: repo.appendingPathComponent("client/xHelper/xHelper/Shared/" + rel), encoding: .utf8)
        }
        let coordinator = try read("Services/ArtifactOpenCoordinator.swift")
        XCTAssertTrue(coordinator.contains("staticVariant: true"))
        XCTAssertFalse(coordinator.contains("injectingBaseline"))
        XCTAssertTrue(coordinator.contains("online: false"))
        XCTAssertTrue(coordinator.contains("online: true"))

        let view = try read("Views/HTMLArtifactView.swift")
        for needle in [
            "config.websiteDataStore = .nonPersistent()",
            "prefs.allowsContentJavaScript = spec.effectiveJS",
            "webView.allowsBackForwardNavigationGestures = false",
            "webView.allowsLinkPreview = false",
            "webView.uiDelegate = coordinator.uiDelegate",
            "createWebViewWith configuration",
            "runOpenPanelWith parameters",
            "requestMediaCapturePermissionFor origin",
            "ArtifactNavigationPolicy",
            "ArtifactHTMLPolicy.pageResponseHeaders(effectiveJS: effectiveJS)",
            "ArtifactImageService.shared.makeHandler(allowedImageIDs: spec.allowedImageIDs)",
            "decisionHandler(.cancel)",
            "requestDeviceOrientationAndMotionPermissionFor origin",
        ] {
            XCTAssertTrue(view.contains(needle), "HTMLArtifactView 缺接线: \(needle)")
        }
        XCTAssertFalse(view.contains("XH_BRIDGE"))
        XCTAssertFalse(view.contains("add(self")) // 不注册任何 script message handler
        // 回归：自定义 scheme 响应在 WKNavigationResponse 里是 NSURLResponse，不能按 HTTPURLResponse.statusCode 校验（否则整页被 cancel）
        XCTAssertFalse(view.contains("navigationResponse.response as? HTTPURLResponse"))
        XCTAssertTrue(view.contains("navigationResponse.response.url?.scheme?.lowercased() == ArtifactHTMLPolicy.pageScheme"))

        let pdf = try read("Services/DocumentPDFExporter.swift")
        for needle in [
            "allowScripts: false",
            "prefs.allowsContentJavaScript = allowScripts",
            "script-src 'nonce-__NONCE__'",
            "webView.uiDelegate = uiDelegate",
            "decidePolicyFor navigationAction",
            "function harden(root)",
            "var kill = 'script, iframe, object, embed, link, meta, base, form, style'",
        ] {
            XCTAssertTrue(pdf.contains(needle), "DocumentPDFExporter 缺接线: \(needle)")
        }
        let reader = try read("Views/DocumentReaderView.swift")
        XCTAssertTrue(reader.contains("var kill = 'script, iframe, object, embed, link, meta, base, form, style'"))
        XCTAssertTrue(reader.contains("img-src 'self' data: blob:"))
        let api = try read("Services/APIClient.swift")
        XCTAssertTrue(api.contains("makeMultipartFileRequest"))
        XCTAssertTrue(api.contains("X-Artifact-Effective-JS"))
        // 客户端不直接拼接基线到 v1 canonical（只由 ArtifactHTMLPolicy 填占位）
        XCTAssertFalse(api.contains("xh-baseline"))
    }

    func testImportFileReaderLimits() throws {
        let tmp = FileManager.default.temporaryDirectory.appendingPathComponent("import-test-\(UUID().uuidString).md")
        try Data("hello".utf8).write(to: tmp)
        defer { try? FileManager.default.removeItem(at: tmp) }
        XCTAssertEqual(try ImportFileReader.read(url: tmp), Data("hello".utf8))
        let big = FileManager.default.temporaryDirectory.appendingPathComponent("import-big-\(UUID().uuidString).md")
        try Data(repeating: 0x61, count: (2 << 20) + 1).write(to: big)
        defer { try? FileManager.default.removeItem(at: big) }
        XCTAssertThrowsError(try ImportFileReader.read(url: big)) { err in
            XCTAssertTrue(err.localizedDescription.contains("2MB"))
        }
    }
}
