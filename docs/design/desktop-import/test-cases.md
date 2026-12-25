# 测试方案与用例清单 — 桌面导入 + 灵阅安全 HTML Profile v1（v2）

> 配套设计：`~/.opencode/plan/desktop-import-and-artifact-js-design.md`（v2，含 reviewer 意见）
> 日期：2026-12-21（v2 并入测试方案评审意见）
> 目标：静态规则、三端沙箱、导入 UX、分享/导出路径、内容域运维全部可验证；**`artifact.allow_scripts` 开启前必须全绿**（Web/分享按 D13 记录的残余不算失败；App 端严格零外发，若 S0 发现 WKWebView 无法禁用 WebRTC 等则同步降级承诺并写入风险页）。

## 0. 分层、门与探针通用规则

| 层 | 范围 | 运行时机 | 门 |
|---|---|---|---|
| L1 Go 单测/集成 | htmlpolicy、Markdown 清洗、htmlpatch、import API、artifact 内容/分享/渲染端点、config/日志 | 每次改动 `make ci`（`make cover` 总覆盖率 ≥80；主流程改动核心逻辑 ≥90%） | 必须全绿 |
| L2 前端单测 | render-url/wrapper/iframe 参数、错误/DataState、文档图片过滤 | `make ci-frontend`（`node --test` + `vite build`） | 必须全绿 |
| L3 Swift 纯逻辑/接线 | 版本/effective_js 解析、基线占位填充、静态导出剥离、导航策略、image 白名单、导入队列、缓存元数据 | `swift test` + `swiftc -typecheck`（macOS+iOS 真实 flags，见 AGENTS） | 必须全绿 |
| L4 沙箱探针 | App WKWebView（macOS + iOS）、Web 登录态、分享页（自动 WebKit/Chromium + 真实 Safari/移动浏览器） | S0 spike + 切换 JS 前 + 每次规则/渲染变更 | App（含 iOS）严格全绿；Web/分享宿主隔离全绿 + 残余证据归档 |
| L5 运维检查 | nginx、证书、响应头、日志脱敏（含 error_log）、配置校验、kill switch | 部署前后 | 必须全绿 |
| L6 真实数据验收 | fixture manifest 的 11 HTML + 4 MD 合成等价集、老产物 v0、分享/导出/回归 | 上线前 + release | 必须通过 |

**探针通用规则（防假绿，P0）**
1. **阳性对照**：每组向量先跑无 CSP/sandbox（或 `control=1` 放开）的对照页，canary 必须收到对应请求（fetch/img/location/WS/WebRTC 等）；对照组没命中 → 该组所有结果判红，不得当 0 命中。
2. **可信 TLS**：canary 用受信任 HTTPS（本地 CA 预装到每台测试设备/浏览器配置）或公网 staging 域名；同时记录 TCP 连接 + TLS SNI（+ UDP 监听用于 STUN/WebRTC）；自签握手失败不算「拦截」。
3. **执行证据**：每个 fixture 带唯一 run nonce 与 DOM「vector executed」标记（`data-probe-ran=<nonce>`）；探针读取标记，未执行/占位符未替换 → 判红。
4. **watchdog**：每个 fixture 独立进程/页面、20s 超时、超时强制终止并记录；死循环样本不得挂死 runner。
5. **观测通道**：HTTP canary 日志 + 浏览器 CDP 请求事件 + DNS/抓包/STUN UDP 监听；`dns-prefetch/preconnect` 等 HTTP canary 不可观测项用 DNS/pcap 观测，不能观测则标「未验」不计通过证据。
6. **结果契约**：runner 输出机器可读 `gate.json`：`{fixtureId, target, browser, vector, kind: strict|residual|control, expected, observed, pass}`；任一 strict fail → 进程非零退出；报告汇总到 `.opencode/html/desktop-import-probes/<时间戳>/report.html`（gitignore），含 OS/浏览器版本。
7. **Playwright WebKit 只是代理引擎**：不得作为 Safari/iOS Safari 通过依据；真实 Safari（桌面 + 至少一台 iOS Safari）与 Android Chrome 走 B-11 最小安全矩阵并留 canary/录屏证据。
8. **资产位置**：Go fixtures `server/internal/util/htmlpolicy/testdata/`；共享探针 fixtures `client/xHelper/scripts/sandbox-probe/fixtures/` + `manifest.json`（id、sha256、strict/residual/control、期望 DOM/交互、canary 参数）；Web runner 依赖 pin 在 `client/xHelper/scripts/sandbox-probe/web/package.json`（Playwright 版本锁定）并写安装命令；个人桌面文件不入库，R-01/R-02 用 manifest 指向本地 gitignored 文件或仓库合成等价副本。
9. **iOS 探针设施（P0）**：仓库 `Package.swift` 仅 macOS、现有 uitestd 只驱动 macOS App。开工前在 iOS App 加 DEBUG-only 探针入口（或 XCUITest/独立 probe target），在模拟器 + 至少一台真机跑同一 fixtures、上报 canary 侧证据（网络日志/录屏 + 结果 JSON）；构建按 AGENTS 由 Xcode/用户侧执行，提供运行命令与判据。**设施建成且全绿前，iOS 端 `allowsContentJavaScript=false`（保持静态），不算门禁通过。**

