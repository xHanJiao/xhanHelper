# API 契约版本（X-API-Version）与统一请求通参

## 一、要解决什么

`/api` 的请求/响应契约由服务端定义，但调用方有 web 前端（nginx 托管的 Vue / PWA 缓存 / 本地内嵌 dist）和 Swift 客户端（macOS / iOS）。目前没有接口版本号，也没有服务端统一绑定的请求通参：

- 旧客户端兼容靠“每个字段各自可选 / 忽略未知字段 + 先更客户端再起服务端”的约定；破坏性变更没有明确的拒绝面，或在旧端静默错跑。
- `X-Request-ID` 由 `RequestLogger` 内部生成并回写响应头，不进 gin context，handler 拿不到；服务端也不认识客户端平台/构建版本。
- 客户端版本信息只用于各自 UI 展示（`__APP_VERSION__` / Bundle），不随请求发出。

目标：用最小的 HTTP 头约定，把「接口契约版本」显式化；服务端集中绑定并校验通参；客户端统一注入请求头并校验服务端版本。**不引入逐接口版本、不落库、不改业务数据 schema**。

## 二、三个版本概念

| 名称 | 来源 | 含义 |
|---|---|---|
| `X-API-Version`（请求头） | 前端/Swift 编译进代码里的常量，同一条契约编号线 | 这版客户端是按服务端 API 第几版写的 |
| `X-API-Version`（响应头） | 服务端 `RequestMetaMiddleware` | 服务端当前 `APIVersion` |
| `X-Client-Platform` / `X-Client-Version` | 前端 `__APP_VERSION__`（普通页面 `web`、macOS 内嵌 WebView `macos-webview`）；Swift `Bundle` 版本（`macos` / `ios`） | 客户端自己的发版/构建标识，只用于日志排查，不参与兼容判断 |
| `MinSupportedVersion` | 服务端常量 | 服务端仍接受的最低契约版本 |

`X-API-Version` 是**服务端契约的版本号**，前端与客户端共用同一条编号线（不是各自独立的“前端 API 版本 / 客户端 API 版本”）。正常同一次提交里服务端常量与两端编译常量一起更新；线上允许因发布滞后暂时不同。

能工作的条件：

```
MinSupportedVersion ≤ 客户端编译的 API_VERSION ≤ 服务端 APIVersion
```

缺请求头按 `1` 处理（机制上线前的老客户端等价于 v1 基线）。

## 三、递增与兼容窗口规则

1. **仅不兼容变更才递增 `APIVersion`**（整数 `+1`）：
   - 删除/重命名请求或响应字段、改变字段类型/语义/单位/默认行为、收紧校验（新必填参数、更小上限、更严格枚举）、删除接口/SSE 事件/工具、改变鉴权或错误码语义。
   - 兼容性新增（新可选字段、新接口、新 SSE 事件、放宽校验）**不递增**；现有客户端忽略未知字段/事件，新客户端把缺字段当可选。
2. 递增时**同一次提交**更新：服务端 `middleware.APIVersion`、前端 `clientMeta.js` 的 `API_VERSION`、Swift `APIRequest.swift` 的 `apiVersion`，并在本文末尾「版本表」记一行。
3. **默认保留旧版兼容窗口**：`MinSupportedVersion` 不随 `APIVersion` 自动抬，缺头仍按 1。服务端在需要兼容旧端的处理里按 `middleware.MetaFrom(c).APIVersion` 保留旧分支。
4. 只有**明确放弃旧客户端/旧行为无法保留**时才抬 `MinSupportedVersion`；同一次提交更新版本表并写明原因。抬之前检查：旧 web 缓存/PWA、旧 Swift 构建、`server/scripts/api-test-*.sh` 等直接打 `/api` 的脚本，以及整组 `client/xHelper/scripts/uitest/` 直连 `/api` 的驱动与夹具（`drivers/api_client.py`、`targets/xhan_helper/dev_auth.py`、`targets/xhan_helper/seed.py`、`tests/xhan_helper/*.py` 如 `test_contracts.py` 的 404 期望）——统一给驱动注入 `X-API-Version` 并同步相关断言/豁免后再抬。
5. 版本号起始为 `1`（机制落地时的契约基线）。

