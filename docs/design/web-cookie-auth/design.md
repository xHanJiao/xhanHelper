# Web 登录凭据改 HttpOnly Cookie + 收掉 XH_BRIDGE 明文 token（第一轮）

> 日期：2026-12-19
> 状态：已实现并验证（2026-12-19；未提交/未部署）
> 分支：`feat/web-cookie-auth`
> 关联：`docs/design/auth-device-sessions/design.md`（device 维度 token / 心跳续期）、`docs/design/phase-2/p7-user-auth.md`（token 模型）、`docs/front-end/plan.md`（认证与 nginx）

估算（开工）：4 面 / 2 缝（旧前端/旧 token 兼容迁移、WKWebView Cookie 种入时序）/ 1 次真机往返 / 0 个待拍决定 · ~3–5h
估算（定稿）：4 面 / 2 缝（0 条需先建探针）/ 1 次真机往返 / 0 个待拍决定 · ~3–4h

## 定锚

- **做什么**：把 Web 登录凭据从 `localStorage`（`xhanhelper_auth.token`）与 `window.XH_BRIDGE.token` 迁到 `HttpOnly` Cookie；服务端保留 Bearer 兼容；前端去掉 JS 接触 token；macOS 两个内嵌 WebView 改由 `WKHTTPCookieStore` 种 Cookie。
- **不做什么**：不做 Swift 客户端 Keychain 迁移（另开一轮）；不做日志脱敏 / 消息分享下线（下一轮）；不改 token 数据模型与 TTL（仍 `token_ttl_minutes=2880`、心跳续期）；不加 CSP / 不改 nginx 配置；不部署、不提交（除非另行确认）。
- **怎么算做完**：Cookie 下发/清理契约与单测通过；旧 localStorage 用户能自动迁移或一次性重登；新前端 JS 读不到 token、请求自动带 Cookie；旧前端与 Swift 客户端 Bearer 路径不受影响；`/admin` 与 `/admin/message-debug` 无 `XH_BRIDGE.token` 且用 Cookie 正常加载；`make ci`、`make ci-frontend`、`swift test`、双端 typecheck 通过；本地接口/浏览器验证通过并记录结果。

## 一、问题与根因

1. 当前 Web 端把登录 token 明文放在 `localStorage["xhanhelper_auth"]`（`front-end/src/stores/auth.js`），任何同源 JS（XSS、恶意依赖/扩展）都能读走；该 token TTL 2880 分钟且每 30 分钟心跳续期，泄漏后可用期很长。
2. Web 请求由 `front-end/src/api/client.js` 手动加 `Authorization: Bearer`；token 也会被前端代码意外带入日志/对象。
3. macOS 的 `/admin`（`BrowsePanelView`）和 `/admin/message-debug/:id`（`MessageDebugPanelView`）通过 `XH_BRIDGE` 把完整长效 token 注入 `window.XH_BRIDGE.token`，页面里任意脚本可直接读取。
4. 浏览器同源生产环境由 nginx 同时托管前端与反代 `/api`，天然适合同源 Cookie；dev 走 Vite 代理同源。

## 二、方案总览

| 层 | 改动 |
|---|---|
| 服务端 | 新增 Cookie 读写 helper；登录/注册/refresh 下发 `Set-Cookie`，logout 清理；`middleware.Auth` 支持 `Authorization` 优先、Cookie 兜底；Cookie 认证的写请求校验同源 `Origin` |
| Web 前端 | 前端不再持有/存储 token；只持久化非敏感 `user`；启动时用旧 localStorage token 自动迁移或静默校验 Cookie；请求不带 `Authorization`；401/心跳/多标签登出改造 |
| macOS 客户端 | `XHWebView` 支持加载前种 Cookie；两个内嵌页从 `WKHTTPCookieStore` 种 `xhan_auth`，`XH_BRIDGE` 字典删除 `token` |
| 兼容/发布 | 服务端同时接受 Cookie 与 Bearer；发布顺序先后端后前端；回滚需成对 |

### 2.1 服务端 Cookie 契约

- Cookie 名：`xhan_auth`（`server/internal/middleware/cookie.go` 常量，Swift 侧同名字符串），仅本机/同源，不设 `Domain`。
- 属性：`Path=/`、`HttpOnly`、`SameSite=Lax`、`Max-Age=token_ttl_minutes*60`（默认 172800 秒）；`Secure` 条件：`server.mode == "release"` 或请求本身 HTTPS（`Request.TLS != nil` 或 `X-Forwarded-Proto: https`）。
- 下发：
  - `POST /api/auth/login`、`POST /api/auth/register`：成功时除原 JSON（仍含 `token` 给原生客户端）外，同时 `Set-Cookie`。
  - `POST /api/auth/refresh`：续期成功且非 `local_auth` 时重新 `Set-Cookie` 刷新 `Max-Age`。
  - `POST /api/auth/logout`：清 Cookie（`Max-Age=-1`/`Expires` 过去）并撤销服务端 token。
  - `middleware.Auth` 在**按 Cookie 认证失败**时清 Cookie；按 Bearer 认证失败**不**清 Cookie（避免旧标签页持有过期 Bearer 误清同浏览器新会话）。