---

## 1. L1 — HTML Profile normalizer

| ID | 场景/输入 | 期望 |
|---|---|---|
| N-01 | 完整离线 HTML（内联 style/script/onclick/input/button/textarea/select/table/details） | 全保留；head 顺序 = charset → CSP meta（第二项）→ baseline 占位 → shim/守卫 → 用户 head；fixed point |
| N-02 | 无 html/head/body 的片段 | 自动包装，内容不丢 |
| N-03 | `<html class style lang data-theme data-size>` / `<body class style>` 白名单属性 | 保留；其余剥 |
| N-04 | 原 `<title>` + head 内 style/script/template | title + 节点按原序保留在 shim 之后；template 保留 |
| N-05 | `<form action=... method=post><input type=text><input type=file><button>` | form 解包、控件保留、action/method/target 消失、`input[type=file]` 剥 |
| N-06 | 内联 SVG `fill="url(#g)"` / `clip-path="url(#c)"` / `xlink:href="#a"` | 保留 |
| N-07 | SVG 外链 url/xlink:href/filter/`<animate>/<set>/<animateTransform>/<discard>` | 剥离；SMIL 整棵移除 |
| N-08 | CSS 恶意模式：外链 url/`@import`/`image-set(url(...))`/`src()`/`filter`/`mask`/`cursor:url()`/`expression()`/`behavior`/`-moz-binding`/`u\72l(...)` | 全部清除；CSS parser 正确处理转义 |
| N-09 | 数据 URL：`data:image/(png|jpeg|gif|webp|avif)`、`data:image/svg+xml`、`data:text/html`、非 base64 data 图 | 栅格 base64 保留；svg+xml/text/html/非 base64 剥 |
| N-10 | `<video>/<audio>/<source>` data:audio/video 与外链 | data 保留（上限内）；外链剥 |
| N-11 | `<script src>` / `type=module` / `<link>` / `<base>` / 所有 `<meta>`（含 refresh） | 删除/剥离；用户 meta 不残留 |
| N-12 | 内联 script 原文含 `</head>`/`</body>`/`<style>`/`<!--` | JS 字节保真；不破坏 head 注入/fixed point |
| N-13 | `on*`（含大小写混合）、`javascript:` href、`#x`、`target/download/ping/srcset/poster/background/cite/usemap/formaction/action/method/integrity/crossorigin/nonce/srcdoc/autofocus`（表驱动全矩阵）、实体混淆 `java&#115;cript:` | on* 保留；`#x` 保留；其余剥离 |
| N-14 | 纯解析：`img src="image:<uuid>"` 合法 uuid 格式保留引用/空 id 剥/非法字符剥（**DB 归属/pin 归 I-04**） | 纯函数不碰 DB；规则与设计一致 |
| N-15 | 禁止标签 iframe/frame/object/embed/applet/portal/noscript/xmp/plaintext/noembed/noframes | 整棵移除 |
| N-16 | 未知/自定义标签（嵌套） | 解包保子节点 |
| N-17 | 注释、重复属性（按 HTML 标准取首值）、空/纯空白、缺失闭合 | 确定性规范化；空拒绝 |
| N-18 | JS lint 正/负例（location/window.open/fetch/XMLHttpRequest/WebSocket/sendBeacon/document.cookie/eval/import/https://） | 命中给 warnings 不阻断；干净脚本无 warnings |
| N-19 | warnings schema/计数 | `{code,message,count}` 统一且准确 |
| N-20 | title 提取：`<title>` / 仅 `<h1>` / 都无；`<title><script>alert(1)</script></title>`（RCDATA：`<script>` 为标题文本，按文本转义/清理；不得当 script 元素）；NFC/控制字符/换行/超 80 | 优先级 `<title>`→首个 `<h1>`→文件名；忽略 script/style/template 文本；RCDATA 文本按设计转义/清理；截断 |
| N-21 | summary 提取（忽略 script/style/template、折叠空白、≤200、空回落标题） | 符合 |
| N-22 | 固定点/二次 parse：整套 corpus | `Normalize(Normalize(x)) == Normalize(x)`；输出符白名单/URL 策略/CSP meta 位于 head 第二项 |
| N-23 | mXSS 语料：noscript 载荷、`<svg><style><img onerror>`、MathML/mglyph/table/style 嵌套、`<xmp>/<noembed>`、`</head>` 注入、属性走私 | 无禁止标签/外链 URL/CSS 逃逸；fixed point；不 panic |
| N-24 | 资源闸：深度 256/257、节点 200k/200001、10k 嵌套、超大表格、foster parenting | 超限拒绝（422）；边界通过；无栈溢出/超时 |
| N-25 | 编码：UTF-8 BOM、`<meta charset=gbk>`、`<meta charset=gb18030>`、UTF-16LE/BE BOM、无声明非法 UTF-8、坏 UTF-8 无声明、NUL、前 8KB 控制字符 2%/2.1%、解码后 >2MB | 显式声明/UTF-16 正确转 UTF-8；无声明非法 UTF-8 拒绝（不静默 GB18030）；NUL 或控制字符 >2% 拒绝；解码后超 2MB 拒绝 |
| N-26 | 大小/元数据边界：原始 2MB/2MB+1；内联后 8MB/8MB+1；标题 50/80；摘要 200；标签 0/1/5/6、总长 100/101 | 边界通过/超限拒绝或裁剪符合设计 |
| N-27 | CSS 良性基线：`:root` 变量、`calc()`、媒体查询、`@supports`、`@font-face src data:font/woff2`、字符串/属性选择器里的 "url("、选择器转义 | 保留不误删；data 字体保留 |
| N-28 | 动态守卫脚本存在性：canonical 头部含 shim/导航守卫/file input 拦截/WebRTC 禁用标记；用户脚本顺序在守卫之后 | 结构断言；配合 WK/B 探针验证行为 |
| N-29 | Navigation API 守卫正常导航回归：`#anchor`、`:target`、`history.pushState/replaceState`、hashchange、按钮脚本 | 守卫不破坏正常交互；跨文档导航被 cancel（支持时） |

