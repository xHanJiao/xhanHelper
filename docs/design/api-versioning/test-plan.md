# API 契约版本（X-API-Version）测试方案

对应设计文档：[`design.md`](design.md)。本文件只定义“怎么测、测到什么程度、什么算通过”，不包含实现代码。

## 一、测试策略与原则

- **分层**：能下沉到单测的全部下沉（Go httptest、Node mock fetch、Swift URLProtocol stub）；真机/浏览器只做冒烟和无法自动化的验收（Xcode 构建、真实日志、nginx 头部透传）。
- **不依赖线上常量改值**：`MinSupportedVersion` 过旧分支用可注入 min/current 的纯函数 `apiVersionReject` 测；不为了测试临时改生产常量。旧服务端响应头用 `X-API-Version: 0` 模拟（客户端把 0 视为比 v1 旧）。
- **不碰真实数据**：Go 测试全部 `httptest`/临时路由，不连库；curl 冒烟只连本地 dev 服务（MySQL dev 或专用测试账号），绝不碰 `~/Library/Application Support/xhanHelper/xhan_helper.db`（prod 库）；Swift/前端测试全部用 stub/fixture。
- **agent 不跑 `xcodebuild`**：编译验收分两层——agent 跑 `swift test` + `xcrun swiftc -typecheck`（macOS/iOS 真实设置）；app target 最终由用户在 Xcode 构建通过。
- **测试钉行为，不只钉“不报错”**：断言状态码、响应头、错误 `errMsg`、日志字段、meta 绑定值、请求头字节和源码守卫计数。

分层与范围：

| 层 | 工具/位置 | 覆盖 |
|---|---|---|
| L1 | `go test ./internal/middleware` | 通参绑定、版本语法、gate、豁免、日志 |
| L2 | `go test ./internal/controller` | 中间件顺序、CORS、健康/路由回归 |
| L3 | `cd front-end && node --test` | 前端头注入、426 文案、响应版本自检、SSE 错误分类、auth 归类 |
| L4 | `cd client/xHelper && swift test` | `APIRequest` 纯逻辑、`send`、SSEClient、源码守卫 |
| L5 | `xcrun swiftc -typecheck` + 用户 Xcode 构建 | `APIClient`/`DeviceManager` app 编译（SwiftPM 覆盖不到），MainActor 隔离 |
| L6 | curl / 浏览器 / 真机冒烟 | 真实 HTTP 头、日志、端到端回归 |

## 二、需求 → 测试用例映射

| 设计需求 | 测试用例/层 |
|---|---|
| 前端统一注入三通参头、不可覆盖、`publicGet` 例外 | L3 `client.test.js` × 方法矩阵、`clientMeta.test.js` |
| Swift 统一工厂注入三通参头、token 可空、错误文案解析 | L4 `APIRequestTests.swift` |
| 缺 `X-API-Version` 按 v1 兼容且上线不拒任何现有客户端 | L1/L2/L6 |
| `X-API-Version` 严格语法与 400 | L1 语法表、L6 curl |
| 版本闸门 426（过旧/过新）、gate 在 auth 前 | L1 纯函数表 + L2 router、L6 |
| 浏览器无头入口豁免 | L1 豁免矩阵、L2 `GET /api/images/:id/file`、L6 |
| `X-Request-ID`、`X-API-Version` 响应头 + 日志字段 | L1 `meta_test.go`/`logging_test.go`、L6 |
| CORS `Allow-Headers` / `Expose-Headers` | L2 router 测试、L6 |
| 客户端响应版本自检（新客户端打旧服务端） | L3 `clientMeta`/`client`、L4 `APIRequest`/`SSEClient`、L6 curl 响应头 |
| 426 文案可读（SSE/JSON）、非 JSON 回退 | L3 `client`/`sse`/`auth.test.js`、L4 `APIRequest`/`SSEClientCompletionTests` |
| 21 处请求 + 12 处响应收口不漏 | L4 源码守卫测试、L5 typecheck、L6 真机日志 |
| 现有路由/测试/日志打码/SSE 行为不回归 | L1/L2/L3/L4 全量 + `make ci`/`make ci-frontend` |

## 三、服务端测试

### 3.1 中间件单元测试（`server/internal/middleware/meta_test.go`）

用 `gin.New()` + 直接挂 `RequestMetaMiddleware()` / `RequireAPIVersion()` + `httptest`，不依赖真实依赖与 DB。测试路由提供 `/api/ping`（返回 `MetaFrom(c)` 快照）、`/api/ping-any`、豁免路径各一条、非 `/api` 路径一条。