- 认证优先级：有 `Authorization: Bearer` 用 Bearer（旧前端/Swift 行为不变，且不触发 CSRF 校验）；否则读 `xhan_auth` Cookie，并在 ctx 记 `auth_via = "cookie"`。`bearer_token` 仍注入 ctx，现有 refresh/logout/change-password 复用。
- CSRF：`auth_via == "cookie"` 且方法为 `POST/PUT/PATCH/DELETE` 时，若带 `Origin` 或 `Referer`，其 host 必须等于请求 `Host`（nginx 保留 Host；Vite 代理改 `changeOrigin: false` 保留浏览器 Host），否则 403；两者都没有（curl/旧客户端）放行。`SameSite=Lax` 拦截跨站 POST 作为第一层，Origin 校验作为兜底。
- 本地模式（`local_single_user`）保留原 Bearer/local token 直通逻辑，不依赖 Cookie。

### 2.2 Web 前端

`front-end/src/stores/auth.js`：

- 状态：去掉 `token` ref，增加 `authenticated`（内存态）与 `restore()`（异步、去重、一次页面生命周期只探测一次）。
- 持久化：`localStorage["xhanhelper_auth"]` 只存 `{ user }`（`id/username/isAdmin`，非敏感），不存 token。
- 启动/路由守卫：受保护路由进入前 `await auth.restore()`：
  - 旧数据里有 `token`：用它在 header 上调一次 `POST /api/auth/refresh` → 成功即拿到 Cookie，存 `{ user }`（剥离 token）、`authenticated=true`；401 → 清旧存储并回 `/login`。
  - 无旧 token：用 Cookie 调 `POST /api/auth/refresh` 验证会话；200 → `authenticated=true`；401 → 清状态回 `/login`；网络/5xx 不误登出（保留已有内存态/缓存 user，后续 401 再走统一登出）。
  - `/login`：无旧 token 且无缓存 user 时不探测；已登录（有缓存 user 或旧 token 迁移成功）跳 `/chat`。
- `login`/`register`：忽略响应里的 `token` 字段；写 `{ user }`；`authenticated=true`；启动心跳。
- 心跳/回前台校验：`authenticated` 时调用 `/api/auth/refresh`（响应会续 Cookie），401 走统一登出。
- `api/client.js`：去掉 `Authorization` 注入；`fetch` 保持同源默认带 Cookie（显式 `credentials: 'same-origin'` 亦可）；401 非登录/注册接口 → `markSessionExpired()` + `clearSession()`（不递归调 logout API）；`stream`/`streamGet`/上传/`blob` 共用同一 request。
- `logout()`：先调 `POST /api/auth/logout`（失败仅记录，不阻塞前端清理），再清内存态与 `{ user }` 存储；通过 `BroadcastChannel`（不可用时退回 `storage` 事件）通知其他标签页失效。登出请求失败时写 `xhanhelper_auth_logged_out` 标记，`restore()` 在标记存在时跳过 Cookie 探测（直到显式登录成功清标记），避免共享设备刷新后被残留 Cookie 自动登录回来。
- 其他标签页登出后重置恢复态；其他标签页重新登录写入 `{ user }` 时，`storage` 监听会重新探测 Cookie 同步已登录态。
- `restore()` 只在 `restored` 后短路；网络错误允许下次路由导航重试，且无缓存会话时不置已登录（避免后续 401 误标「登录已失效」）。
- `App.vue` / `router/index.js`：以 `auth.authenticated` 判断跳转；`/admin` 页允许 `user` 为空（WebView 只种 Cookie）；登录页收到其他标签页同步的已登录态时自动进 `/chat`。
- 401 不触发会话失效的接口：`login`、`register`、`change-password`（改密输错旧密码也是 401）。
- `XH_BRIDGE`：`auth.js` 不再读 `window.XH_BRIDGE?.token`；`loadFromStorage` 只处理旧 token 迁移与 `{ user }`。
- 纯逻辑抽到 `src/utils/authSession.js`（旧存储解析/是否跳过 401 标记/Origin 无关的前端判断等）配 `node --test`。