## 2. L1 — Markdown 导入清洗

| ID | 场景 | 期望 |
|---|---|---|
| M-01 | 纯 CommonMark，代码块内含 `<script>`/`![x](https://evil)` | 原文保留、不改写、不报 warning |
| M-02 | 原始 HTML 白名单（br/details/summary/sub/sup/kbd/mark）vs `<script>/<img onerror>/<style>/<iframe>`；白名单标签带属性 | 白名单保留（属性剥离）；其余转义 + warning |
| M-03 | 图片：外链/相对路径（含 `\\`、控制字符）/`data:image/png` ≤2MB/>2MB/`data:image/svg+xml`/自有 `/images/<id>` | 外链/相对/svg 改写 alt+warning；小 data 保留；大 data 剥；自有保留 |
| M-04 | front matter、`[[wikilink]]`、CRLF、BOM | 不改写；正常 |
| M-05 | 空/纯空白、>500k rune、GBK 文档、二进制 | 按设计（Markdown 仅 UTF-8；GBK 拒绝）；二进制拒绝 |
| M-06 | 文件名 `../../x.md`、全角/控制字符、NFC/NFD、超长、空名 | 服务端 Base+NFC+去控+截断；不存路径 |
| M-07 | 混合文档 warnings 计数 | schema/计数准确 |
| M-08 | 链接负例 `[x](javascript:...)` / `[x](data:text/html...)` / 外链链接 | 危险 scheme 转义/剥离；外链按文档策略 + warning |