**A. 通参绑定与响应头**

| 用例 | 输入 | 期望 |
|---|---|---|
| 完整头绑定 | `X-API-Version: 2`、`X-Client-Platform: web`、`X-Client-Version: v1.2.3+abc-dirty; rm -rf /` | handler 读到 `APIVersion=2`、`APIVersionSet=true`、`Platform=web`；`ClientVersion` 只留白名单字符并截断（无空格/`;`，≤64 字节）；响应 `X-Request-ID` 非空且等于 handler 读到的 `RequestID`；响应 `X-API-Version: 1` |
| 缺头 | 不传 `X-API-Version` | `APIVersion=1`、`APIVersionSet=false`、`APIVersionErr=""`；不带 `X-Client-*` 时 meta 字段为空 |
| 仅挂 `RequestMetaMiddleware` + 非法/空头（不挂 gate） | `X-API-Version: abc` / 有头空字符串 | 请求仍 200（中间件只绑定不拒绝）；handler 读到 `APIVersion=1`、`APIVersionSet=true`、`APIVersionErr!=""` |
| 非 /api 路径 | `/not-api` 不带任何头 | 中间件仍绑定，`X-Request-ID`/`X-API-Version` 响应头仍存在（统一传输层头） |
| 不安全头值 | 含空格、`;`、`<script>`、超长 200 字符的客户端头 | 唯一个别字段只保留安全字符、截断；不进入日志注入、不拒绝请求（平台/版本仅诊断） |

**B. `X-API-Version` 语法表**（`/api/ping`，断言状态码 + `errMsg`）

| 头值 | 存在性 | 期望 |
|---|---|---|
| 无此头 | 缺失 | 200（按 v1；日志 `api=?`） |
| 有头值为空字符串 | 存在 | 400「X-API-Version 格式错误」 |
| 空白串 `"   "` | 存在 | 400 |
| `"0"` / `"-1"` / `"+1"` / `"01"` / `"1.0"` / `"abc"` / `"999999999999999999999999"` | 存在 | 400 |
| `"1"`（含小写头名 `x-api-version` 验头名大小写不敏感） | 存在 | 通过 gate，handler 被调用 |
| `"2"`（当前 `APIVersion=1`） | 存在 | 426「服务端版本过旧，请稍后重试」，handler **不被调用**，响应仍带 `X-API-Version: 1` |

说明：空头测试用 `req.Header["X-Api-Version"] = []string{""}` 构造（不能和“没有该 header 键”混用）；实现用 `Header.Values(HeaderAPIVersion)` 判存在。

**C. 版本比较纯函数**（`apiVersionReject(meta, min, current)` 表驱动）

| meta | min/current | 期望 |
|---|---|---|
| `APIVersion=1, Set` | 1/1 | 通过（0） |
| `APIVersion=2, Set` | 1/3 | 通过（兼容窗口内） |
| `APIVersion=3, Set` | 1/3 | 通过（等于 current） |
| `APIVersion=2, Set` | 2/3 | 通过（`min == client < current` 边界） |
| `APIVersion=1, Set` | 2/3 | 426「客户端版本过旧，请刷新页面或更新客户端」 |
| `APIVersion=4, Set` | 1/3 | 426「服务端版本过旧，请稍后重试」 |
| `APIVersionErr="bad"` | 1/1 | 400「X-API-Version 格式错误」 |
| `APIVersionErr="bad", APIVersion=1` | 2/3 | 400（非法头优先于过旧/过新判断） |
| 缺头等价 `APIVersion=1` | 2/3 | 426 客户端过旧 |

**D. 豁免与路径边界矩阵**（带 `X-API-Version: 999`，若被拦会 426）

| 方法/路径 | 期望 |
|---|---|
| `GET /api/health` | 200（豁免） |
| `GET /api/share/:token`、`GET /api/share/artifacts/:token/images/:id` | 200（`/api/share/` 前缀豁免） |
| `GET /api/voice/asr` | 200（豁免；真实 WS upgrade 行为由现有 handler 测试/冒烟覆盖） |
| `GET /api/images/:id/file`（含 `?fit=1`） | 200（豁免，但仍由 handler 鉴权，下一节 router 验证） |
| `HEAD /api/images/x/file` | **不豁免**（仅 `GET` 豁免）→ 426 |
| `POST /api/images/:id/file`、`GET /api/images/x/file/extra` | **不豁免** → 426 |
| `GET /api/healthz`、`/api/sharefoo`、`/api/shared`、`/api/voice/asrx` | 近似路径均不豁免 → 426 |
| `GET /api/ping`、`GET /api` | 经过 gate（合法版本过、非法 400/过新 426） |
| `GET /apifoo`、`GET /images/abc.png` | 200（不拦） |
| `OPTIONS /api/ping-any`（测试路由显式注册 `r.OPTIONS`，或期望仅为“非 426”） | 跳过 gate，不被拦 |