> 该规则写入 AGENTS.md；按仓库约定先在本文「AGENTS.md 影响」记录，release 收口统一落笔。

## 四、服务端设计

### 4.1 中间件与挂载

`server/internal/middleware/meta.go`：

- 常量：`APIVersion = 1`、`MinSupportedVersion = 1`；请求/响应头名常量。
- `RequestMeta`：`RequestID`（服务端生成 UUID，写入响应头 `X-Request-ID`）、`APIVersion`（解析后的契约号，缺失或非法时为 1）、`APIVersionSet`（客户端是否带版本头）、`APIVersionErr`（非法头原因，供 gate 拒 400）、`Platform`、`ClientVersion`（安全字符白名单，单个值 ≤64 字节，仅日志用）。
- `RequestMetaMiddleware()`：全局解析并写入 gin ctx（`c.Set`），响应设置 `X-Request-ID` 与 `X-API-Version: <APIVersion>`。**只绑定不拒绝**（对非法/空头也不返回，只记在 `APIVersionErr`；避免在 CORS 前挡住预检）。
- `MetaFrom(c)`：handler/日志读取绑定值；缺失时按 v1 语义返回默认值。
- `apiVersionReject(meta RequestMeta, min, current int) (status int, msg string)`：纯函数判定（非法头 → 400；`meta.APIVersion < min` → 426 客户端过旧；`meta.APIVersion > current` → 426 服务端过旧；否则 0/通过），gate 调用它；测试注入任意 `min/current` 覆盖当前常量下不可达的过旧分支，不修改生产常量。
- `RequireAPIVersion()`：版本闸门：
  - 只处理 `/api` 自身与 `/api/` 前缀（严格 `path == "/api" || strings.HasPrefix(path, "/api/")`，`/apifoo` 不拦）；非 `/api`（`/images/*`、静态资源）放行；`OPTIONS` 放行。
  - 豁免：`/api/health`、`/api/share/` 前缀（公开分享页导航与分享图，浏览器原生请求带不了自定义头）、`/api/voice/asr`（WebSocket 带不了头）、以及 **`GET /api/images/:id/file`**（历史分享文档/PDF 导出里的 `<img src="/api/images/...">` 原生请求只带 Cookie；豁免的只是版本闸门，图片接口自身的鉴权/权限仍照常执行）。豁免都是精确匹配/前缀匹配，不接受近似路径（如 `/api/healthz`、`/api/shared`、`/api/images/x/file/extra`、`HEAD /api/images/x/file` 均不豁免）。
  - `X-API-Version` 语法：仅接受 ASCII 十进制正整数（`^[1-9][0-9]*$`，值 ≥ 1）；缺头按 1；**头存在但值为空/空白/`0`/负数/`+1`/`01`/`1.0`/超大溢出**一律非法 → 400（`APIVersionErr` 非空）；`APIVersion` 的错误文案「X-API-Version 格式错误」。
  - `< MinSupportedVersion` → 426「客户端版本过旧，请刷新页面或更新客户端」。
  - `> APIVersion` → 426「服务端版本过旧，请稍后重试」。
  - 错误用统一 `view.JSONError` 包装；gate 自身打一行 `[api-version] reject <method> <path> rid=<rid> api=<api> status=<status>`（访问日志 `[http]`/`[sse]` 另计一行）。

`server/internal/controller/router.go` 挂载顺序（所有路由与测试入口自动获得）：

```
gin.Logger / gin.Recovery
→ middleware.RequestMetaMiddleware()
→ rc.ExtraMiddleware（当前为 middleware.RequestLogger）
→ cors.New(...)
→ middleware.RequireAPIVersion()
→ 路由
```

CORS：`AllowHeaders` 补 `X-API-Version`、`X-Client-Platform`、`X-Client-Version`；`ExposeHeaders` 补 `X-API-Version`。

补充边界：

- admin/extra/cost/subagent 等路由组都基于同一个 `router` engine 创建，会继承 `NewRouter` 里注册的全局中间件；Gin 的 NoRoute 也带全局中间件（未知 `/api/*` 在抬 min 后会先被 426/400 拦截，可接受）。
- `RequestMeta` 的解析值做安全字符白名单 + 截断，避免客户端头污染日志；缺头与空头要分清（用 `c.Request.Header.Values(HeaderAPIVersion)` 判存在：不存在=缺头按 1；存在但为空/空白=非法 400）。
- `RequestMeta` 只解析绑定、不拒绝；`RequireAPIVersion` 在 CORS 后执行（`gin-contrib/cors` 对预检直接 `204` 中止，天然不进 gate；gate 内仍显式跳过 `OPTIONS` 兜底）。

