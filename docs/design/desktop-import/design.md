# 桌面 HTML / Markdown 导入 + 灵阅安全 HTML Profile v1 — 设计方案（v2）

> 日期：2026-12-21（v2 并入 reviewer 评审意见与用户决策 B）
> 状态：设计稿（待确认后实施）
> 估算（开工粗估，v2）：14 面 / 5 缝（3 需开工前 spike）/ 4–5 次真机往返 / 0 个待拍决定 · ~45–65h
> 关联：`docs/design/html-artifact/design.md`、`docs/design/html-artifact/fine-grained-edit.md`、`docs/design/web-cookie-auth/design.md`
> 说明：Plan 模式写在 `~/.opencode/plan/`；开工时落到 `docs/design/desktop-import/design.md` 并同步摘要页。

---

## 一、要解决什么

1. **导入**：桌面 `.md/.markdown` → 「文档」（Document）；`.html/.htm` → 「灵阅」（Artifact）。多选 + 拖拽 + 逐条结果。
2. **灵阅放开内联 JS**：三端（Mac/iOS App、Web 登录态、公开分享页）同一套沙箱执行，体验一致；导入与模型生成统一 Profile v1。
3. **只有规范化后的 HTML 才能入库**：服务端单一 normalizer 产出 canonical HTML；安全边界在运行时沙箱 + 内容域隔离，静态清洗负责规范化与数据卫生。

## 二、非目标

- HTML → Markdown 转换；同目录资源文件夹打包（相对/外链资源按规则剥离 + 警告）。
- 抓取远端 CDN / 外链图片 / 自动下载。
- iOS/Web 导入入口（v1 仅 macOS 入口；服务端接口共用）；EPUB/PDF 导入。
- 导入去重；`eval` / `new Function` / WASM；持久化 storage/cookie/IndexedDB。
- 独立注册域内容域（先用 `content.xhanx.cn`，配置可换域）。
- **严格的 Web/分享零外发/零自导航**（见 D5/D13：P0-1 评审确认纯浏览器 iframe 不可保证，用户选择接受残余）。

## 三、核心决策

| # | 决策 |
|---|---|
| D1 | `.md/.markdown → 文档`；`.html/.htm → 灵阅`；按扩展名分流，macOS 面板各自导入 + 拖拽 |
| D2 | 导入规范化清洗 + warnings；仅解码/解析失败、超限、空文档整篇拒收 |
| D3 | 导入的文档与灵阅自动打标签 `导入` |
| D4 | 低权限内容域 `content.xhanx.cn`（`*.xhanx.cn` 泛解析已存在、证书已有 4 个 SAN 但无泛域名）；wrapper 留在 `helper.xhanx.cn` |
| D5 | 三端统一 Profile v1：内联 JS + CSP 零网络 + 不透明源/沙箱 + 内存 storage shim；Web/分享的**导航外发残余风险明确接受**（用户决策 B，2026-12-21） |
| D6 | 分享页与 App/Web 同一 Profile、同一沙箱（无 App 手机/桌面浏览器一致） |
| D7 | 老产物 `policy_version=0` 保持禁 JS；新产物（导入 + 模型新建）`policy_version=1`；v0 patch 不升级 |
| D8 | 允许 `on*`、表单控件（`form` 解包）、内联 `<style>`、内联 SVG/MathML、`data:` 图；禁外链资源、`iframe/object/embed/link/base/meta`、`eval/WASM`、下载/弹窗/表单提交 |
| D9 | 渲染端不信任库里的 CSP：内容端点/客户端的 CSP、sandbox、有效 JS 开关由代码硬编码；客户端不再对 canonical HTML 做字符串拼接/替换（基线用占位符渲染期填充） |
| D10 | 同站子域残余风险接受并记录；`content_origin` 配置化，日后换独立注册域只改配置/nginx |
| D11 | 登录态内容 URL 用进程内随机 HMAC key 签发短时 token；分享用既有 share token；URL 不放 helper 域、不写日志 |
| D12 | v1 导入入口仅 macOS；服务端接口与内容端点先就绪 |
| D13 | **接受 Web/分享残余**：脚本可让所在 iframe 自导航到外部、可把**该页自身内容**经 URL/请求外发、泄露访客 IP；分享页可能被用于 iframe 内钓鱼/自动跳转。宿主数据（App/主站 cookie、账号、其它文档）仍隔离；保护目标是「拿不到宿主数据」，不再宣称「零外发」。Mac/iOS 原生端仍由 WKWebView 导航守卫做到严格零外发（原生能力更强，允许） |
| D14 | 残余缓解：静态清洗规则 + JS 可疑模式 lint 警告（非安全边界）+ canonical 头部注入导航守卫（可用时 best-effort）+ 父 wrapper 非首次 load 复位 + 全局 kill switch + 下载/PDF 一律静态无脚本变体 |
| D15 | 旧客户端安全：`?inline=1` 永远返回无脚本静态变体（旧 App 下载/PDF 不会执行 v1 脚本）；分享内容 token 放 query；Go 中间件/nginx（access+error）对 `/a`、`/s`、`/api/share/` 的 token 全部脱敏 |
| D16 | 硬口径：编码按 BOM/meta 解码（无声明且非法 UTF-8 拒绝；UTF-16 BOM 解码）；二进制嗅探（NUL 或前 8KB C0 控制字符除 TAB/LF/CR >2% 拒绝）；原始与解码后字节均 ≤2MB；DOM 深度 >256 或节点 >200k 拒绝；CSS 额外允许 `data:font/woff(2)/ttf/otf`；kill switch 重启生效；离线缓存 v1 一律静态 |