**E. 错误包装与日志**

- 400/426 响应 `Content-Type: application/json`，body 为 `{"status":"error","errorCode":400/426,"errMsg":"..."}`；`X-Request-ID`、`X-API-Version` 仍存在；handler 不执行。gate 自身恰好打一行 `[api-version] reject <method> <path> rid=<rid> api=<api> status=<status>`；集成时 `RequestLogger` 还会另打一行 `[http]`/`[sse]`（两行 rid 必须相同，见 3.2），不要断言“日志总共只有一行”。
- 日志格式纯函数：`metaLogAPIVersion`：缺头 `?`、非法 `!`、合法数字原样；`metaLogClient`：全缺 `-`、`web/v1`、`macos/-`。
- `logging_test.go` 更新：`runLoggerAt`/`TestRequestLoggerSetsRequestID` 改挂 `RequestMetaMiddleware() + RequestLogger(...)`；新增带 `X-API-Version/X-Client-*` 请求日志含 `api=1 client=macos/1.0(1)`；缺头日志含 `api=? client=-`；原有打码/文本 body/长度/二进制测试保持全绿。

### 3.2 Router 集成测试（`server/internal/controller/api_version_router_test.go`）

复用 `routeTestConfig()` + `NewRouter`（现有测试已用同样入口，不连 DB/真实 handler 依赖）：

- **顺序**：`POST /api/chat`
  - `X-API-Version: abc` → 400（若 gate 在 auth 后会是 401，钉住 gate 在前）。
  - `X-API-Version: 2` → 426。
  - 缺头 / `X-API-Version: 1` → 落到测试 `AuthMiddleware` stub 的 401（证明缺头兼容放行且 gate 不误伤 v1）。
- **挂载顺序（真实 `NewRouter` + `RequestLogger`）**：复制 `routeTestConfig()` 并设置 `ExtraMiddleware: []gin.HandlerFunc{middleware.RequestLogger(log.New(&buf, "", 0))}` 后调 `NewRouter`：
  - `GET /api/health` 带 `X-API-Version: 1` + `X-Client-Platform: web` + `X-Client-Version: x` → 200；响应 `X-Request-ID` 等于日志中同一 `rid=`；日志含 `api=1 client=web/x`。
  - `POST /api/chat` 带 `X-API-Version: abc` → 400；响应 `X-Request-ID`、`[api-version] reject ... rid=`、`[http] ... rid=... status=400` 三处 rid 一致（若 `RequestMeta` 挂到 `RequestLogger` 之后，`rid` 会缺失/对不上而失败）。
  - 缺头请求日志含 `api=? client=-`；证明 `NewRouter` 真实挂载顺序正确，而非仅靠 3.1 手动拼装。
- **豁免仍鉴权**：`GET /api/images/whatever/file` 带 `X-API-Version: 999` 但无有效凭据 → 走到 auth stub 401（不是 426）；带合法凭据的鉴权由现有 handler 测试覆盖，不在这里伪造依赖。
- **CORS**：
  - OPTIONS `/api/health` + `Origin` + `Access-Control-Request-Method: GET` + `Access-Control-Request-Headers: x-api-version,x-client-platform,x-client-version` → 204，`Access-Control-Allow-Headers`（小写比较）包含三个头。
  - GET `/api/health` + `Origin` → 200，`Access-Control-Expose-Headers` 包含 `x-api-version`、`x-request-id`。
- **回归**：现有 `TestRouteInventory` 路由表不变；现有 `TestHealthOmitsRetiredActivityFlag`（无版本头）仍 200。

## 四、Web 前端测试（`front-end`，`node --test "src/**/*.test.js"`）

