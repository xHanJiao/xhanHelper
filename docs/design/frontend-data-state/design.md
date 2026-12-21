# 前端错误透传 + Loading / Empty / Error 统一（DataState）

- 日期：2026-12-21
- 状态：已实现（2026-12-21，浏览器冒烟通过，提交见 `feat/frontend-data-state`）
- 分支：`feat/frontend-data-state`
- 相关：评审稿 `.opencode/plan/frontend-data-state/development.md`、`testing.md`（gitignore）

## 估算

估算（开工）：6 面 / 2 缝（0 条需先建探针）/ 0 次原生真机往返（本地浏览器冒烟）/ 0 个待拍决定 · ~3–5h
估算（定稿）：5 面 / 2 缝（0 条需先建探针）/ 0 次原生真机往返 / 0 个待拍决定 · ~3–4h

## 定锚

- **做什么**：让后端错误（统一 JSONError / 非 JSON 响应 / 网络错误 / 聊天前置错误 / 凭证 401）经前端统一归一后正确展示；新增 `DataState` 统一 Loading / Empty / Error + 重试并接入各列表/详情页；操作 toast 统一走 `errorMessage`。
- **不做什么**：不改 SSE 协议与挂起/续传状态机（只做错误归一与网络错误判定兼容）；不做 187 条后端英文文案全量中文化；不改原生客户端；不引入 Vue 测试框架 / E2E 框架。
- **怎么算做完**：`front-end` `node --test` 与 `vite build`、`make ci` 全绿；`DataState` 四态预览通过；按 `testing.md` 完成浏览器冒烟；reviewer 通过后提交。

## 背景与问题

- 后端统一错误 `view.JSONError` 返回非 2xx + `{status:"error", errorCode, errMsg, data:null}`；前端 `unwrap` 能识别 `errorCode`，但：
  - `api/client.js::request` 只拦 401，不检查 `res.ok`；旧 `document.go` 有 10 处裸 `{error:...}`，`unwrap` 当合法数据返回 → 删除不存在文档误报成功。
  - 多数页面 catch 后丢弃 `e` 写死 toast（42 处 `message.error` 中 34 处硬编码），后端 `errMsg` 不展示。
  - 列表失败后数组为空、`loading=false` → 落成「还没有xx」Empty 而非错误态，无重试。
  - 少数页面直接展示 `e.message` / 原始异常英文；聊天前置非 2xx 只抛 `HTTP status`，丢失 `errMsg`。
  - 所有 401 统一抛 `AuthError('未登录或 token 已过期')`，改密输错旧密码会显示成会话过期。
  - 无公共 Loading / Empty / Error 组件，`MemoryView` 首次加载无 loading。

## 设计

### 1. API 错误归一（`front-end/src/api/response.js` + `client.js`）

- `ApiError { code, status, kind, cause? }`；`AuthError` 保持 `name`/`status`。
- `parseApiError(status, bodyText, fallback)`：取 `errMsg` → `error` → `message`；仅含中文的文案展示，否则用凭证 fallback 或 `statusMessage(status)` 中文兜底；非 JSON（HTML 502/空 body）不抛 `SyntaxError`。
- `statusMessage`：400 请求参数有误 / 401 登录已过期 / 403 没有权限 / 404 请求的内容不存在 / 408 请求超时 / 413 请求内容过大 / 429 操作太频繁 / 5xx 服务暂时不可用。
- `errorMessage(err, fallback)`：`ApiError`/`AuthError` 用其 message，其它异常一律 fallback，不泄漏 `Failed to fetch` / `SyntaxError`。
- `readJson(res)`：2xx 非 JSON 抛 `ApiError(kind='parse', '服务响应异常，请稍后重试', cause)`。
- `client.js::request`：
  - fetch AbortError 原样 rethrow，其它 fetch 异常 → `ApiError(0, '网络连接失败，请检查网络后重试', kind='network')`。
  - 401 按 `shouldMarkSessionExpired(path)`：受保护接口保持 `handleUnauthorized` + `AuthError`；登录/注册/改密 401 不登出，改密 401 文案「旧密码不正确」、登录 401「用户名或密码错误」。
  - 非 2xx 统一 `readErrorText` 读体（读体 AbortError 原样透传，其它读体失败 warn 后按空 body）→ `parseApiError` 抛 `ApiError`。
  - 所有 JSON API 统一 `request → readJson → unwrap`；`publicGet` 走 `skipAuthHandling`；`postBlob` 复用 request；`blob` 非 2xx 抛 ApiError。
- `stores/auth.js` 登录/注册保留状态码映射，其余走 `errorMessage`；`stores/conversations.js` 操作失败文案走 `errorMessage`。

### 2. SSE / 聊天错误（`utils/sse.js` + `composables/useChatSSE.js`）

- 新增 `isNetworkError(err)`：`kind === 'network' || name === 'TypeError'`（同时覆盖 request 归一网络错与 `reader.read()` 原生 TypeError）。
- 新增 `classifyStreamError(err)`：先 `isNetworkError` → 统一网络文案 + kind `network`；否则 `errorMessage(err, '服务暂时不可用，请重试')` + kind `server`。
- `useChatSSE` 删除 HTTP status 手写抛错；前置非 2xx 由 request 抛 ApiError；`resumeStream` 捕获 ApiError 404/501 → `'unsupported'` 老后端降级；挂起判断使用新 `isNetworkError`。流内 `event: error` 行为不变。

### 3. 后端 `document.go`