### 4.2 日志

`RequestLogger` 不再自己生成 UUID：从 `MetaFrom(c)` 读取 `RequestID`，日志行保留 `rid=` 并在其后增加 `api=`、`client=`：

- `api=1` 表示带了合法头；`api=?` 表示缺头（按 1 兼容）；`api=!` 表示非法头（纯函数 `metaLogAPIVersion(meta)` 产出）。
- `client=<platform>/<version>`；缺省为 `-`（纯函数 `metaLogClient(meta)` 产出）。

现有 `X-Request-ID` 行为不变（服务端生成、回写响应头、进访问日志），不信任客户端传入的 `X-Request-ID`。

### 4.3 兼容窗口与 426

- 初始 `MinSupportedVersion = APIVersion = 1`，缺头按 1，**上线本机制不会拒绝任何现有客户端**。
- 旧端兼容不是自动的：真正不兼容时要按 `MetaFrom(c).APIVersion` 分支保留旧行为，否则应抬 `MinSupportedVersion`。
- 426 响应沿用统一 `{status:"error", errorCode:426, errMsg:"..."}`；`X-API-Version` 响应头照样下发（含 426/400 响应）。

## 五、Web 前端设计

- `front-end/src/api/clientMeta.js`（用相对导入 `../utils/embed.js`，保持 `node --test` 可直接加载）：
  - `API_VERSION = 1`；`clientPlatform()`（`isMacEmbedded()` 区分 `macos-webview` / `web`）与 `clientHeaders()` 返回三个头；`X-Client-Version` 取 Vite define 的 `__APP_VERSION__`，Node 测试无该全局时回退 `'dev'`。
  - `serverAPIVersion(headers)` 读响应头 `X-API-Version`，缺失/非数字按 `1`；数值 `0` 保留为 `0`（比 v1 旧，用于自检与测试；合法服务端不会发 0）；`isServerTooOld(headers)` 判断是否低于 `API_VERSION`。
  - 响应头读取对 `res.headers` 缺失做容错（缺失按 1），兼容现有测试里的假响应对象。
- `front-end/src/api/client.js`：
  - `request()`、`refreshSession()` 都合并 `clientHeaders()`（调用方自定义头在前，通参随后，不能被覆盖）；`publicGet` 是公开分享页，不带头。
  - 历史分享文档/PDF 导出里的 `<img src="/api/images/:id/file">` 原生请求不改 blob 化，依赖服务端对 `GET /api/images/:id/file` 的版本豁免（见 4.1）；不改 `docs/design/document-images.md`。
  - `request()` 对 426 用 `res.clone().json()` 取 `errMsg` 抛 `ApiError(426, errMsg)`（可读文案）；非 JSON 错误体（nginx/代理页等）`try/catch` 回退到固定可读文案 `'客户端版本不兼容，请刷新页面或更新客户端'`，不把 `SyntaxError` 归成网络错误；响应头显示服务端版本低于本地 `API_VERSION` 时抛 `ApiError(0, '服务端版本过旧，请稍后重试')`。
  - `refreshSession()`：401 原样返回交给 auth store 分类（即使响应头版本低也不做版本自检，避免吞掉 401）；非 401 响应做服务端版本检查，过旧抛 `ApiError(0, '服务端版本过旧，请稍后重试')`。
- `front-end/src/stores/auth.js`：启动 `restore()` 里 `refreshSession` 抛 `ApiError` 时归为 `server-error`（不再误判成 network-error 重试）。
- `front-end/src/utils/sse.js`（与 `feat/frontend-data-state` 合并后统一这里）：`useChatSSE.js` 从该模块 import `isNetworkError` / `classifyStreamError`（无 `@/` 别名，`node --test` 可直测）：网络层（`kind='network'` 或 `TypeError`）→ network；`ApiError`（含 426/服务端版本过旧的 `errMsg`）与 `AuthError` → `{message, kind: 'server'}`；其余异常 → 服务端通用中文文案。SSE 的 426 由 `request()` 抛出 `ApiError` 后进入该分支，聊天错误块显示服务端 `errMsg`。
- **不在本次**：前端全局 426 toast / 统一错误处理 / 自动刷新升级引导（后续统一错误处理另行实现）；部分页面的既有通用 toast 文案保持现状。

