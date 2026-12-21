# 桌面导入 + 灵阅安全 HTML Profile v1 — 实施与验证记录（2026-12-21）

> 配套：`design.md`（v2）、`test-cases.md`（v2）
> 说明：本文件记录当前 worktree 实际跑过的验证与未验项；**`artifact.allow_scripts` 仍为默认 false**（上线前必须按 test-cases §9 完成探针与 iOS 设施再开启）。

## 已执行并通过

| 项 | 结果 |
|---|---|
| `make ci`（`go build` / `go vet` / cover） | 通过；总覆盖率 85.78%（≥80%）；`internal/util/htmlpolicy` 86.5%（CSS 清洗/编码/限额/fixed point 均有单测）；`controller` 新主流程 `serveArtifactContent`/`ServeContent`/`GetArtifact`/`ServeArtifactHTML`/`RenderArtifactURL` 100%，`ImportDocument` 96.9%，`ImportArtifact` 88%+（剩余为不可达/DB 中断分支） |
| `make ci-frontend`（`node --test` + `vite build`） | 通过；170 个 node 测试全绿（含 sandbox iframe 属性、非首次 load 复位、Markdown 外链图过滤、canonical 守卫脚本语法/storage shim/WebRTC 禁用回归）；vite build + PWA 生成成功 |
| `swift test`（SwiftPM） | 通过；新增 `ArtifactPolicyCoreTests` 13 例（元数据解码/缺省与非法、基线占位填充、CSP/响应头、导航矩阵、image 白名单、离线禁 JS/304 保留、导入结果与 warnings、导入队列分流/≤30/并发≤2/取消/重试、static 导出接线守卫、`viewIdentity` 改版碰撞回归），`ArtifactHTMLCacheTests` 7 例（含 policy 元数据落盘/坏 meta 降级），`APIRequestMultipartTests` 2 例 |
| `swiftc -typecheck` macOS（arm64-apple-macos26.3，`-default-isolation MainActor -D DEBUG`，真实桥接头 + DerivedData） | 通过（无 error） |
| `swiftc -typecheck` iOS Simulator（arm64-apple-ios26.0-simulator，`-default-isolation MainActor -D DEBUG`） | 通过（无 error） |
| `client/xHelper/scripts/check-reader-html.sh` | PASS（177 条断言；文档阅读器 harden 增补 `<style>` 后回归） |
| Go 服务端 2MB canonical 规范化性能（本机抽查） | `Normalize` 约 36–42ms/次（3 次），远低于 R-07 的 300ms 目标 |

## 本机临时 WKWebView 探针（macOS，非仓库常驻 harness）

用离屏 `WKWebView` + `WKURLSchemeHandler` 返回 `HTTPURLResponse`（CSP `sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; ...`）+ 本地 HTTP/UDP canary 实测（macOS 27.3 SDK 宿主）：

- 自定义 scheme 的 `HTTPURLResponse` CSP 头**被执行**：`window.origin === "null"`；`eval`/`new Function`/WASM 被拒；`fetch`/XHR/WebSocket/EventSource/外链 `img`/动态 `script`/`link`/`beacon`/表单/iframe 均未打到本地 canary（HTTP 命中 0）。
- 无守卫时 `RTCPeerConnection`/`WebTransport` 存在，STUN 可向本地 UDP canary 发出 5 个报文（证明 App 严格零外发依赖守卫禁用这些 API）；加载 canonical 守卫后两者为 `undefined`，无 UDP 报文；`localStorage` 为内存 shim（`setItem`→`getItem` 正常、无真实持久化）。
- 该探针为一次性本地验证，未作为自动 harness 入库；iOS 模拟器/真机、Web/分享的 Chromium/WebKit/Safari 矩阵尚未跑。

## 未验 / 阻塞项（不假装通过）

1. **iOS 探针设施缺失（P0 前置）**：仓库只有 macOS SwiftPM 靶与 macOS uitestd；iOS DEBUG 探针入口/真机运行未建，所以 **iOS `allowsContentJavaScript` 保持仅由 `effective_js=false` 控制（默认 kill switch 关闭），不开启 JS**。
2. **`artifact.allow_scripts` 开启门禁未过**：WK-01..14 全量、WK-08/09 最终复跑、B-01..11 真实浏览器最小安全矩阵（桌面 Chrome/Safari + iOS Safari + Android Chrome）、O-01..08（nginx/certbot/sudo/线上日志 grep）、R-01..R-08 真实 11 HTML + 4 MD 文件验收均未执行。
3. **下载/PDF 真机导出**：`?static=1` 无脚本静态变体与 Swift/Web 侧解析已有单测；PDF 离屏 WebView 禁 JS/导航守卫/CSP nonce/harden 已改并 typecheck + reader shell 回归，但 WK-11/12/13 真机 PDF 产物未跑。
4. **macOS App 导入 UI 交互**：NSOpenPanel 多选、拖拽、进度/结果面板、`uitestd` 新用例未在真机 Xcode 构建验证（仅 `swiftc -typecheck` 与 SwiftPM 纯逻辑测试通过）。
5. **Web/分享 D13 残余**：iframe 自导航/自身内容经 URL 外发/钓鱼仅按设计接受并记录；真实浏览器残余矩阵与性能 B-09/B-10 未测。
6. **残留 P3**：Markdown 链接 label 内嵌套图片语法（`[![alt](外链)](...)`）存储内容未递归改写（渲染端 Web 图片规则 + App CSP/harden 已兜底）；列表项内相对缩进 + 空行的懒续行仍按缩进代码保留（同上，渲染端兜底）。