公共 fixture：`installFetch(handler)` 记录 `calls`（`url/init`）；`headerBag(map)` 提供 `.get(name)`；`makeResp({status,body,headers,blob,clone})` 可按用例覆写；`beforeEach` 设最小 `localStorage/window/document` 与 `setActivePinia(createPinia())`。注意 `node --test` 不解析 `@/` 别名：被测纯模块用相对导入（`clientMeta.js` → `../utils/embed.js`；`sse.js` 错误分类纯函数无 `@/` 别名依赖）。

### 4.1 `src/api/clientMeta.test.js`

- 默认 `clientHeaders()`：`X-API-Version: "1"`、`X-Client-Platform: "web"`、`X-Client-Version: "dev"`；`API_VERSION === 1`。
- `window.XH_BRIDGE = { platform: "macOS" }` → `clientPlatform()`/`X-Client-Platform` 为 `macos-webview`；`globalThis.__APP_VERSION__ = "v1.2.3+abc-dirty"` → `X-Client-Version` 取它；清理后回退 `dev`。
- `serverAPIVersion(headers)`：`undefined`/无 `.get`/缺头/`""`/`"abc"` → `1`；`"2"` → `2`；`"0"` → `0`（模拟旧服务端）。
- `isServerTooOld(headers)`：头 `0` → `true`；缺失/`1`/`2` → `false`（当前 `API_VERSION=1`）。

### 4.2 `src/api/client.test.js`

| 用例 | 断言 |
|---|---|
| 全方法头注入 | `api.get/post/patch/delete/postRaw/upload/blob/postBlob/stream/streamGet` 经 mock fetch 断言 `init.headers` 都含三个通参头且值正确；保留 `credentials: "same-origin"`、原有 `Content-Type`/`Accept` |
| 自定义头不覆盖通参 | `api.post(path, body, { headers: { "X-API-Version": "999", "X-Custom": "1" } })` → `X-API-Version` 仍 `"1"`，`X-Custom` 保留 |
| `publicGet` 不带头 | mock fetch 调 `api.publicGet('/api/share/x')` → `init.headers` 不含通参头（公开分享豁免） |
| 426 JSON 可读 | fetch 返回 426 + `{status:"error",errorCode:426,errMsg:"客户端版本过旧，请刷新页面或更新客户端"}` → `api.get`/`api.post`/`api.blob`/`api.stream` 均 reject `ApiError`，`name==='ApiError'`、`code===426`、`message===errMsg`（`blob` 不会把错误 JSON 当图片 blob） |
| 426 非 JSON 回退 | fetch 返回 426 + `clone().json()` 抛 `SyntaxError` → reject `ApiError(426, "客户端版本不兼容，请刷新页面或更新客户端")`，不是 `SyntaxError`/网络错误 |
| 响应服务端过旧 | 200 但 `X-API-Version: 0` → reject `ApiError(0, "服务端版本过旧，请稍后重试")`；缺头/`X-API-Version: 2` → 正常返回 data |
| 响应头缺失容错 | `makeResp` 不带 `headers`（现有测试风格）→ 按 1 正常通过，不抛 TypeError |
| `refreshSession` | 带 legacy token 时请求头含三通参 + `Authorization: Bearer old` + `Content-Type/Accept`；响应头 `0` 时 reject `ApiError(0, "服务端版本过旧，请稍后重试")`；正常 200 返回原 res 交给 auth |
| `refreshSession` 401 优先 | mock 返回 401 且响应头 `X-API-Version: 0` → `refreshSession` 原样 resolve 该 res（不抛版本 ApiError）；交给 auth store 后走 401 分类 |
| stream/streamGet 426 链路 | 426 响应经 `request()` 抛 `ApiError(errMsg)`（给 SSE `sse.js` 的 `classifyStreamError` 的输入）；200 时原样返回 Response 不被消费 body |

### 4.3 `src/utils/sse.test.js`（错误分类纯函数）

`classifyError(err)` 表驱动：

- `new TypeError(...)` → `{ message: "网络连接失败，请重试", kind: "network" }`
- `new ApiError(426, "客户端版本过旧，请刷新页面或更新客户端")` → `{ message: 同上, kind: "server" }`
- `new ApiError(0, "服务端版本过旧，请稍后重试")`（客户端响应头自检抛错）→ `{ message: "服务端版本过旧，请稍后重试", kind: "server" }`
- `new Error("HTTP 500")` → `{ message: "服务暂时不可用，请重试", kind: "server" }`
- 其他 `new Error("boom")` → `{ message: "boom", kind: "network" }`

### 4.4 `src/stores/auth.test.js` 更新与新增