## 四、灵阅安全 HTML Profile v1

### 4.1 静态入库规则（normalizer，服务端唯一入口）

**输入与编码**
- 原始字节与解码后字节都受限：单文件原始与解码后 UTF-8 均 ≤ 2MB；文档正文 ≤ 500k rune、标题 ≤ 50 字；灵阅原始 HTML ≤ 2MB、内联图后 ≤ 8MB、标题 ≤ 80 字、摘要 ≤ 200 字、标签 1–5 个且总长 ≤ 100 字。
- 二进制嗅探先行：含 NUL 或前 8KB 中 C0 控制字符（除 TAB/LF/CR）占比 >2% 直接拒绝。BOM：UTF-8 去 BOM；UTF-16 LE/BE 支持解码转 UTF-8；HTML 按 BOM/`<meta charset>` 用 `x/net/html/charset` 嗅探（无声明/非法 UTF-8 → 按 HTML 标准默认 windows-1252 或拒绝，**不静默当 GB18030**；显式 GBK/GB18030 声明可解）；Markdown 仅 UTF-8（BOM 去除，非法 UTF-8 拒绝）。
- DOM 资源闸：HTML 解析后最大深度 256、最大节点数 200k，超限拒绝（避免深层嵌套/巨型 DOM）。
- 空文档/空页面拒绝；HTML 碎片自动包装；不要求 `</html>`/≥200 字节（模型截断闸只留在 `html.create` 工具路径）。

**元素（正向白名单）**
- 允许：HTML5 文本/结构/列表/表格/媒体/表单控件（`input/button/select/option/optgroup/textarea/label/fieldset/legend/datalist/output/progress/meter`）、`<style>`、`<script>`、内联 SVG/MathML、`dialog`、`template`。
- 解包（去标签保子节点）：`form`（顺带去 `action/method/target`）、未知标签默认解包（明确禁止的除外）。
- 禁止并整棵移除：`iframe/frame/frameset/object/embed/applet/portal/link/base/meta`、`noscript/xmp/plaintext/noembed/noframes`（避免 script 开启后的解析上下文差异/mXSS）、SMIL 动画（`animate/set/animateTransform/animateMotion/discard`，v1 直接剥）。
- `input[type=file]` 一律剥离（防止原生文件选择面板）。

**属性与 URL**
- 全局：`id/class/style/title/lang/dir/role/aria-*/data-*` + 所有 `on*`；`html`/`body` 保留白名单属性（`lang/class/style/dir/data-theme/data-size` 等）。
- 标签专有按表维护；去掉 `srcset`、`ping`、`target`、`download`、`action`、`formaction`、`method`、`integrity`、`crossorigin`、`nonce`、`srcdoc`、`autofocus` 等导航/网络/杂项属性；注释剥离。
- URL 属性白名单：`#fragment`；`data:image/(png|jpeg|gif|webp|avif);base64,...`；`image:<uuid>` 仅 `img[src]`（服务端校验归属/存在并 `pin image_refs`）；`<video>/<audio>/<source>` 的 `data:audio/*`、`data:video/*`；其余一律剥掉。
- SVG/MathML：所有支持 `url()` 的表现属性（`fill/stroke/filter/clip-path/mask/marker-*/cursor` 等）只允许 `#fragment` 或 `data:image/...`；`xlink:href/href` 只允许 `#fragment`；SMIL 已剥。
- `<script>`：只允许内联、无 `src`；`type` 为空 / `text/javascript` / `application/javascript`；JS 文本原样保留、不做静态改写。

**CSS**
- 用维护中的 CSS 解析器/tokenizer（开工 spike 选型并在 `go.mod` pin；候选比较 `tdewolff/parse` CSS lexer 等，不用正则）按 token 处理 `<style>` 与 `style` 属性：去 `@import`、所有非 `data:image/`、非 `data:font/woff|woff2|ttf|otf` 的 URL 函数（`url()`/`image-set()`/`src()`/`cursor`/`filter`/`mask`/`list-style` 等所有属性）、`expression()`、`behavior`、`-moz-binding`；处理 CSS 转义（`u\72l`）。
- CSS 不是安全边界：CSP 兜底。