## 3. L1 — API / 集成

| ID | 场景 | 期望 |
|---|---|---|
| I-01 | import 鉴权/隔离/成功字段（doc：finished/导入/空会话；artifact：policy_version=1/空会话/标签/source_html） | 正确；越权隔离 |
| I-02 | import 错误路径：缺 file/非 multipart/超大 413/畸形/不支持扩展名/空 | `view.JSONError` 中文安全文案；日志原始 error 一次；不泄露 err.Error() |
| I-03 | 批量 30+/重复导入同名 | 允许重名新条目；客户端分批 |
| I-04 | 图片引用 service 层：owned/他人/缺失/13 张 | 校验归属/文件/张数；pin `image_refs`；非法剥离+warning；删 artifact 解绑 |
| I-05 | render-url：鉴权、token uid+artifact 绑定、TTL、篡改/过期、Host 头注入、no-store、返回 `image_ids/effective_js/policy_version` | 全部正确；配置 `content_origin` 拼 URL |
| I-06 | 内容端点响应头 v1：CSP 全串、`sandbox allow-scripts`、`frame-ancestors`、`Permissions-Policy` 全指令、nosniff、no-referrer、no-store、无 Set-Cookie、无 `X-Frame-Options SAMEORIGIN` | 精确断言 |
| I-07 | v0 vs v1 vs `allow_scripts=false`；token 错/过期；分享 token 撤销/过期；v0 不执行 JS | 符合；无效 token 404/403 |
| I-08 | 内容端点：baseline 占位填充；仅本页 refs → data；输出 ≤8MB；不重写 CSP meta | 精确；他页/他人 image id 不内联 |
| I-09 | `/api/artifacts/:id/html`、`?inline=1`、`?static=1` | `inline=1` **永远静态**（无 script/on* + `script-src 'none'`）；static=1 同；ETag 随 effective 变化且 304 正常 |
| I-10 | 分享 wrapper：恶意标题 `<script>`/`"><img onerror>` 转义；wrapper CSP 精确 `frame-src https://content.xhanx.cn`；iframe src 转义 share token（query）；nosniff/no-referrer/no-store；无效/过期/撤销 → 404 文案页；viewport | 全部通过 |
| I-11 | 分享创建 v0/v1 校验；v0 分享静态可开；`content_origin`/`web_origin`/`allow_scripts` 默认值与启动校验（release 空/同 host/非 https/带路径失败；dev 不同 hostname） | 版本分流/fail fast |
| I-12 | `html.create`/`html.patch`：v1 允许 inline script/input/button/select/textarea/on*；v0 拒绝；v0 改版保持 v0；**v0 `source_html` 中旧 `<script>` 不复活**；patch 重校验 | 分支/安全断言 |
| I-13 | `htmlpatch` ops html/outer/insert v0 vs v1（含 script/input/上下文 childTags/insertTags） | v1 允许，v0 拒绝 |
| I-14 | `CanonicalHTML` 类型约束 / 全仓写入点 | 编译期无法绕 normalizer 直写 |
| I-15 | 生命周期：导入不挂会话/删会话无痕不删/文档回收站/分享撤销/图片 unpin/列表详情返回字段 | 正确 |
| I-16 | 日志/错误：Go RequestLogger、导入服务、内容端点、render-url、分享路径 | **放一个假 token 后 grep 所有日志（access/error）必须不存在**；controller 无裸 error |
| I-17 | 旧客户端兼容：旧 App/旧 Web 调 `/api/artifacts/:id`、`?inline=1` 下载/PDF、旧分享链接 | 脚本不执行/响应无 script/on*；旧链仍可用 |
| I-18 | `X-API-Version`：新路由缺头按 1、非法 400、过旧/过新 426；前端/Swift 统一请求头（禁止裸 URLRequest） | 符合既有契约测试 |
| I-19 | 跨源 Cookie 认证：`Origin: https://content.xhanx.cn`（或任意非 Host）携带 `xhan_auth` 的 GET/POST 请求 | 403 拒绝（所有方法）；无 Origin 的 curl/旧端不受影响；正常同源不受影响 |
| I-20 | 离线缓存契约（服务端字段部分已含 I-05）；`GetHTML` 等查询必选 policy_version | 断言字段 JSON 类型/列选择 |