- 假 `resp(status, data, headers = {})` 增加 `headers: headerBag(headers)`、`clone`（供 `refreshSession`/`request` 读头）；现有全部测试不改语义继续通过。
- 新增：有缓存 user 时 `restore()`，mock `/api/auth/refresh` 返回 200 且 `X-API-Version: 0` → `refreshSession` 抛 ApiError → `restore()` 按 `server-error` 分类：返回 `true`、`authenticated=true`、`sessionExpired=false`、保留缓存 user（与 network-error 重试不同，`restored=true` 后再次 `restore()` 不发请求）。
- 新增：401 + `X-API-Version: 0` 响应：`restore()` 仍按 401 清会话（`authenticated=false`、`sessionExpired=true`、清 localStorage），不被版本自检抢先吞成 server-error。
- 回归：401 清会话/过期标记、网络错误保留缓存、login 返回、logout 标记等现有用例保持通过。

## 五、Swift 客户端测试

### 5.1 `Package.swift` 与 `APIRequestTests.swift`

`Package.swift` 的 `ChatWireCore` sources 加入 `Services/APIRequest.swift`；新增 `Tests/ChatWireCoreTests/APIRequestTests.swift`（Foundation 测试，不依赖 AppKit/UIKit）。

**A. 头与 API 版本**

- `APIRequest.apiVersion == 1`；`APIRequest.platform == "macos"`（SwiftPM macOS 构建）；`clientVersion` 非空（读不到 Bundle 版本时为 `"dev"`）。
- `APIRequest.headers` 正好包含 `X-API-Version: 1`、`X-Client-Platform`、`X-Client-Version`。

**B. `makeRequest`**

- 传 `baseURL: "https://h.example"`、`token: "tok"`、`path: "/api/x?a=1"`、`method: "POST"`、`body: Data`、`headers: ["Content-Type": "application/json"]`、`timeout: 120` → URL/method/body/timeout 正确；`Authorization: Bearer tok`；三个通参头存在；`Content-Type` 保留。
- `token: nil` 与 `token: ""` → 请求**没有** `Authorization` 头（DeviceManager login/register 场景）；`method` 默认 GET、body nil、无 timeout 时不污染其它头。
- 非法 `baseURL`：用 `baseURL: "127.0.0.1:8080"` + `path: "/api/x"`（与 `LocalPaths.swift:173` 确认过 `URL(string:)` 返回 nil 的形态；不要用含空格的 `"http://bad url"`，新版 Foundation 可能自动百分号编码）→ 抛错 `localizedDescription == "服务地址无效：127.0.0.1:8080"`。
- 自定义 headers 不破坏三个通参头（比如附加 `If-None-Match`/`Accept` 后通参仍在）。

**C. `apiErrorMessage(from:status:)`**

- 统一包装 `{"status":"error","errorCode":426,"errMsg":"客户端版本过旧，请刷新页面或更新客户端"}` → 返回 `errMsg`。
- `err_msg` / `error` 旧键可回退（兼容老服务端/旧结构）；`errMsg` 为空串时回退；非 JSON / 空 body → `HTTP <status>`。
- 优先级：同时有 `errMsg` 与其他键时取 `errMsg`。

**D. 响应版本**

- `serverVersion`：无 `X-API-Version`、非 HTTP 响应、非数字/空值 → 1；`"0"` → 0；`"1"` → 1；`"2"` → 2。
- `isServerOlder`：服务端 `0` 相对本地 1 → true；1/2/缺失 → false。

**E. `send(_:session:)`**（测试用 `URLProtocol` stub 的 `URLSession(configuration:)` 注入；生产默认 `.shared`）

- 200 + `X-API-Version: 1` → 返回 data 与响应；200 缺版本头（按 1）→ 正常；200 + `X-API-Version: 2` → 正常（服务端更新）。
- 200 + `X-API-Version: 0` → 抛 `NSError`，`localizedDescription == "服务端版本过旧，请稍后重试"`，不返回 data。
- 426 + JSON `errMsg` → 抛 `NSError` code 426，`localizedDescription == errMsg`；426 非 JSON → 文案为 `HTTP 426`。
- 401/500 等非 426、版本头正常 → **不抛**，原样返回 `(Data, HTTPURLResponse)`（让 APIClient/DeviceManager 原有 401 登出/业务错误处理继续工作）。

### 5.2 `SSEClientCompletionTests.swift` 更新与新增