**canonical 输出（一次成形，不存基线）**
- 输出 `<!doctype html><html ...><head>`：charset meta → 我们注入的 CSP meta（不含 sandbox）→ `<style id="xh-baseline"></style>`（占位符）→ 内存 storage shim + Navigation API 导航守卫 + 文件选择拦截守卫（best-effort，见 §4.2） → 用户原 `<head>` 内容（`title/style/script` 等，按原顺序）→ 用户 `<body>` 内容（保留 body 白名单属性）。
- 不保留用户任何 `<meta>`（全部删除重建）。
- 输出后**重新 parse 输出做不变量断言**（白名单元素/属性/URL、CSP meta 在 head 首部、script 无 src、无外链引用、fixed point）；不通过则拒收。
- warnings schema 统一为 `[{code, message, count}]`（文档/灵阅导入共用）：被移除的外链脚本/样式/图片、iframe/object 等数量、无效 image 引用、CSS 外链、被转义/剥离的 Markdown 原始 HTML、非自有图片等。
- **JS 可疑模式 lint（仅 warnings，不是安全边界）**：扫描内联 script 与 `on*` 文本命中 `location`、`window.open`、`fetch(`、`XMLHttpRequest`、`WebSocket`、`sendBeacon`、`document.cookie`、`localStorage`、`eval(`、`Function(`、`import(`、`https?://`、协议相对 URL 等，提示「可能尝试外链/导航；沙箱会限制但无法完全阻止浏览器跳转」。

### 4.2 运行时沙箱与能力规则

**CSP 常量（canonical meta + 内容端点响应头同时下发）**

```
default-src 'none';
script-src 'unsafe-inline';
style-src 'unsafe-inline';
img-src data: blob: image:;
font-src data:;
media-src data: blob:;
connect-src 'none';
frame-src 'none';
child-src 'none';
worker-src 'none';
manifest-src 'none';
object-src 'none';
base-uri 'none';
form-action 'none'
```

- 不加 `'unsafe-eval'` / `'wasm-unsafe-eval'`；`script-src` 的 `'unsafe-inline'` 允许内联脚本与 `on*`（与 `script-src-attr` fallback 一致）。
- `sandbox`/`frame-ancestors` 写不进 meta：嵌入方 iframe `sandbox="allow-scripts"`（父级设定、子文档清不掉）；直链内容端点响应头加 `sandbox allow-scripts`；`frame-ancestors <web origin>`；`Permissions-Policy` 显式全禁：`accelerometer=(), autoplay=(), camera=(), clipboard-read=(), clipboard-write=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=()`。
- 基线由渲染期填充：canonical 带空的 `<style id="xh-baseline"></style>` 占位；内容端点渲染时把当前基线 CSS 填入（受控替换空元素，纯可信 CSS），App 端同法在加载前填占位符（v0 旧页沿用现有基线注入逻辑）。**基线不进库**，改基线对 v1 全量回溯；v0 旧页样式不变。
- 能力表（同 v1）：允许内联 JS/DOM/Canvas/SVG/控件/内存 storage shim/锚点；禁止网络、eval/WASM/Worker、真实 storage/cookie、父页面、新窗口、下载、权限、剪贴板读。
- **注入守卫（best-effort，不是安全边界）**：canonical head 里在用户脚本之前注入（1）内存 storage shim；（2）Navigation API `navigate` 监听取消跨文档导航（支持时）；（3）文件选择拦截：捕获阶段拦截 `input[type=file]` click、覆盖 `HTMLInputElement.prototype.showPicker`、MutationObserver 移除/禁用 file input（App 端另有 UIDelegate `runOpenPanelWith` 硬拒）；（4）删除/禁用 CSP 不管控的网络 API：`RTCPeerConnection`/`webkitRTCPeerConnection`/`WebTransport`（Worker/Service Worker/eval/WASM 由 CSP 挡）。守卫跑在用户脚本前，但仍可能被同 realm 脚本绕过，仅作缓解；CSP + sandbox 才是边界。

### 4.3 三端渲染架构

**macOS / iOS WKWebView**
- canonical HTML 由鉴权接口下发；用 `WKURLSchemeHandler` 返回 `HTTPURLResponse`（Content-Type、CSP、nosniff、no-store）+ 字节，经 `WKWebViewConfiguration` 加载；**开工 spike 先验证自定义 scheme 响应头 CSP 是否被 WebKit 执行**；即使无效，canonical meta CSP 仍在，文档按 meta CSP + 导航守卫为准（不宣称三层）。
- `allowsContentJavaScript = true`（v1；v0 仍 false）；每个 WebView 独立 `WKWebsiteDataStore.nonPersistent()`；`WKUserContentController` 空、无 bridge。
- `WKNavigationDelegate`：仅允许初始加载与同文档锚点；其余（http/https/data/file/自定义 scheme/新窗口/前进后退手势）一律取消；下载响应取消；`allowsBackForwardNavigationGestures = false`。
- `WKUIDelegate`：`alert/confirm/prompt` 不弹（直接回调完成）；`createWebViewWith` 返回 nil；`runOpenPanelWith` 取消；媒体/相机/麦克风/定位/通知权限拒绝；`allowsLinkPreview = false`（iOS 长按外链预取）；隐藏 `input[type=file]` 已在静态规则中剥离。
- `image:` handler：服务端在 GetArtifact 响应里带 `image_ids`（本页引用清单）；handler 先查白名单再查缓存，白名单外直接失败；缓存按页/全局区分键。
- **S0 spike**：实测 WKWebView 是否暴露 `RTCPeerConnection`/`WebTransport` 等 CSP 不管控的网络 API（配 STUN/UDP 监听）+ `Worker`/eval；canonical 头部守卫禁用后复测。若 WebKit 无法禁用且可探测到 UDP/STUN 出站，则 App 端「严格零外发」降级为与 Web/分享相同的 D13 残余并写入风险页；不得静默按通过。
- v0 旧产物：`allowsContentJavaScript=false` + 现有基线注入逻辑保留；kill switch 关闭或 `effective_js=false` 时同样禁 JS。