### 2.3 macOS WKWebView

- 新增 `Shared/Services/XHWebViewAuth.swift`（SwiftPM target `WebViewAuthCore` + `Tests/WebViewAuthCoreTests`）：由 `token` + 页面 URL 构造 `Set-Cookie` 并通过 `HTTPCookie.cookies(withResponseHeaderFields:for:)` 解析为 `HTTPCookie`（保留 `HttpOnly`/`Secure`/`SameSite=Lax`）；`replaceAuthCookies` 先清同名旧 Cookie 再写入，供加载前注入与登出清理。
- `XHWebView` / `XHWebViewRepresentable`（macOS/iOS）增加可选 `cookies: [HTTPCookie]?`：创建 WebView 后先 `WKHTTPCookieStore.setCookie` 写入（nil 时保持原立即加载），再发起首次导航；`update*View` 在 `webView.url == nil`（首次加载准备期）不抢跑。`XHWebViewPanel` 透传 `cookies`。
- `BrowsePanelView.dashboardConfig`、`MessageDebugPanelView.configuration`：`XH_BRIDGE` 字典只保留 `baseURL`/`platform`/`externalLink`，删除 `token`；Cookie 由 `XHWebViewPanel(cookies:)` 传入（`XHWebViewAuth.makeAuthCookies(token:webBaseURL: DeviceManager.webBaseURL)`）。`MessageDebugPanelView` 保留 `token` 属性但只用于生成 Cookie，不再注入 JS。
- `DeviceManager.clearAuthState()` 追加清除 WebView 认证 Cookie，避免登出/401 后共享 `WKWebsiteDataStore` 残留旧会话。
- 本地单用户模式（`local_single_user`）仍可用同一路径：Swift 把本地 token 种成 Cookie，服务端本地 token 直通逻辑同时接受 Cookie。

### 2.4 兼容、发布与回滚

- **旧前端 + 新后端**：旧前端继续 Bearer，login/refresh 也会收到 Cookie 但被忽略；不影响旧 bundle 功能（后端 Bearer 优先）。
- **新前端 + 新后端**：Cookie 流程；旧 localStorage token 首次进入自动迁移，过期则重新登录。
- **新前端 + 旧后端**：旧后端不下发 Cookie → 新前端无法保持登录。因此发布必须**先后端、后前端**；回滚时先回滚前端（旧前端配新后端仍可用），不要单独把后端回滚到不含 Cookie 的版本。
- **Swift 原生接口**：服务器继续返回 `token` 且接受 Bearer，原生客户端零改动。
- **本地/dev**：`mode: debug` 下 Cookie 不带 `Secure`（HTTPS dev 也兼容）；Vite 代理 `/api` 改 `changeOrigin: false` 让 Host 与浏览器一致（否则同源 Origin 校验会 403）；`/images` 代理同改。

## 三、测试计划

### 3.1 自动化门禁

- 后端：`make ci`（`go build ./... && go vet ./... && go test ./... -count=1`，含覆盖率 ≥80）
- 前端：`make ci-frontend`（`node --test` + `vite build`）
- Swift：`swift test`；macOS/iOS `swiftc -typecheck`（按 AGENTS 的真实参数）

### 3.2 新增单测

**Go（`middleware/auth_test.go`、`middleware/cookie_test.go`、`controller/auth_test.go`）**

- `middleware`：
  - 仅 Cookie → 200 且 `user_id` 正确、`auth_via=cookie`；仅 Bearer → 200、`auth_via=bearer`；两者同时存在 → Bearer 优先。
  - 无效/过期 Cookie → 401 且响应带清 Cookie 的 `Set-Cookie`；无效 Bearer → 401 且**不**清 Cookie。
  - Cookie 认证的跨源 POST（`Origin: https://evil.example`）→ 403；同源 Origin → 通过；无 Origin → 通过；Bearer + 跨源 Origin 不受此校验影响。
  - `Secure` 判定：`mode=release` / TLS / `X-Forwarded-Proto: https` → `Secure`；debug 无 TLS → 不带 `Secure`。
  - 现有 local token 直通、DB 错误 500 等回归不变。
- `controller`：
  - login / register / refresh 成功响应带 `xhan_auth` Cookie 且含 `HttpOnly; SameSite=Lax; Path=/; Max-Age=<ttl*60>`；refresh 重新下发刷新 `Max-Age`；login 响应体仍含 `token`。
  - logout 响应清 Cookie（`Max-Age=0`/`Expires` 过去）且 token 被撤销；DB 失败时仍清 Cookie（现有日志语义）。
  - `local_auth` 的 refresh 不要求 Cookie。
  - 现有 auth 测试适配新参数（`secure`/`ttl`）。