## 评审与提交

- 评审第 1 轮（`2e51c4d1`）：P1 ×2（gin.Logger raw query 泄漏、nginx 80 块 access_log）、P2 ×4（Markdown 引用式图片/alt+label 内 HTML/懒续行、DOM 节点闸豁免口、覆盖不足）已全部修复。
- 评审第 2 轮（`568eca35`）：复核确认修复；提出 P1（`viewIdentity` 首尾+长度哈希碰撞导致改版后右屏不刷新）已改为整页 SHA-256 内容摘要 + 元数据并补碰撞单测；另 P3 CSS `image()` 已补剥除。
- 自查发现并修复：canonical 守卫脚本存在语法错误（`catch` 前缺花括号）→ 重写守卫脚本并新增 node 语法/shim 回归测试；WK 探针复跑确认 storage shim/WebRTC 禁用生效。

## 2026-12-21 追加：常驻探针资产 + iOS DEBUG 探针入口 + dev 开启 allow_scripts

- `conf/config.dev.yaml` 打开 `artifact.allow_scripts: true`（base/prod 仍默认 false；重启生效），dev 测试服已重启并加载。
- 新建 `client/xHelper/scripts/sandbox-probe/`：`fixtures/`（11 HTML + 4 MD + 1 阳性对照 + 7 个 invalid 失败样本）+ `fixtures/manifest.json`（sha256/kind/断言/warnings 期望/canary 参数）、`canary_server.py`（HTTP+UDP STUN canary + fixtures/canonical/sandbox/wrapper 托管）、`prepare_fixtures.py`、`probe-macos.swift` + `run-macos.sh`、`web/`（Playwright 1.66.1 pin + `run-web.mjs`）、`README.md`。
- 新增 `server/cmd/sandbox-normalize`：离线复用 `htmlpolicy.NormalizeBytes` 生成探针 canonical（与导入同一入口）。
- 新增 iOS DEBUG-only `SandboxProbeView`（`Shared/Views/SandboxProbeView.swift`，`xHelper/App.swift` 按 `-XHanSandboxProbe` / `XHAN_SANDBOX_PROBE=1` 切入），复用生产 `makeArtifactWebView` 沙箱接线，跑同一 fixtures 并输出 `gate-ios-wk.json`；`swiftc -typecheck`（iOS Simulator flags）通过，真机运行待用户在 Xcode 执行。
- **探针发现并修复生产 bug**：`HTMLArtifactView` 的 `decidePolicyFor navigationResponse` 原先要求 `response as? HTTPURLResponse` 且 statusCode==200；实测 WKWebView 给自定义 scheme 的导航响应是 `NSURLResponse`（statusCode 不可得），导致所有页面被 cancel 成空白。已改为校验 main-frame + `canShowMIMEType` + scheme；`ArtifactPolicyTests` 源守卫加回归断言。
- 实测：`prepare_fixtures.py` 通过；`./run-macos.sh` **12/12 PASS**（含阳性对照命中、strict 0 命中、H10 residual）；`web/run-web.mjs` Chromium 161 + WebKit 27.2 各 **12/12 PASS**（H10 residual `/meta-refresh` 命中 1 次，D13 记录）；H09 的动态 meta refresh 按 D13 归入 H10 residual。
- 仍待你侧：iOS 真机/模拟器实跑探针、真实 Safari/iOS Safari/Android Chrome B-11 矩阵、可信 HTTPS canary/CA、线上 nginx/certbot 与 R-01/R-02 真实导入记录。

## 2026-12-21 追加：B-11 桌面 Chrome 矩阵 + R-01/R-02 导入试跑

- 新增 `client/xHelper/scripts/sandbox-probe/import_fixtures.py`（校验 sha256 → 替换 canary/nonce → 调导入 API → 对照 manifest 断言 → 可选建分享）与 `web/run-b11.mjs`（真实 Google Chrome `channel=chrome` 跑 H00 阳性对照、H01/H08/H09 分享 strict、H10 residual、B-07 直链、B-03 宿主隔离、B-05 Web 复位，输出 gate + 截图）。
- dev 测试账号：4/4 MD + 11/11 HTML 导入成功（policy_version=1、effective_js=true、标签「导入」、空会话、warnings 含 manifest 期望项）；失败批次 7/7 400 中文安全文案。
- B-11 桌面 Chrome（macOS 27.2.1 + Chrome 159.0.8154.108）**8/8 PASS**：阳性对照命中 2；H01/H08/H09 strict canary 0 命中；H10 residual iframe 自导航 chrome-error、父页未变、canary 0；B-07 直链 origin=null、cookie 不可读、响应头精确；B-03 iframe sandbox allow-scripts、宿主隔离、跨源 Cookie 请求 403/同源 200；B-05 二次 load 复位 + 重新打开重新取 render-url（2 次）。证据：`.opencode/html/desktop-import-probes/20261221-1/`（`matrix.md` / `chrome/gate-b11-chrome.json` / 截图 / `canary.log`）。
- 范围：按用户要求只做桌面 Chrome；桌面 Safari、Android Chrome、iOS Safari 跳过未验。dev 为本地 HTTP，未验可信 HTTPS canary/CA 与线上 nginx/certbot。