**Web 登录态（`helper.xhanx.cn`）**
- `GET /api/artifacts/:id/render-url` → `{url, effective_js, policy_version}`；url 指向 `https://content.xhanx.cn/a/<id>?t=<HMAC>`（进程内随机 key；绑定 uid/artifact/exp；TTL 60s；`hmac.Equal` 比较；响应 `Cache-Control: no-store`；URL 只从配置 `content_origin` 拼，绝不用请求 Host）。
- wrapper `<iframe sandbox="allow-scripts" referrerpolicy="no-referrer" title=...>`（无 allow-same-origin/forms/popups/modals/downloads/top-navigation，`allow` 为空）；**不做 `contentWindow.location` 检测**（不透明源下必抛 SecurityError）；只做「非首次 load 即移除 iframe + 显示提示」的 best-effort（不能阻止外发，见 D13）；用户点「重新打开」时重新调 `render-url` 取新 token（TTL 60s，不能复用过期 URL）。
- 内容端点：校验 token（或 share token）→ 取 canonical HTML（含 `policy_version`）→ 基线占位填充 → `image:<id>` 按本页 `image_refs` / `HasOwnerRef` 白名单内联为 `data:`（受控替换、不重写 CSP meta）→ 响应头：CSP（v1 含 script-src/ v0 为 `script-src 'none'`）、`sandbox allow-scripts`（v1）、`frame-ancestors <web origin>`、nosniff、Referrer-Policy no-referrer、Permissions-Policy、`Cache-Control: no-store`；不设 Cookie、不挂 API/SPA。全局 kill switch 或 `policy_version<1` 时 `script-src 'none'`。
- 删除现有 blob URL + `sandbox="allow-same-origin"` 渲染；`/api/artifacts/:id/html`、`?inline=1` 保留为惰性静态出口（响应头禁脚本，`static=1` 语义明确）。

**公开分享页（`helper.xhanx.cn/api/share/artifacts/:token`）**
- 路由改为 wrapper（先校验 token 再渲染，无效直接 404 文案；`<meta name="viewport">` 移动适配；标题/来源用 `html/template` 严格转义）；wrapper 响应头 `default-src 'none'; style-src 'unsafe-inline'; frame-src https://content.xhanx.cn; base-uri 'none'; form-action 'none'` + nosniff/no-referrer/no-store；iframe 指向 `https://content.xhanx.cn/s?t=<shareToken>`（token 只在 query，nginx 只记 `$uri` 不记参数），`sandbox="allow-scripts"`。
- 内容端点校验 share token 过期/撤销（404）、内联图片（本页 owner ref 白名单）为 `data:`、同一套响应头（`frame-ancestors` 允许分享 wrapper origin）；直链也因响应头 `sandbox allow-scripts` 处于不透明源沙箱。
- 分享创建重新校验对应版本的 validator（v0/v1 分流）；不合规拒绝。分享 wrapper 显示来源 chrome（iframe 外）。

**下载 / PDF / 导出（P0 修复 + 旧客户端兼容）**
- 灵阅下载、`?inline=1`、`?static=1`、PDF 一律返回**无脚本静态变体**：`?inline=1` 永远剥离 `<script>`/`on*` 并注入 `script-src 'none'` 静态 CSP（**旧客户端调 inline=1 也安全**）；新端下载/PDF 用 `static=1`；不得把 v1 可执行 HTML 原样落到 `file://` 或导出 WebView。
- `DocumentPDFExporter` 离屏 WKWebView 显式禁 JS 或加导航守卫 + 硬编码 CSP（仅 nonce 放行自己的渲染脚本）+ 复用 reader `harden` + 取消导航/外链图片。
- 文档阅读器/PDF 模板：补 `harden` 去 `<style>`/`<form>`/`<meta>`/`<link>`/`<base>`、CSP `img-src` 只放行本站+data、导航守卫、外链图占位。

### 4.4 版本、有效模式与 kill switch

- `Artifact` 新增 `PolicyVersion int`（`not null default 0`）；创建/导入 v1；v0 页 patch/改版保持 v0。
- 配置 `artifact.allow_scripts`（全局 kill switch，默认 false，上线探针通过后开启；**进程启动时读取，修改需重启生效**）；**有效 JS 模式 = `allow_scripts && policy_version>=1`**。
- API `GetArtifact` / `render-url` / `html` 端点返回 `policy_version`、`effective_js`、`image_ids`；`GetHTML` 等读查询补选 `policy_version`；`/api/artifacts/:id/html` ETag 计算纳入 effective 模式；内容端点按 effective 模式下发 `script-src`；新路由走统一 `X-API-Version` 中间件（非法/过旧/过新按既有 400/426 规则）。
- 客户端不信/不比较 HTML 里的 CSP 文本；以 API 的 `effective_js` + 自身硬编码 sandbox/CSP 为准；客户端缓存 entry 必须存 `policy_version/effective_js/etag`；**离线打开缓存 v1 一律禁 JS（静态展示）**，在线以最新 API 为准；kill switch 关闭重启后已缓存页也回静态。服务端读时按版本渲染 helper（v1 的 `image→data:` 替换不得调用会覆写 CSP meta 的旧 `RenderImageRefs(extraSources)`）。