**前端（`front-end/src/utils/authSession.test.js` + 可能的 `stores/auth` 纯逻辑）**

- 旧 `xhanhelper_auth` 解析：含 token + user → 迁移输入；仅 user → 不迁移；坏 JSON/空 → 安全降级。
- `shouldMarkSessionExpired(path)`：登录/注册 401 不标会话过期；其他接口 401 标。
- `classifyRefreshResult`：401 清会话并按是否有旧会话打失效标记；网络/5xx 不误登出、网络错误可重试。
- 请求层不再注入 `Authorization`（真实浏览器 E2E 抓请求头 + 源码检查）。
- store 级（`front-end/src/stores/auth.test.js`，Pinia + stub fetch/localStorage/BroadcastChannel）：
  - 旧 token 迁移成功并剥离 token；401 清存储 + 失效标记；
  - `change-password` 401 不清会话、其他接口 401 清会话；
  - logout 清理 + 广播且不带 Authorization；logout 请求失败留标记、restore 跳过探测、手动登录清标记；
  - 跨标签页登出后重新登录可重新探测同步；网络错误可重试且不误标失效。
- 多标签通知（BroadcastChannel + storage 事件）；浏览器 E2E + store 单测双覆盖。

**Swift（`Tests/` SwiftPM target，纯逻辑）**

- `XHWebViewBridge` 的 Cookie 构造：名称 `xhan_auth`、值转义、`Path=/`、`HttpOnly`、`SameSite=Lax`、HTTPS 带 `Secure` / HTTP 不带 `Secure`、正确 domain/path。
- 现有 `swift test` target 全部保持通过；不新增 UI 测试样例。

### 3.3 本地接口验证（curl）

启动本地 dev 后端（不改生产、不写 prod 库），验证：

| 场景 | 预期 |
|---|---|
| `POST /api/auth/login -c jar` | 200；`Set-Cookie: xhan_auth=...; Path=/; Max-Age=172800; HttpOnly; SameSite=Lax` |
| 只带 jar 调 `GET /api/tips` | 200 |
| 不带 Cookie/Bearer 调受保护接口 | 401 |
| 只带 `Authorization: Bearer <token>` | 200（旧前端/Swift 兼容） |
| `POST /api/auth/refresh -b jar` | 200 且响应刷新 `Set-Cookie`；jar 仍可用 |
| 伪造/过期 Cookie | 401 + `Set-Cookie` 清除 |
| `POST /api/auth/logout -b jar` | 200 + 清 Cookie；再用旧 Cookie 调接口 401 |
| Cookie + `Origin: https://evil.example` 的 POST | 403 |
| 公开 `/api/share/...` / `/api/health` | 不带 Cookie 正常 |

### 3.4 真实浏览器端到端（本地 Vite 代理 + 后端）

- 登录后控制台：`document.cookie` 不含 `xhan_auth`、`localStorage` 中没有 token；Network 请求头无 `Authorization`、带 `Cookie`。
- 刷新页面仍登录；SSE 聊天、上传、私有图片 `blob`、语音 `asr-ticket` 走通。
- 旧用户迁移：预置带有效旧 token 的 `localStorage["xhanhelper_auth"]` → 打开受保护页自动换 Cookie 并剥离 token；预置过期 token → 回登录页并清理。
- 登出：Cookie 清除、回登录页、另一标签页同步失效；`sessionExpired` 提示保留。
- `/admin` 在 macOS 测试实例 WKWebView 中已加载数据（见 3.5）；`/admin/message-debug/:id` 同一 Cookie 入口，未真机点验。两者 `window.XH_BRIDGE` 均无 `token` 字段。
- 模拟 XSS：页面脚本仍能以当前身份调 API（已知残余风险，记录不作失败）。

### 3.5 实际验证记录（2026-12-19，本地 test 实例）

- `make ci`：全绿，覆盖率 83.97%（≥80）；新增/调整 `middleware/cookie_test.go`、`middleware/auth_test.go`、`controller/auth_cookie_test.go` 等（含 Bearer 续期下发 Cookie、logout DB 报错仍清 Cookie 用例）。
- `make ci-frontend`：116 tests 全过 + `vite build` 通过（含 `stores/auth.test.js` store 级单测）。
- `swift test`：全过（含新增 `WebViewAuthCoreTests` 4 条）；macOS/iOS `swiftc -typecheck` 通过。
- 本地 `APP_ENV=test` 后端 + Vite 代理 curl 矩阵通过：
  - 注册/登录/续期下发 `xhan_auth=...; Path=/; Max-Age=172800; HttpOnly; SameSite=Lax`（本地 debug 无 `Secure`；release 的 `Secure` 由 Go 单测钉住）。
  - 仅 Cookie → 200；仅 Bearer → 200；无凭证 → 401；伪造 Cookie → 401 + 清 Cookie；跨源 `Origin` 写请求 → 403；同源 Origin → 200。
  - logout 清 Cookie 且撤销服务端 token；旧 Cookie 再用 → 401。