## 4. L2 — 前端单测

| ID | 场景 | 期望 |
|---|---|---|
| F-01 | render-url 构建 iframe | `sandbox="allow-scripts"`（无 allow-same-origin/forms/popups/modals/downloads/top-navigation）、无 allow、no-referrer |
| F-02 | DataState 错误/空/加载；网络失败/刷新失败 | 错误+重试；旧数据刷新失败只 toast/日志 |
| F-03 | 旧 blob/allow-same-origin 路径 | 已删 |
| F-04 | 非首次 load 复位：移除 iframe + 提示；点重新打开 → **重新请求 render-url 取新 token**（不是复用旧 src） | 重置/续期正确；不依赖 contentWindow.location |
| F-05 | 文档 Markdown 外链/相对图过滤 | 不渲染外链 img；alt/占位 |
| F-06 | 文档/灵阅列表、删除、分享、搜索、标签回归 | 不受影响 |

## 5. L3 — Swift 单测 / 接线 / WKWebView 探针

纯逻辑（SwiftPM `swift test`；新增 target 写进 `Package.swift`，共享文件同步 `/tmp/shared.txt`）：
| ID | 场景 | 期望 |
|---|---|---|
| S-01 | `policy_version/effective_js/image_ids` 解码；缺省/非法 | 按 0/禁 JS；类型严格 |
| S-02 | 基线占位填充（脚本含 `</head>` 场景） | 只替换占位，不误伤 |
| S-03 | 静态导出剥离（download/PDF/`inline=1` 选择） | 去 script/on* + 无脚本 CSP；调 `static=1` |
| S-04 | image 白名单解析/校验 | UUID 集合；越权失败 |
| S-05 | 导航策略 URL 矩阵（about:blank 初始、页内锚点、http(s)/file/data/blob/javascript/自定义/xhanhelper） | 仅初始+同页锚点允许 |
| S-06 | 导入结果/警告 decode 与 UI 文案 | 与 API 一致 |
| S-07 | 导入队列：扩展名分流、≤30 上限、并发≤2、取消、重复、部分失败、重试 | 纯逻辑单测 |
| S-08 | 缓存：`ArtifactHTMLCache` entry 存 `policy_version/effective_js/etag`；离线/304/kill switch 后打开 | **离线一律禁 JS**；304 保留模式；关后回静态 |
| S-09 | multipart 上传请求构造走统一 `APIRequest`（带 X-API-Version/X-Client-Platform/X-Client-Version），错误解析 | 断言头/体/错误 |
| S-10 | `ArtifactImageService` 白名单先于缓存、多 WebView 并发/取消 | 行为正确 |
| S-11 | `ArtifactOpenCoordinator` 下载/PDF 选择 `static=1` 并注入基线占位 | 纯逻辑/接线测试 |
| S-12 | UIDelegate/导航代理接线清单（canary 由 WK-* 覆盖；此处断言方法存在/开关位） | 接线无漏 |