### 4.5 同站子域 `content.xhanx.cn` 与残余边界

- 线上 `xhan_auth` host-only（无 Domain）、HttpOnly、SameSite=Lax、生产 Secure → 子域收不到会话 Cookie；永久禁止任何 Cookie 设 `Domain=.xhanx.cn`。
- 同站下 `SameSite=Lax` 不拦同站跨源请求：防线为内容页 CSP `connect-src 'none'` + **Cookie 认证的跨源请求 Origin 校验扩展到所有方法（Origin 存在且 host≠请求 Host 即拒绝 403；不改无 Origin 的 curl/旧端）** + 业务 GET 只读。B-03 需断言内容页跨源请求 helper 携带 Cookie 时被拒且无响应数据。
- Site Isolation 按 site（可注册域）：同站子域可能共享渲染进程，死循环/渲染进程 0day 隔离弱于独立域；已知并接受，配置可换独立域。
- **残余（D13）**：Web/分享的 iframe 脚本可以 `location=...` 自导航、可把页面自身内容放进 URL 外发、泄露 IP、在 iframe 内展示外部/钓鱼页；不能读 helper cookie/存储/其它文档。缓解：D14（静态规则、lint 警告、Navigation API 守卫、best-effort 复位、kill switch、下载/PDF 静态、wrapper 来源 chrome）。Mac/iOS 原生导航守卫可完全拦外发。

## 五、导入功能设计

### 5.1 入口与交互（macOS v1）

- 文档面板页头「导入」：`NSOpenPanel` 多选 `.md/.markdown`；面板兼作拖拽目标。
- 灵阅面板页头「导入」：`NSOpenPanel` 多选 `.html/.htm`；面板兼作拖拽目标。
- 每次上限 30 个（客户端 + 服务端单批/单请求限制）；客户端小并发（≤2）逐文件 POST；进度、结果面板（成功 N / 失败 M + 原因 + warnings）；刷新列表、失效 30s 缓存。
- 文件名清洗在服务端同样执行（`filepath.Base`、NFC、去控制字符/换行、去扩展名），不存原路径。

### 5.2 服务端接口

- `POST /api/documents/import`、`POST /api/artifacts/import`（鉴权，multipart `file`，单文件一次请求；`http.MaxBytesReader` 2MB+余量）。
- 成功：`{document|artifact: 摘要DTO, warnings: [{code,message,count}]}`；失败 4xx/5xx 用 `view.JSONError` 中文安全文案，日志记录原始原因一次。
- 同步处理/写库，无临时落盘，不读服务器路径。

### 5.3 文档（Markdown）导入规则

- 标题 = 文件名去后缀（空→「未命名文档」，≤50 字截断补 `…`）；正文原文（去 BOM），≤500k 字符；空/纯空白拒绝。
- `audience=finished`；`tags=导入`；`conversation_id` 空。
- **原始 HTML 清洗（P0）**：导入 Markdown 中的原始 HTML 走白名单（`br/sub/sup/kbd/mark/details/summary` 无属性）保留，其余标签转义为文本并 warning；不执行任何原始 HTML。
- **图片（P0/P2）**：非自有/外链/相对路径的 Markdown 图片语法改写为 alt 文本 + warning（避免 Web/PDF 打开时外链加载）；自有 `/images/` 或 data:image（≤2MB）保留。
- warnings 额外统计本地/外链图片等；front matter / wikilink v1 不特殊处理。

### 5.4 灵阅（HTML）导入规则

- 走 4.1 normalizer；`policy_version=1`；`conversation_id=""`。
- 标题：原文档 `<title>`（取文本时忽略 script/style/template、折叠空白、去控制字符、NFC）→ 首个 `<h1>` → 文件名（≤80 字）；摘要：清洗后正文纯文本折叠前 ~80 字（≤200，空回落标题）。
- 标签 `导入`；`HTML` = canonical；`source_html` = 解码后的原始输入（供模型读回/改版；patch 后再过 normalizer）。
- 内联 script 保留；外链脚本/样式/图片/iframe 等剥离并 warning；`image:<id>` 引用按 tool 同等校验（归属/文件/pin `image_refs`，≤12 张），无效引用剥离 + warning；导入不再额外要求 `</html>`/≥200 字节。

### 5.5 失败与边界

| 情况 | 处理 |
|---|---|
| 空文件 / 纯空白 | 拒绝逐条提示 |
| 二进制 / 无法解码 / 超限 | 拒绝并说明 |
| HTML 解析/规范化失败 | 拒绝 |
| 不支持的扩展名 | 客户端提示 |
| 重名/重复导入 | 不去重，新条目 |
| 网络/401/5xx | 该文件失败其余继续，可重试 |

## 六、执行与防线