- Playwright 真实浏览器 E2E 全部通过：
  1. 新登录：`document.cookie` 无 `xhan_auth`，localStorage 仅 `{user}` 无 token，API 请求无 `Authorization`；Cookie 为 HttpOnly/SameSite=Lax。
  2. 刷新保持登录；页面内 `fetch('/api/tips')`、`/api/conversations` 返回 200。
  3. 多标签页登出同步 + Cookie/localStorage 清理 + 刷新停在登录页。
  4. 旧 localStorage 有效 token 自动迁移为 Cookie 并剥离 token；迁移后刷新不再带 Authorization。
  5. 无效旧 token → 清存储、回登录页、提示「登录已失效」。
  6. 模拟 XSS：JS 读不到 token。
  7. cookie-only（模拟 WKWebView 只种 Cookie、无缓存 user）访问 `/admin` 不被路由守卫弹回，API 200。
- 未验：生产部署与 Nginx 不在此轮执行范围。
- macOS 真机测试实例联调（`build_instance.sh uitest-cookie --remote-server --launch --bridge`，连本地 `APP_ENV=test` 后端 :8080 + Vite :5173）：
  - 打开首页「更多」→「监控看板」→ `panel:监控看版` 加载前端 `/admin`，页面出现「概览」「成本中心」及看板数据（截图确认不是登录页）。
  - 后端日志：页面加载先 `POST /api/auth/refresh` 200（仅 Cookie、无 body），随后 `/api/admin/*` 请求全部 403（测试用户非 admin，认证中间件已过、AdminOnly 拒绝，属预期），证明 WKHTTPCookieStore 种入的 HttpOnly Cookie 生效。
  - 未真机点验：消息调试面板（右键用户消息 → 调试）与登出清 Cookie 的 App 内流程；二者复用同一 `XHWebViewAuth` / 后端逻辑，已由单测与浏览器 E2E 覆盖。

## 四、验收

- 上述自动化命令全绿；
- 新增单测钉住 Cookie 属性、双轨认证、401 清 Cookie 边界、CSRF Origin、旧 token 迁移、Cookie 构造；
- 本地 curl 表与浏览器端到端结果记录在交付清单（含未验项及原因）；
- `docs/design/phase-2/p7-user-auth.md`、`docs/front-end/plan.md` 相关认证描述同步「后续变更」；
- 不修改 `AGENTS.md`（release 收口统一处理）。

## 五、已知限制 / 风险

- HttpOnly Cookie 防 token 被偷，但 XSS 仍可以当前身份发请求；需后续 CSP 加固。
- 旧 localStorage token 迁移窗口内该 token 仍短暂可读；过期或主动清除后消失。
- 登出 API 网络失败时 Cookie 可能残留（服务端 token 未撤销）；前端已清本地状态并写 `loggedOut` 标记阻止自动恢复，但残留 Cookie 在浏览器层面仍存在，需下次联网再登出或清站点数据。
- 新前端不可单独配合旧后端发布（顺序约束见 §2.4）。
- 本地/dev 与生产 `Secure` 属性不同，按环境验证。

## 六、回滚

- 当前分支未提交时：`git restore --staged --worktree .` + 删除未跟踪的 `docs/design/web-cookie-auth/` 即可回到 main。
- 上线后回滚：先回滚前端到旧 bundle（旧前端 Bearer 兼容新后端），再按需回滚后端；不要只回滚后端到不认识 Cookie 的版本。

## AGENTS.md 影响

- 架构：认证中间件由 Bearer 改为「Bearer 优先 + HttpOnly Cookie 兜底」；Web 不再存/注入 token；响应/认证契约变化
- API：`/api/auth/login`、`/register`、`/refresh` 增加 `Set-Cookie`，`/logout` 清 Cookie；Cookie 认证的写请求校验同源 Origin；`change-password` 的 401 不按会话失效处理
- 客户端：`XHWebView` 加载前通过 `WKHTTPCookieStore` 种 Cookie，`/admin` 与 `/admin/message-debug` 的 `XH_BRIDGE` 不再注入 token
- 测试：新增 Cookie 鉴权/CSRF/迁移/Cookie 构造单测；`--fast` 框架问题另行处理