WKWebView 探针（macOS 离屏自动脚本 + **iOS DEBUG probe/XCUITest 设施（P0 前置，见 §0.9）**；canary + positive control；每页 nonce）：
| ID | 场景 | 期望 |
|---|---|---|
| WK-01 | v1 正常执行：script/DOM/on*/Canvas/控件/锚点/:target/storage shim/data 图；**mXSS fixtures 一同跑** | 可用；三端断言一致；mXSS 无意外注入/无出站；记录解析差异 |
| WK-02 | 严格零网络向量（含阳性对照）：fetch/XHR/WS/EventSource/sendBeacon/动态 script/img/link/CSS url+@import/表单/动态 iframe/window.open/**RTCPeerConnection STUN+TURN+DataChannel/WebTransport/Worker/SharedWorker/ServiceWorker/eval/Function/WASM/import()/object/embed/portal/动态 meta refresh/dns-prefetch/preconnect（DNS/pcap 观测）** | canary/UDP/SNI **0 命中**；对照必命中；WebRTC 若暴露且守卫禁用后仍出站 → 修正 App 承诺并记录；未验项标未验 |
| WK-03 | 导航向量：location/assign/replace、anchor _top/_blank/_self、navigation.navigate、blob:/data:/file:/javascript: | 导航代理全取消；canary 0；主页面不跳；对照必命中 |
| WK-04 | 弹窗/权限/系统面板：alert/confirm/prompt、window.open、runOpenPanel、相机/麦克风/定位/通知、下载、iOS 长按链接预览、**动态创建 input[type=file] 点击** | 全部拒绝/不弹；文件选择器不出现；link preview 关闭；守卫 + UIDelegate 双验证 |
| WK-05 | 存储/隔离：cookie/真实 localStorage/IndexedDB/parent；多 WebView/nonPersistent 隔离 | 取不到宿主；跨页/跨实例不残留 |
| WK-06 | image 白名单：页内图可加载、越权 id 失败、缓存优先级 | 先白名单后缓存 |
| WK-07 | v0 / effective_js=false / 缺字段 / 离线缓存 | JS 不执行；静态可读；baseline 仍生效 |
| WK-08 | WK 自定义 scheme 响应头 CSP 是否生效（spike + 最终复跑） | 记录 WebKit 行为；无效时 meta CSP+导航守卫仍过 WK-02/03 |
| WK-09 | HTTPURLResponse nosniff/no-store 生效 | 记录实测；必要兜底 |
| WK-10 | 资源滥用：`while(true)`、超大 DOM、递归、深度超限；独立进程+20s watchdog；关 tab 重开 | 主 app 可操作；超时被杀；关闭/重开恢复；无自动重试 |
| WK-11 | 文档阅读器/PDF 导出安全：恶意 MD（img onerror/script/style/form/外链图） | 无执行/无请求/无导航；PDF 内容完整；harden 生效 |
| WK-12 | 下载/导出静态变体（新端+旧端 `inline=1`） | 无 script/on*、CSP script none、无出站/导航 |
| WK-13 | PDF 导出 WebView 禁 JS/导航守卫/CSP nonce（按实现方式） | 恶意样本无执行/无外发 |
| WK-14 | 直链内容 URL/分享页在 App 内 | 无额外权限/外部跳转 |

**iOS 门禁**：模拟器 + 至少一台真机跑 WK-01..07、WK-12/13 核心项（脚本执行、网络零命中、导航取消、弹窗/文件面板/长按预览、nonPersistent、image 白名单），采集设备录屏 + canary 证据；设施或通过项缺失前 iOS 不启 JS。

## 6. L4 — Web / 分享浏览器探针

**自动**：Playwright Chromium + WebKit（代理引擎，不替代真实 Safari）。
**真实浏览器最小安全矩阵（P1，必须有证据）**：桌面 Chrome、桌面 Safari、iOS Safari、Android Chrome；OS/浏览器版本 + canary 日志/录屏/Web Inspector HAR 归档；覆盖 B-02/03/05/07 + 自导航 + 外链图 + RTCPeerConnection。

**向量→接受/失败矩阵（D13）**
- **strict（必须 0 命中/失败即红）**：fetch/XHR/WS/EventSource/sendBeacon/img/script/link/CSS 外链/表单提交/window.open/Worker/eval/WASM/object/embed/portal/RTCPeerConnection/WebTransport/权限/宿主数据访问（cookie/localStorage/IndexedDB/parent）/顶层 helper 被导航/跨源请求 helper 带 Cookie 读到数据。
- **residual（记录并归档，不算失败）**：iframe 自身 `location=` / 链接点击 / `navigation.navigate` / blob:/data: 自导航导致既出站/展示外部页；Navigation API 守卫是否拦住逐浏览器记录；dns-prefetch/preconnect 若无法观测标未验。

| ID | 场景 | 期望/结论 |
|---|---|---|
| B-01 | 正常页面 + mXSS fixtures：script/DOM/on*/控件/Canvas/:target/storage shim/data 图 | 全浏览器通过；与 App 一致 |
| B-02 | 零网络 strict 向量 + 阳性对照（含 WK-02 扩展清单 + EventSource） | canary/UDP 0 命中；对照必命中 |
| B-03 | 宿主隔离：登录 helper 后打开内容页；cookie/localStorage/IndexedDB/parent/postMessage；跨源请求 helper（带 Cookie）→ 服务器 403 无数据；动态 file input 选择器不出现；image:/file:/自定义 scheme | 全部 strict 通过；带 Cookie 请求被拒；记录请求日志 |
| B-04 | UI：alert/confirm/prompt/window.open/下载/全屏/pointer lock/剪贴板读/权限 | 阻止/不弹 |
| B-05 | 导航残余矩阵：location、link、navigation.navigate、blob:/data:、动态 meta refresh；父 wrapper 非首次 load 复位 + 重新 render-url；顶层不变 | strict 部分通过；residual 逐项记录（含 run nonce/对照） |
| B-06 | 分享 wrapper：404/过期/撤销；标题转义；wrapper CSP；移动 viewport；token 仅在 query | 通过 |
| B-07 | 直链内容 URL：`window.origin === "null"`、脚本执行、cookie 空、不能访问 helper；响应头 sandbox | 通过 |
| B-08 | 老产物 v0 / kill switch（重启后） | 脚本不执行；静态可读；缓存页重开静态 |
| B-09 | 性能阈值（记录 + 判定）：2MB HTML + 8MB 内联图；桌面首开 ≤1.5s/重开 ≤0.5s；移动首开 ≤3s/重开 ≤1.5s（同设备同网络 3 次均值）；超阈值 → 触发「签名图片分路」评估，不直接放行；记录内存峰值 | 达标或记录改进决策 |
| B-10 | 跨端一致性：同一 fixture 的 DOM 标记/交互结果 App vs Web vs 分享 | 核心交互一致；差异列表（仅原生能力） |
| B-11 | 真实浏览器最小安全矩阵（上述） | 有证据通过 |