StubProtocol 需要支持每个用例独立的 `status`/`body`/`headerFields`（含 `Content-Type`、`X-API-Version`），并可记录 `startLoading`/`canInit` 时的 `URLRequest`。

- **既有用例回归**：clean close 无终帧 → `onComplete`；有 `done` 终帧 → 不 `onComplete`；非 2xx → `onError` 不 `onComplete`。错误体改 `{"errMsg":"boom"}` 并断言 `onError.localizedDescription == "boom"`（不再解析旧 `err_msg`）。
- **426 可读**：status 426 + `errMsg` → `onError` 文案为 `errMsg`；不触发 `onComplete`；不派发事件。
- **服务端过旧**：status 200 + `X-API-Version: 0` + 一个 meta 帧 → 不派发事件、不 `onComplete`，`onError` 文案「服务端版本过旧，请稍后重试」。
- **connect/resume 头**：stub 捕获请求头断言 `X-API-Version/Platform/Version`、`Authorization: Bearer tok`；`connect` 为 POST `/api/chat` + `Content-Type: application/json`，`resume` 为 GET `/api/chat/stream?...` + `Accept: text/event-stream`；`resume` 的 query `conversation_id/turn/from` 被保留。

### 5.3 源码守卫测试（`APIRequestTests.swift` 或独立 `APIRequestSourceGuardTests.swift`）

- 用 `#filePath` 自所在目录向上找到 `Package.swift`/仓库根（不写死层数），读取 `APIClient.swift`、`DeviceManager.swift`、`SSEClient.swift` 源文本。
- 禁止裸请求：
  - 三个文件均不出现 `URLRequest(` / `URLRequest(url:`（只能是 `APIRequest.makeRequest(...)` 返回的请求）。
  - `APIClient.swift`、`DeviceManager.swift` 不出现 `URLSession.shared.data(for:` / `URLSession.shared.dataTask`（统一走 `APIRequest.send`；SSEClient 自己的 delegate session 例外，走其 delegate 校验）。
  - `DeviceManager.swift` 不再出现 `parseAuthError` 的旧 `error` 键解析；`SSEClient.swift` 不再出现旧 `err_msg` 键解析。
- 计数钉住收口：
  - `APIRequest.makeRequest(` 出现次数：`APIClient` 15、`DeviceManager` 4、`SSEClient` 2（共 21）。
  - `APIRequest.send(` 出现次数：`APIClient` 7、`DeviceManager` 4（共 11；SSEClient delegate 的响应校验单独由行为测试覆盖）。
- 若测试路径在 CI/不同 worktree 失效，守卫测试要给出清晰失败信息（找不到文件则 fail，不静默跳过）。

### 5.4 编译与非 SwiftPM 代码验证

- `cd client/xHelper && swift test`：覆盖 5.1–5.3 与现有 SwiftPM 测试（含 `ChatWireCore` 原有 SSELineDecoder/StreamEvent 测试）。
- **app target 类型检查**（agent 执行，用真实项目设置；在 `client/xHelper/xHelper/Shared` 目录下运行，先按当前 worktree 生成源清单）：
  ```bash
  cd client/xHelper/xHelper/Shared
  find . -name '*.swift' | sed 's|^\./||' | sort > /tmp/shared.txt
  # DerivedData 路径从本机现有 Xcode 构建产物读取（不跑 xcodebuild）；示例：
  # ~/Library/Developer/Xcode/DerivedData/xHelper-*/Build/Products/Debug
  xcrun swiftc -typecheck -sdk "$(xcrun --show-sdk-path --sdk macosx)" \
    -target arm64-apple-macos26.3 -default-isolation MainActor -D DEBUG \
    -import-objc-header ../../xHelperMac/xHelperMac-Bridging-Header.h \
    -I "$DERIVED_DATA/Build/Products/Debug" \
    $(cat /tmp/shared.txt) ../../xHelperMac/*.swift ../../xHelperMac/CEF/*.swift
  # iOS（同目录；不传 macOS bridging header / xHelperMac 文件）：
  xcrun swiftc -typecheck -sdk "$(xcrun --show-sdk-path --sdk iphonesimulator)" \
    -target arm64-apple-ios26.0-simulator -default-isolation MainActor -D DEBUG \
    -I "$DERIVED_DATA/Build/Products/Debug-iphonesimulator" \
    $(cat /tmp/shared.txt) ../App.swift
  ```
  `/tmp/shared.txt` 为当前 worktree `Shared/` 相对文件清单（含新增 `APIRequest.swift`）；`DERIVED_DATA` 取现有 Xcode 构建的实际 DerivedData 目录（可由用户已有构建产物/环境读取，agent 不执行 `xcodebuild`）。此项是验证 `APIClient.swift`/`DeviceManager.swift`/`SSEClient.swift` 在 MainActor 默认隔离下能编译的关键。