1. **服务端唯一写入口**：新增 `internal/util/htmlpolicy`；导出 `CanonicalHTML` 类型 + `Normalize()`；`ArtifactRepo` 只暴露 `SaveCanonical/UpdateCanonical` 等接受 `CanonicalHTML` 的方法（编译期挡住任意 string 直写），删除/停止旧 raw 写入路径；`html.create`、`html.patch`、HTML 导入全走 normalizer；测试列出全部写入点。
2. **读路径不信任存储**：按 `policy_version` + 全局 `effective_js` 下发；内容端点/客户端硬编码 CSP/sandbox；v0/v1 validator 与渲染 helper 分流；客户端依赖 API `effective_js` 而非比对 HTML 文本。
3. **写后校验**：normalizer 二次 parse 断言 + fixed point；读时只做受控 `image:`→`data:` 替换/基线占位填充，不引入新标签/属性、不重写 CSP。
4. **分享前校验**：按版本校验不变量（v0 不要求 v1 的 shim/基线）；不合规拒绝。
5. **运维层**：`content.xhanx.cn` nginx 不挂 `/api/`/SPA、不设 Cookie、不加 `X-Frame-Options SAMEORIGIN`、只反代内容 GET；日志脱敏（不记 query/token；内容域 access_log 只记 `$uri` 或关闭）；CSP/Permissions-Policy 由 Go 下发；release 启动校验 `content_origin`/`web_origin` 非空且 host 不同。
6. **旧功能修补**：`htmlpatch` 按 `policy_version` 分支（v1 允许内联 script/input/button/select/textarea/on* 等，v0 保留旧拒绝）；HTML 工具描述/生成指引更新；`?inline=1` 统一静态化保证旧客户端安全。
7. **日志脱敏与中间件**：Go RequestLogger 对内容端点 `/a`、`/s` 只记 `$uri`（不记 RawQuery），对 `/api/share/` 路径 token 打码/不记；nginx helper/content access_log 用 `$uri` + 对旧分享路径 token 段 map 打码/关闭；error_log 检查不落 token；Cookie 认证跨源 Origin 校验扩展到所有方法（含 GET）。
8. **文档同步**：更新 `docs/design/html-artifact/design.md`；AGENTS.md 在 release 收口补内容域/配置/工具表。

## 七、验证与准入探针

**详细测试方案与完整用例清单见 `~/.opencode/plan/desktop-import-test-cases.md`（N/M/I/F/S/WK/B/O/R 编号 ~100 例；含资产、工具、执行顺序与失败处理）。以下是硬门概要。**

### 7.0 开工前 Spike（先于排期实现，3 个关键可行性）

1. `WKURLSchemeHandler` 返回 `HTTPURLResponse` 的 CSP/响应头是否被执行 + nonPersistent store/localStorage shim/导航守卫行为。
2. Web/分享 iframe（content 域）实测：sandbox allow-scripts 下自导航/外发/线上数据隔离；Navigation API 守卫在各目标浏览器的覆盖；确认残余清单（D13）。
3. 下载/PDF 导出静态变体 + Markdown PDF exporter 漏洞复现与修补方案验证（P0-2/P0-3）。

### 7.1 Go 单测（`make ci`）

- `htmlpolicy`：白名单/URL 矩阵（javascript: 控制字符、协议相对、data:text/html、image: 越权）、CSS parser 语料（转义/`image-set`/`src()`/`filter/mask/cursor url()`）、编码（UTF-8/GBK/坏 UTF-8/UTF-16/二进制嗅探）、碎片、超限、fixed point、mXSS 语料、SVG URL 属性/SMIL 剥离、head 保留/未知标签解包。
- 导入接口：成功/失败/上限/warnings schema/标题摘要/标签/归属/图片 pin/原始 HTML 清洗/外链图剥离。
- 内容端点：token/过期/换域/HMAC、share 撤销/过期/404 wrapper、响应头断言、`effective_js`、ETag、v0/v1 分流、全局 kill switch。
- `htmlpatch` v0/v1 分支；`html.create`/`patch` 回归；下载/PDF `static=1` 断言无 script/on* + `script-src 'none'`。
- 文档 PDF exporter/阅读器 harden 回归（含 `<img onerror>`/`<script>` 样本）。

### 7.2 三端探针（spike 后执行；不过不上线）

**矩阵**：macOS App、iOS App、Web 登录态（桌面 Chrome/Safari）、分享页（桌面 Chrome/Safari + 移动 Safari/Chrome，无 App）。

**样本**：
1. **App 端（严格）**：零出站请求（fetch/XHR/WS/beacon/动态 script/img/link/CSS url/@import/表单/iframe/window.open/dns-prefetch/preconnect）；零导航（location/top/anchor/navigation.navigate/blob/data——原生守卫取消）；零越权（cookie/localStorage/IndexedDB/parent/postMessage/image 越权/file 选择面板/link preview/权限弹窗/下载）；可用性（JS/DOM/`on*`/控件/Canvas/锚点/:target/storage shim/data 图）；死循环只挂当前页可恢复。
2. **Web/分享（宿主数据隔离 + 残余记录）**：
   - 必须通过：无 fetch/XHR/WS/beacon/外链子资源；不能读 helper cookie/localStorage/IndexedDB/parent DOM；`postMessage` 无效；表单提交/弹窗/下载/权限被挡；无 image 越权；正常交互/锚点/storage shim 可用。
   - 记录残余：iframe 自导航能否被 Navigation API 守卫拦/被父级检测复位；直链打开、`blob:`/`data:` 导航、`location=` 行为；外发仍可能发生（D13）。