## 六、Swift 客户端设计

`client/xHelper/xHelper/Shared/Services/APIRequest.swift`（Foundation-only，放进 `Package.swift` 的 `ChatWireCore` target）：

- 定义 `nonisolated enum APIRequest`（**连同全部 static 成员显式 nonisolated**；工程是 `SWIFT_DEFAULT_ACTOR_ISOLATION = MainActor`，若不显式 nonisolated，`makeRequest`/`apiErrorMessage`/版本解析/`send` 会被推断成 MainActor，`SSEClient` 的 `connect`/`resume` 和 `nonisolated` delegate 回调调用时 app target 编译失败；`ChatWireCore` target 与 app target 都要能编）：
  - `apiVersion = 1`、`platform`（`#if os(iOS)` → `ios`，否则 `macos`）、`clientVersion`（Bundle 短版本+构建号，取不到 `dev`）。
  - `headers` 三个通参头。
- `makeRequest(baseURL:token:path:method:body:headers:timeout:)`：唯一构造自家后端 `URLRequest` 的入口，统一注入通参；`token: String?` 为空/nil 时不加 `Authorization`（login/register 无 token）；服务地址非法复用原「服务地址无效」错误文案。
- `apiErrorMessage(from:data,status:)`：解析统一 JSON 的 `errMsg`（兼容 `err_msg` / `error` 旧键，兜底 `HTTP <status>`）。
- 响应版本检查：`serverVersion(from:)`（缺头/非数字按 1；数值 `0` 保留为 `0`，用于自检与测试）、`isServerOlder`；`send(_:session:)` 统一发 `URLSession.shared.data(for:)`（`session` 参数默认 `.shared`，测试可注入带 `URLProtocol` stub 的 session），遇 426 或服务端版本低于本地 `apiVersion` 抛可读 `NSError`；其他状态原样返回给调用方处理。
- `SSEClient` 走自己的 delegate session：构造请求用 `makeRequest`；响应头校验 `X-API-Version`（低于本地时丢弃流并 `onError`）；非 2xx 用 `apiErrorMessage`（修掉原来解析 `err_msg` 对不上 `errMsg` 的问题）。

收口清单（源码守卫钉住）：

- 请求构造 **21 处**：`APIClient` 15、`DeviceManager` 4、`SSEClient` 2。
- 响应处理 **12 处**：`APIClient` 7 处 `URLSession.shared.data(for:)`、`DeviceManager` 4 处、`SSEClient` delegate 1 处。
- `DeviceManager` 的 `parseAuthError`（解析 `error` 字段）与默认会话错误、`APIClient.doRequest`/`doRequestStatusOnly` 的裸错误 body 统一改用 `apiErrorMessage`。
- 例外（不注入、不校验）：`VoiceChatService` 的 `/api/voice/asr` WebSocket（ticket 已走带头 HTTP）、`LocalBackendManager /api/health`、`DocumentReaderView` 取公开 `/images/...`、`LocalConnectionProbe`/`FaviconStore`/`BrowserToolProvider` 等外部请求。

`Package.swift` 增加 `ChatWireCoreTests` 用例：`APIRequest.headers` 头值、`makeRequest` 注入（含 nil token 不加 Authorization、method/body/timeout 透传、非法地址报错）、`apiErrorMessage`（含 `errMsg` 键与非 JSON 兜底）、版本比较、源码守卫（扫 `APIClient.swift`/`DeviceManager.swift`/`SSEClient.swift` 不得出现裸 `URLRequest(`，以及 `APIClient`/`DeviceManager` 不得直接 `URLSession.shared.data`）；更新现有 `SSEClientCompletionTests` 的错误体字段（`errMsg`）并补 426/服务端过旧断言。