- **用户 Xcode 构建**：macOS + iOS target 都构建通过（agent 不跑 `xcodebuild`）；若有编译错误按报错修后重跑上述 typecheck / swift test。

## 六、端到端与手工冒烟

前置：本地 dev 后端（`make dev` 或等价本地服务，MySQL dev / 专用测试账号；不碰 prod 数据），拿一个本地测试 token（或走无认证可测的豁免接口）；服务端日志可读取。

### 6.1 curl 验收表

| 请求 | 期望 |
|---|---|
| `GET /api/health` 无版本头 | 200；响应头有 `X-Request-ID`、`X-API-Version: 1` |
| `GET /api/tips` 带有效 token、无版本头 | 200（v1 兼容），日志 `api=? client=-`（或带平台头时 `client=...`） |
| 同 `/api/tips` + `X-API-Version: abc`（可无 token，gate 在 auth 前） | 400，body `errMsg == "X-API-Version 格式错误"` |
| 同 `/api/tips` + `X-API-Version: 2` | 426，body `errMsg == "服务端版本过旧，请稍后重试"`，响应头 `X-API-Version: 1` |
| 同 `/api/tips` + `X-API-Version: 1` + `X-Client-Platform: web` + `X-Client-Version: curl-test` | 200；日志该行含 `rid=<响应 X-Request-ID>`、`api=1`、`client=web/curl-test` |
| `GET /api/health` + `X-API-Version: 999` | 200（豁免） |
| `OPTIONS /api/health` + `Origin: https://web.example` + `Access-Control-Request-Method: GET` + `Access-Control-Request-Headers: x-api-version,x-client-platform,x-client-version` | 204，Allow-Headers 含三个新头（缺 `Access-Control-Request-Method` 会落 404，不能省） |
| 带 token 的 `GET /api/images/<id>/file` + `X-API-Version: 999`（或 `0`） | 仍走鉴权后的图片响应（200/404 都行，不能是 426；证明豁免只在版本闸门） |

### 6.2 浏览器 / 前端冒烟

- `make dev` 浏览器打开页面：DevTools Network 任选 GET/POST/SSE 请求，请求头含三个通参头；响应头可见 `X-API-Version`、`X-Request-ID`；后端日志 `client=web/<__APP_VERSION__> api=1`。
- 登录/加载会话/发一轮聊天（SSE）/上传一张图片：全部正常，无 400/426。
- 分享页（公开链接）可正常打开（`publicGet` 不带头、服务端 `/api/share/` 豁免）。
- 缺响应头/旧版本响应的客户端自检已由 `client.test.js` / `clientMeta.test.js` 覆盖，不在浏览器手工模拟。

### 6.3 真机 / 部署后冒烟

- 用户 Xcode 构建 macOS（及 iOS，若构建环境可用）后启动 app：登录、发一轮聊天；服务端日志出现 `client=macos/<Bundle 版本> api=1` 与正常 `rid`；没有 400/426。
- 真机浏览器面板/设置/文档等已有页面外零回归：主要验证 Swift 收口后的登录（login）、默认会话、chat SSE、上传/读取图片、语音 TTS（`POST /api/voice/tts`）。
- 部署到线上 nginx 后（仅人工，本次不做）：`curl -i https://<host>/api/health -H 'X-API-Version: 1' -H 'X-Client-Platform: curl' -H 'X-Client-Version: curl-test'` 验证 nginx 透传三头与回传 `X-API-Version`，并确认服务端日志出现 `api=1 client=curl/curl-test`；确认实际 nginx 配置未清洗自定义头。

## 七、兼容性场景覆盖矩阵