10 处 `c.JSON(status, gin.H{"error": ...})` 全部改 `view.JSONError` 中文安全文案（查询文档列表/标签/回收站失败、文档不存在、删除/恢复/清空失败、回收站里没有这篇文档），不透传 `err.Error()`；`GetDocument` 错误补日志。`rg 'gin.H\{"error"' server/internal/controller` 应为空。

### 4. `DataState` 组件

- `front-end/src/utils/dataState.js::resolveDataState({loading,error,empty})`：`empty` 必填且必须布尔（否则抛 TypeError）；`!empty → content`；`loading → loading`；`error → error`；否则 `empty`。
- `front-end/src/components/DataState.vue`：props `loading / error / empty（required, validator boolean，不做 Boolean 强转） / emptyText / retryText`；emit `retry`；slots `default / empty`；渲染 NSpin / 错误文案 + 重试按钮 / NEmpty / 内容。根元素带 `aria-busy`，错误块 `role="alert"`。
- 契约：`empty` 表示「当前没有可渲染内容」（列表 `!items.length`，详情 `!doc` / `!artifact` / `!detail` / `!loaded`）；有旧数据时刷新/加载更多失败只 toast（silent 刷新仅日志），不设 error、不盖内容；`error` 只用于无内容可展示的失败。

### 5. 页面接入

- 完整接入 `DataState`（A 组）：`DocumentsView`、`ArtifactsView`、`MemoryView`、`EventView`（列表 + 详情弹窗）、`AgentView`、`PromptView`、`BillsView`、`AdminUsersView`、`DocumentReadView`、`ArtifactDetailView`、`MessageDebugView`、`LLMIOAuditTab`、`SubAgentTab`。
  - `ArtifactDetailView.load` 起手清 `artifact`/frame，图片 materialize 成功后一起赋值。
  - `EventView` 保留 `detailItem`，详情失败不关闭弹窗，弹窗内 DataState 重试。
  - `SubAgentTab` 展开消息失败记 `msgError[conv_id]`，展开区显示错误 + 重试，不写空 fallback，仅成功且空才显示「暂无消息」。
- 保留现有布局仅统一文案：`SharedDocumentView`（错误卡片 + 重试，空数据兜底错误）、`SettingsView`（归档列表错误文案 + 重试；语音配置静默降级保留）、`AdminView`（error banner）、`CostCenterTab`（banner/toast），`AnnotationList` 由父组件传 `errorMessage`。
- 轻量收口：`ChatView`、`useVoiceChat`、`ImageCards`、`MessageBubble`、`ConversationSwitcher` 的 toast 错误文案走 `errorMessage`。
- 明确不覆盖：`ConversationSwitcher` 侧栏会话列表加载错误态、`CostCenterTab` 多区块整页错误态、聊天历史页面级错误块、`SettingsView` 语音配置静默降级。

## 测试与验证

- 自动化：`front-end` 新增 `api/response.test.js`、`api/client.test.js`、`utils/dataState.test.js`、扩展 `utils/sse.test.js`、`stores/auth.test.js` fake 补 `text()`；Go 扩展 `internal/controller/document_test.go` 错误体断言 + 500 格式用例。
- 组件：一次性 Vite 预览页四态 + 重试 + 深浅色/手机宽截图（不进提交）。
- 页面：按 `.opencode/plan/frontend-data-state/testing.md` 逐页循环「停后端→错误块→起后端→重试」、404、断网、旧密码错误、删除不存在不误报、刷新失败保留旧数据等冒烟。
- 门禁：`make ci-frontend`、`make ci`、`rg 'gin.H\{"error"' server/internal/controller` 为空、`check-agents-md.py`、`git diff --check`。

## 实现期发现

- `document.go` 实际 10 处裸 `{error}`（非 11）；`GetDocument` 原 404 分支未打日志，已补。
- `DocumentReadView.vue:156` 的 `!data?.id` 兜底保留为 `ApiError(404, '文档不存在或已删除')`；`AnnotationList` 路径为 `components/document/AnnotationList.vue`。
- `auth.test.js` 基线只有登录成功 / restore / logout，不含登录 401、注册 403/409/400 映射；新增映射断言在 `client.test.js`，并补 `afterEach clearSession` 停心跳。
- `ArtifactDetailView` 原来的单图失败注释写「api.blob 只对 401 抛错」已与实现相反（P3 评审项，仅注释，未改行为，留交付清单）。
- `useChatSSE` 后台挂起判断必须识别 `ApiError.kind === 'network'` 与原生 TypeError，已单测钉住。

## 风险 / 已知取舍

- 后端 187 条英文 `JSONError` 仍存在；展示层只采用中文 `errMsg`，英文走状态码中文兜底（不展示具体英文细节）。
- 组件模板无自动化 DOM 测试，仅临时预览 + 浏览器冒烟；页面接入漏传 `empty` 由运行时 `resolveDataState` 抛错 + 单测兜底。
- 筛选切换失败时沿用旧列表保留 + toast 的现状，不主动清空旧结果。

## AGENTS.md 影响

- 「前端（Vue）」：新增公共状态组件 `DataState.vue` + `resolveDataState`（empty 必填布尔），列表/详情加载失败显示错误块 + 重试，Empty 仅用于成功无数据；silent 刷新失败只日志。
- 「后端错误处理」：`document.go` 统一 `view.JSONError`，不再有裸 `{error}`；错误文案中文安全，不透传 `err.Error()`。
- `AGENTS.md` 本体未直接改，留 release 对账。