3. **直接内容 URL**：直链打开也处于 `sandbox allow-scripts` 不透明源；无 helper 数据访问。
4. **下载/PDF/Markdown 导出**：无脚本、无外链请求、无脚本执行、无导航。
5. **三端一致性**：同一批桌面 11 HTML + 4 MD 导入后，App/Web/分享内容与内联交互一致（核心交互），差异仅原生差异（print/clipboard 等，记录不保证）。

### 7.3 验收

`make ci` + `make ci-frontend` 绿；Swift `swift test`/`swiftc -typecheck` 绿；三端探针报告；真机导入/打开/分享；kill switch 关闭时全端回到禁 JS；residual 清单归档。

## 八、运维改动（`content.xhanx.cn`，需 root，单独确认后执行）

1. **nginx**：新增 `server/nginx-content.conf`（同步到线上 `sites-available/content.xhanx.cn`）：80→301 https；443 ssl http2；只反代内容端点（`/a/<id>`、`/s`，token 仅在 query）到 `127.0.0.1:8088`，无 SPA、无 `/api/`、无 root、不设 Cookie、不继承 `X-Frame-Options SAMEORIGIN`；access_log 只记 `$uri`（不记 query）；error_log 级别/请求行确认不带 token；helper nginx 旧分享路径 token 段打码/不记；Go RequestLogger 同步脱敏；客户端 body 上限小。
2. **证书**：已实测现有证书 SAN = `xhanx.cn/helper.xhanx.cn/blog.xhanx.cn/buildings.xhanx.cn`（非泛域名）。用 certbot 以 `--cert-name xhanx.cn-0001 --expand -d ...` 加 `content.xhanx.cn`，保持原 lineage 路径不变；先 `nginx -t` 再 reload；需 sudo/用户执行。
3. **配置**：`server.content_origin=https://content.xhanx.cn`、`server.web_origin=https://helper.xhanx.cn`、`artifact.allow_scripts`（kill switch）写入 config；dev 用不同 hostname（如 `content.localhost`）而非同 host 端口区分（Cookie 不分端口），启动校验 host 不同。

## 九、改动面

**服务端**
- 新增 `internal/util/htmlpolicy/`（normalizer、CSS parser、validator、version、CanonicalHTML、单测）；迁移 `htmlsanitize` 调用点。
- `model/artifact.go`（+PolicyVersion）；`service/artifact_repo.go`（Canonical 写入 API、读查询补列、policy_version 查询）；`tool/html_artifact*.go`（normalizer、工具描述）；`util/htmlpatch`（v0/v1 分支）；`controller/import.go` + `router.go`；`controller/artifact.go`（render-url、内容端点、分享 wrapper 用 html/template+转义、static 变体、v0/v1 helper、share 校验、旧 endpoints 惰性化）；`controller/document.go`/document 导入；`config.go` + conf。
**前端**
- `ArtifactDetailView.vue`（render-url + sandbox iframe + 非首次 load 复位）、分享 wrapper（服务端模板或前端）、`utils/markdown.js`/`DocumentReadView.vue` 图片外链过滤、`api` 错误/状态按新约定。
**客户端**
- `HTMLArtifactView.swift`（WKURLSchemeHandler+HTTPURLResponse、开 JS、UIDelegate 全项、allowsLinkPreview=false、每 WebView nonPersistent、导航守卫、v0/v1、基线占位填充、image_ids 白名单）。
- `ArtifactImageService.swift`（白名单→缓存顺序）、`ArtifactOpenCoordinator.swift`（去基线注入、static 下载/PDF）、`DocumentPDFExporter.swift`（CSP/harden/导航守卫/禁 JS）、`DocumentReaderView.swift`（harden 增补）。
- 导入 UI/VM：`DocumentViewModel`/`ArtifactViewModel`（或 ImportViewModel）、`APIClient`（multipart、render-url、错误）、`BrowsePanelView`/`RightSidebarTabActions`（按钮/拖拽/进度/结果）。
**运维/文档**
- `server/nginx-content.conf`、部署/certbot 说明；`docs/design/html-artifact/design.md` 更新；本设计落 `docs/design/desktop-import/design.md`；AGENTS.md release 收口。

## 十、实施顺序

1. **Spike（0.5–1d）**：§7.0 三项；确认 WK scheme 头/iframe 残余/导出路径，再排实现。
2. **P0 服务端规则**：htmlpolicy + CanonicalHTML/repo + PolicyVersion + config（含 kill switch）+ 全部写路径（含 htmlpatch v0/v1）+ Go 单测；旧产物 v0、新产物 v1。
3. **P1 导入**：两个 import 接口 + Markdown 清洗/图片策略 + macOS 导入 UI + 测试（此时 allow_scripts=false，全端仍禁 JS）。
4. **P2 沙箱与内容域**：App WKWebView 改造、Web/分享 wrapper + 内容端点、nginx/certbot 准备、下载/PDF 静态变体 + Markdown 导出修补。
5. **P3 探针与切换**：三端 + 移动浏览器探针；记录残余；开 `artifact.allow_scripts`（kill switch 可随时回退）；分享同开。
6. **P4 收尾**：文档/AGENTS.md、真机验收（11 HTML + 4 MD）。