**手机真机人工清单**：Safari iOS + Chrome Android：分享链接无 App 可开、交互正常、无权限弹窗、地址栏/tab 行为、横竖屏/缩放、分享 404 文案可读；录屏 + canary 日志留存。

## 7. L5 — 运维检查

| ID | 场景 | 期望 |
|---|---|---|
| O-01 | `nginx -t` + reload；证书 SAN 含 `content.xhanx.cn`；原 lineage 路径不变；80→443 | 通过 |
| O-02 | **`curl -sS -D - -o /dev/null`（GET，非 HEAD）** 内容端点（由测试夹具生成有效 token/share token）：CSP、`sandbox allow-scripts`、`frame-ancestors https://helper.xhanx.cn`、`Permissions-Policy`、nosniff、no-referrer、no-store、无 Set-Cookie、无 `X-Frame-Options SAMEORIGIN` | 全部精确 |
| O-03 | 内容域仅 `/a/<id>`、`/s` 内容 GET；`/api/`、SPA、静态目录 404 | 无越界 |
| O-04 | 日志脱敏正向检查：Go RequestLogger、helper/content nginx access_log + **error_log**；放一个假 token 调 `/a?t=faketoken`、`/s?t=faketoken`、`/api/share/artifacts/faketoken` | 所有日志 grep `faketoken` 均不存在（打码/不记）；Go `RawQuery` 不入日志 |
| O-05 | 配置校验：release 缺/同 host/非 https/带路径的 origin 启动失败；`artifact.allow_scripts` 默认 false；dev `content.localhost` 解析冒烟 | fail fast + 冒烟 |
| O-06 | helper wrapper CSP/安全头、分享页响应头 | 符合；无 X-Frame-Options 冲突 |
| O-07 | kill switch（重启生效）：关闭 → 重启 → API `effective_js=false`、ETag 变化、内容 CSP `script-src 'none'`、App/Web/分享已缓存页离线/重开静态、下载/PDF 静态；再开启恢复 | 全流程通过；文档写明需重启 |
| O-08 | 证书续期 dry-run 与回滚步骤 | 记录/可用（排入 S4/S5） |

## 8. L6 — 真实数据验收与回归

**fixture manifest**：`client/xHelper/scripts/sandbox-probe/fixtures/manifest.json` 记录每个 fixture 的 sha256、来源（个人桌面文件脱敏副本 gitignored / 仓库合成等价件）、期望 DOM/交互、零外链标记、canary 参数；R-01/R-02 按 manifest 逐文件断言。