注意：`APIClient.swift`、`DeviceManager.swift` 不在任何 SwiftPM target 里，`swift test` **不会编译**这 21 处请求 + 12 处响应的改造；验收必须包含 AGENTS 约定的 `xcrun swiftc -typecheck`（macOS 与 iOS 两套真实 source set / 真实 SDK / 设置 `-default-isolation MainActor`、`-D DEBUG`）以及用户 Xcode 构建 macOS + iOS app target 通过（agent 不跑 xcodebuild）。

## 七、不做 / 后续

- 不做逐接口版本或 feature-flag 协商；全局契约号 + 兼容窗口够用。
- 不落库、不做客户端版本分布统计（日志可 grep）。
- 不做前端全局 426 toast / 自动 reload / 升级引导；不统一改造现有错误处理（用户已确认后续另行统一处理）。
- 不做 `X-Request-ID` 客户端生成/透传。

## 八、实施清单（文件级）

- 服务端：
  - 新增 `server/internal/middleware/meta.go`、`meta_test.go`。
  - 修改 `server/internal/middleware/logging.go`、`logging_test.go`（读 `MetaFrom`；测试挂 `RequestMetaMiddleware`）。
  - 修改 `server/internal/controller/router.go`（RequestMeta 在 ExtraMiddleware 前、CORS after gate、Allow/Expose 头）。
  - 新增 `server/internal/controller/api_version_router_test.go`（gate 在 auth 前、CORS、豁免）。
- Web：
  - 新增 `front-end/src/api/clientMeta.js` + `clientMeta.test.js`（三头、平台切换、`__APP_VERSION__` 回退 `dev`、`serverAPIVersion`/`isServerTooOld`）。
  - 修改 `front-end/src/api/client.js` + 新增 `client.test.js`（头注入且不被自定义头覆盖、426 可读文案、非 JSON 426 回退、响应版本自检、refreshSession）。
  - 扩展 `front-end/src/utils/sse.js` + `sse.test.js`（`ApiError`→server+errMsg、TypeError/`ApiError(kind=network)`→network、其余→server 通用）；修改 `front-end/src/composables/useChatSSE.js` 从该模块 import `isNetworkError`/`classifyStreamError`。
  - 修改 `front-end/src/stores/auth.js`；`front-end/src/stores/auth.test.js` 更新 `resp()` fixture 带 `headers`/`clone` 并补 `ApiError`→`server-error` 用例。
- Swift：
  - 新增 `client/xHelper/xHelper/Shared/Services/APIRequest.swift`（`nonisolated enum APIRequest`：`apiVersion`/`platform`/`clientVersion`/`headers`/`makeRequest`/`apiErrorMessage`/`send`）。
  - 修改 `APIClient.swift`（15 请求 + 7 响应 + 统一错误解析）、`DeviceManager.swift`（4 请求 + 4 响应 + `parseAuthError`/默认会话错误；logout/login/register 带 token 时注入、无 token 不注入 Authorization）、`SSEClient.swift`（2 请求 + 响应头校验 + `errMsg` 解析）。
  - 修改 `client/xHelper/Package.swift`（`APIRequest.swift` 加入 `ChatWireCore` sources）、新增 `Tests/ChatWireCoreTests/APIRequestTests.swift`（含源码守卫）、更新 `SSEClientCompletionTests.swift`。
- 文档：本文件；`docs/design/backend-hardening/design.md` 追加一条后续变更说明 X-Request-ID 生成位置迁移（对外行为不变）。

## 九、验证

详细测试方案见 [`test-plan.md`](test-plan.md)（分层用例、fixture、源码守卫、兼容矩阵、curl 验收与门禁），本节只列摘要。

- 服务端单测：缺失头=1 且通过、合法头绑定并进日志、非法头 400（空头/`0`/负数/`+1`/`01`/`1.0`/溢出/非数字）、过新 426、过旧（helper 注入 min=2）426、豁免路径放行（含 `GET /api/images/:id/file`）、`/apifoo` 不拦、OPTIONS 放行、CORS allow/expose 头、`X-Request-ID`/`X-API-Version` 响应头。
- Web：`front-end` `node --test` 覆盖头注入、426 `errMsg` 与非 JSON 回退、响应版本自检、refreshSession 头、`sse` 错误分类、auth restore 的 `ApiError` 分类。
- Swift：`swift test`（client/xHelper）覆盖 `APIRequest` 纯逻辑/错误解析/版本比较/SSEClient 426/源码守卫；app target 的 `APIClient.swift`/`DeviceManager.swift` 不在 SwiftPM target，由 `xcrun swiftc -typecheck`（macOS+iOS 真实设置）检查，并让用户在 Xcode 构建 macOS+iOS app target 确认（agent 不跑 xcodebuild）。
- 全量门禁：`make ci`、`make ci-frontend`、`swift test`（client/xHelper）、`python3 scripts/check-agents-md.py`、`git diff --check`。
- 端到端：本地起服务后 `curl` 验证缺头可用、`X-API-Version: abc` 400、`X-API-Version: 2` 426、豁免路径（含 `GET /api/images/:id/file`）不拦；本次不改 UI 交互/不跑真机 UI 队列（可在评审后补）。