| 服务端 `APIVersion/Min` | 客户端契约 | 场景 | 覆盖方式 |
|---|---|---|---|
| 1 / 1 | 无头（老客户端） | 正常工作（v1 基线） | L1 缺头用例、L2 auth stub、L6 curl |
| 1 / 1 | 1（新客户端） | 正常 | L3/L4 头注入+响应自检通过、L6 |
| 1 / 1 | 2（新客户端/新前端） | 服务端 426「服务端版本过旧」 | L1 `X-API-Version: 2` 426、L6 curl |
| 1 / 1 | 客户端读到的服务端响应头为 0/缺失 | 客户端报「服务端版本过旧」（API_VERSION=2 时；当前用 0 模拟） | L3 `clientMeta`/`client`/`auth`、L4 `APIRequest`/`SSEClient` |
| min=2 / current=3 | 客户端 1 | 服务端 426「客户端版本过旧」 | L1 `apiVersionReject` 注入 min/current |
| min=1 / current=3 | 客户端 1/2（兼容窗口） | 通过 gate，业务按 `MetaFrom(c).APIVersion` 分支（分支本身待未来实现时加用例） | L1 C 表 `apiVersionReject` 的 2/1/3、3/1/3、2/2/3 通过行（当前真实常量 `current=1` 下该组合不可达，靠注入参数覆盖） |
| 任意 | 非法头 | 400 | L1 语法表、L2、L6 |
| 任意 | 豁免路径（无头） | 不拦 | L1 豁免矩阵、L2、L6 |

## 八、回归门禁与验收标准

每次实现/改测试后的命令（按顺序跑，失败即停）：

```bash
# 在仓库根执行（由当前 git worktree 推导，不写死绝对路径；实施时自然落在当前 worktree）
cd "$(git rev-parse --show-toplevel)"
make ci                 # Go build/vet/test（覆盖率门槛）+ 现有测试
make ci-frontend        # front-end node --test + vite build
(cd client/xHelper && swift test)
# 再按 5.4 跑 macOS / iOS xcrun swiftc -typecheck
python3 scripts/check-agents-md.py
git diff --check
```

验收通过条件：

1. L1–L4 新增用例与全量回归全绿；`make ci` 覆盖率不低于 `COVER_MIN`。
2. Swift `swift test` 通过；macOS/iOS `xcrun swiftc -typecheck` 通过；用户 Xcode 构建 macOS+iOS app target 通过。
3. L6 curl 表逐项有实测输出证据（贴状态码/响应头/日志行）；浏览器与真机冒烟通过；线上 nginx 透传为部署后一次性确认项（未上线标注未验）。
4. 方案/测试评审无遗留 P0–P2；`docs/design/api-versioning/design.md` 与本测试方案保持同步（例如后续再加日志/豁免项必须同步更新映射表）。
5. 文档交付核对：实现时按 design §八 清单给 `docs/design/backend-hardening/design.md` 追加「X-Request-ID 生成位置迁移到 RequestMeta，对外行为不变」的后续变更；核对 design.md 版本表与「AGENTS.md 影响」段措辞（`check-agents-md.py` 只查结构对账，查不到语义文档，需人工核对）。

## 九、不做 / 未覆盖与风险

- 不跑全量 UI 测试队列（本次不改 UI 交互；真机冒烟只覆盖登录/chat/SSE/图片/TTS 主要请求面，其余页面靠 L3/L4 单测与 typecheck）。
- 不测试“未来抬 `MinSupportedVersion` 后真实老客户端界面表现”：旧二进制/旧缓存无法改；只能通过 `apiVersionReject` 单测 + 当前缺头兼容回归验证服务端行为。
- 不测试前端全局 426 提示/自动升级（明确不在本期范围）；部分页面既有通用错误 toast 仍可能覆盖 `errMsg`，本期只保证 `request()` 抛出可读 `ApiError`、`sse.js` 聊天错误块与 `unwrap` 路径。
- `client/xHelper/scripts/uitest/` 与 `server/scripts/api-test-*.sh` 本期不改（缺头按 1 仍工作）；后续抬 min 前必须按设计文档检查清单同步，否则属于已知会失败的未来项。
- 真实 nginx 配置不在仓库（仅有 example），头部透传以部署后 curl 为准；这是未自动化的残留风险。
- Swift 源码守卫依赖 `#filePath` 找仓库根，测试在仓库外运行需按错误提示处理；SwiftPM 不编译 `APIClient`/`DeviceManager`，依赖 5.4 typecheck + 用户 Xcode 构建兜底。
- 当前没有实际可执行的 Go/TS/Swift 测试代码在本文件范围内（本期只出测试方案）；恢复实现后需按上述文件落地并走过评审。

## 后续变更

- 2026-12-21（release/2026-12-21）：与 `feat/frontend-data-state` 合并后，错误分类用例统一到 `front-end/src/utils/sse.test.js`（`isNetworkError` / `classifyStreamError`），`streamError.js/test.js` 不单独保留。