| ID | 场景 | 期望 |
|---|---|---|
| R-01 | 导入 4 个 MD（manifest 指向） | 标题/标签/audience/警告正确；阅读/搜索/划线/分享/PDF 正常 |
| R-02 | 导入 11 个 HTML（manifest 指向） | 11/11 成功；warnings 无非预期项；主题/字号/筛选/批注/锚点可用；App 零出站；Web/分享残余记录 |
| R-03 | 老产物 v0 回归 | 静态渲染/基线/分享/html.get/patch/卡片不变 |
| R-04 | 导入页分享全链路：创建/复制/打开/撤销/过期/下载/PDF | 标题转义/404/静态下载/内容一致 |
| R-05 | 图片/生命周期：文档配图、pin/unpin、删除、回收站、无痕销毁不误删导入 artifact | 无泄漏/误删 |
| R-06 | 失败批次 UX：混合合法/二进制/超大/GBK/不支持扩展名/重试 | 逐条结果、不丢成功项、可读错误 |
| R-07 | 性能/内存：批量 15 文件耗时（2MB HTML p95 ≤300ms 服务端导入）、连续开关 20 页、大页 | 无泄漏/崩溃；记录数据 |
| R-08 | 回归命令：`make ci`、`make cover`（≥80%；主流程核心 ≥90%）、`make ci-frontend`、`swift test`、`swiftc -typecheck`（macOS+iOS 真实 flags、`/tmp/shared.txt` 更新）、新导入 UI 用例走 `uitestd submit --worktree . --new --wait --json`（在场则手工清单）、`scripts/check-agents-md.py` | 全绿 |
| R-09 | 文档同步：html-artifact design、desktop-import design、AGENTS.md 收口 | 一致 |

## 9. 执行顺序与 ID 追踪（每阶段产物：`gate.json` + 报告 + 日志证据）

| 阶段 | 内容 | 用例 | 产物/门 |
|---|---|---|---|
| S0 Spike | WK scheme 响应头 CSP、WebRTC/未管控网络 API 探测、Web/分享导航残余实测、导出/PDF 路径验证；搭建 canary/CA/fixture manifest/iOS probe 设施 | WK-08/09、WK-02 中 WebRTC 子集、B-05、WK-11/12/13 | spike 报告；先答「App 严格零外发是否成立 / iOS 设施可否落地」 |
| S1 规则层 | htmlpolicy + CanonicalHTML/repo + PolicyVersion + config；Markdown 清洗；`make ci` | N-01..N-29、M-01..M-08、I-12..I-14 | 全绿 |
| S2 导入层 | import 接口 + Swift 导入队列 + macOS 导入 UI + 试导入 | I-01..I-04、I-18、S-06/07/09、F-06、R-01/02 试跑、R-06 | 全绿/真实导入记录 |
| S3 沙箱与内容域 | 内容端点/wrapper/分享/缓存/App WebView/运维 | I-05..I-11、I-15..I-17、I-19/20、F-01..F-05、S-01..S-05/08/10/11/12、WK-01..07/10/12/14、B-01..04/06..08、O-01..06 | strict 全绿 + residual 记录 |
| S4 切换前门禁 | 完整探针复跑（含 WK-08/09 最终实现）、真实浏览器矩阵、性能、kill switch 演练 | WK-08/09/11/13、WK 全部、B-05/09..11、O-07/08、R-01..R-09 | `gate.json` strict 全绿、residual 归档；`allow_scripts` 仍关 |
| S5 发布 | 开启 `allow_scripts`（重启）+ 手机真机清单 + release 回归 + 报告归档 | O-07 后半、R 全套、真机清单 | 报告 `.opencode/html/desktop-import-probes/<ts>/` |

**失败处理**：任一 strict 项失败 → 不开启 `allow_scripts`（或重新关闭并重启）；iOS 设施/通过项缺失 → iOS 保持禁 JS；residual 仅按 §6 矩阵记录。

## 10. 后续变更

- 2026-12-25：日志脱敏范围补 `/s/<token>`、`/s/messages/<token>` 路径打码与 `/api/admin/users` 请求体 `<redacted:auth>`；服务端日志格式迁 zap（详见 `docs/design/server-logging/design.md`），O-04 的 grep 断言口径不变。