## 十、已知边界与风险

- 兼容窗口不是自动兼容：被保留的旧版若真受影响，服务端必须按 `meta.APIVersion` 保留旧分支；保留不了就抬 `MinSupportedVersion`。
- 机制上线前的老前端/老 Swift 二进制不带任何通参头（按 v1 兼容），也看不懂 426 的新文案；真正抬 min 时它们最坏显示通用 toast/原始错误，无法回头修补。
- 部分 Vue 页面 catch 会用固定文案覆盖 `errMsg`；本次按要求不做全局统一错误处理/426 toast，能透出 `error.message` 的路径与 SSE 聊天错误块显示可读文案即可。
- 响应头版本自检依赖服务端每个响应都带 `X-API-Version`；老服务端缺头按 1，所以在 `API_VERSION=1` 阶段不会误报。未来递增契约号前必须先上线带响应头的服务端，再发新客户端（版本表/发布顺序规则需遵守）。
- PWA Service Worker 只预缓存静态资源、不缓存 API 响应，不会把缺版本头的旧响应喂给响应自检；旧缓存前端仍按 v1 兼容。
- 回滚：改动仅涉及 HTTP 头/中间件/请求封装的纯代码逻辑，无数据库 schema、无路由增删、无存储迁移；直接回滚代码即可，旧客户端缺头=1 不依赖新服务端逻辑。

## 版本表

| API 版本 | 日期 | 变更 | MinSupportedVersion |
|---|---|---|---|
| 1 | 2026-12-21 | 引入 `X-API-Version` 与通参中间件；基线 | 1 |

## AGENTS.md 影响

规则（release 收口写入 AGENTS.md 的 API/通信约定段）：

> 接口契约版本 `X-API-Version`：仅不兼容变更才递增 `APIVersion`（服务端常量与前端/Swift 常量同一次提交更新，并在 `docs/design/api-versioning/design.md` 版本表记一行）；兼容性新增不递增。服务端默认保留旧版兼容窗口，`MinSupportedVersion` 不随 `APIVersion` 自动抬，缺头按 1；只有明确放弃旧客户端/旧行为无法保留时才抬 `MinSupportedVersion` 并记录原因（抬前同步直连 `/api` 的脚本与 `client/xHelper/scripts/uitest/` 驱动）。每个 `/api` 请求由统一入口带上 `X-API-Version` / `X-Client-Platform` / `X-Client-Version`（前端 `client.js`、Swift `APIRequest.swift` 工厂，禁止裸 `URLRequest` 打自家后端）；客户端校验响应 `X-API-Version` 不低于自己的契约号。浏览器原生无头入口豁免（`/api/health`、`/api/share/`、`/api/voice/asr`、`GET /api/images/:id/file`、非 `/api` 的 `/images/*`）。

另：`RequestLogger` 不再生成 `X-Request-ID`（改由 `RequestMetaMiddleware` 绑定并回写），对外行为不变；`docs/design/backend-hardening/design.md` 的 X-Request-ID 描述仍成立（补充说明见后续变更）。

## 后续变更

- 2026-12-21（release/2026-12-21）：与 `feat/frontend-data-state` 合并时统一前端错误分类到 `front-end/src/utils/sse.js`，不保留重复的 `utils/streamError.js`；`useChatSSE.js` 使用 `isNetworkError`/`classifyStreamError`。`client.js` 保留 `publicGet` 不注入通参头（`skipClientMeta`），并让 426 分支先于通用非 2xx 归一，保证两种错误模型的文案/测试同时成立。