## 十一、风险与残余（明确接受）

- **D13 残余**（Web/分享 iframe 可自导航/外发自身内容/被用于 iframe 内钓鱼；宿主数据隔离仍在）；仅个人使用降低暴露面；kill switch 可一键回禁 JS；配置可换独立域降低进程共享风险。
- 浏览器引擎 0day/沙箱逃逸无法消除；同站子域 Site Isolation 弱于独立域。
- 死循环/内存炸弹只能关页面/标签页；同站可能共享进程。
- 内容框内 UI 钓鱼；分享 wrapper 有来源 chrome，直链内容域无 chrome（与普通网站同）。
- `navigator.clipboard`/`window.print`/字体等原生差异不保证一致。
- certbot 1.21 `--expand` 行为需真跑验证；sudo 需用户。
- 导入 HTML 外部资源（Tailwind CDN 等）剥离后可能残缺（warnings 明示）。
- Markdown 原始 HTML 白名单外转义、非自有图片改写为 alt，可能改变个别文档观感（warnings 明示）。
- 内容端点内联 8MB data 图在手机首开/重开性能需压测；不行再考虑 token 图片分路 + 缓存（freeze 前不提前做）。

## 十二、默认口径

- 标签自动 `导入`；标题/摘要规则见 §5.3/§5.4；不去重；批量 30；仅 macOS 导入入口。
- 内联 `<script>` + `on*` 允许；`form` 解包、控件保留（`input[type=file]` 禁用）；CSS parser 清洗；SMIL 剥；storage 内存 shim；基线不写库；分享与 App 同一 Profile。
- 内容域 `content.xhanx.cn`；全局 kill switch `artifact.allow_scripts` 默认关，探针后开。

## AGENTS.md 影响（release 收口用，功能分支不直接改 AGENTS.md）

- 目录树：`server/internal/util/htmlpolicy/`（新包）；`client/xHelper/xHelper/Shared/` 新增 `Services/ArtifactHTMLPolicy.swift`、`Services/ImportQueue.swift`、`Models/ImportModels.swift`、`ViewModels/ImportViewModel.swift`、`Views/ImportResultView.swift`。
- 配置 key / 环境变量：顶层 `artifact.allow_scripts`；`server.content_origin`、`server.web_origin`（无新增 `${VAR}`）；`conf/config.{dev,test,local,prod}.yaml` 增加了 origin 覆盖。
- 行为契约：灵阅 `policy_version`（0 老页禁 JS / 1 Profile v1 沙箱内联 JS）；新页面/导入一律 v1，老页 patch/改版保持 v0；全局 kill switch `artifact.allow_scripts` 默认 false、重启生效；`/api/artifacts/:id/render-url`、`/a/:id`、`/s`、`/api/documents/import`、`/api/artifacts/import` 新端点；`/api/artifacts/:id/html` 增加 `?static=1` 与 `X-Artifact-*` 响应头；`?inline=1` 恒静态；分享页改为 wrapper + 内容域 iframe；Cookie 认证跨源 Origin 校验覆盖所有方法（含 GET）；日志脱敏 `/a` `/s` `/api/share/*`。
- 工具表：`html` 工具说明更新为 v1（允许内联 `<script>`/on*/表单控件，禁 iframe/object/外链资源；`form` 解包、`input[type=file]` 移除；v0 老页 patch 仍按旧规则拒片段）。
- 运维/客户端验收：新增 `server/nginx-content.conf`；helper nginx 模板访问日志脱敏；iOS App 端 JS 默认保持关闭，需完成 iOS DEBUG 探针设施且三端探针全绿后才可开启 `artifact.allow_scripts`（当前 S0 探针与 iOS 探针设施未验）。
- 已知未验/残余：Web/分享 D13 残余（iframe 自导航/自身内容外发）；WK scheme 响应头 CSP 是否被 WebKit 执行未实测（以 meta CSP + 导航守卫为准）；iOS 真机/模拟器探针与原生 UI 导入交互需用户 Xcode 构建验证。

## 后续变更

- 2026-12-25（`docs/design/server-logging/design.md`）：Go `RequestLogger` 对 `/s/<token>`、`/s/messages/<token>` 路径打码并清空 query（除既有 `/a`、`/s` 清 query、`/api/share/*` token 段打码外），`/api/admin/users` 请求体记 `<redacted:auth>`；`server/nginx-helper.conf.example` map 补 `/s/...` 规则（线上 `nginx-helper.conf` 手工安装/reload）；服务端日志全量迁移到 `uber-go/zap`（`LOG_LEVEL` 控级，无色 ConsoleEncoder，保留 `[模块]` 前缀），历史日志/凭据轮换仍按原口径由用户决定。
