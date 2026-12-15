# 浏览器三问题测试计划（cdp-control / user-tab / fingerprint）

> 日期：2026-12-15
> 状态：测试计划定稿（已 review，修订项见 §六）· 随实现按 Phase 0 → 1 → 2 → 3 执行
> 关联设计：
> - `docs/design/mac-apps/browser-cdp-control/design.md`（第一问题：进程内 CDP 控制通道）
> - `docs/design/mac-apps/browser-user-tab/design.md`（第二问题：用户 tab、ownerKind、授权、browser 组挂 web）
> - `docs/design/mac-apps/browser-fingerprint/design.md`（第三问题：UA-CH 原生化与指纹残差）
> 范围：客户端 Swift/ObjC++/CEF、服务端 Go、`scripts/` 探针与 fixture、uitestd UI 用例；不改产品语义。
> 证据口径：代码、fixture 脚本、探针脚本与断言入 git；探针 JSON 报告、UI 运行报告、人工验收记录只在本地/PR 说明中留档。

## 一、测试目标与验收不变量

实现完成后，以下每一条都必须有对应测试或人工验收证据：

- **INV-1 控制通道**：CEF strict-CSP 页面上全部 26 个浏览器工具走 CDP 可用；页面自身 `eval` 仍被 CSP 拦；主世界零注入。
- **INV-2 可信交互**：CEF 点击/输入/按键/滚轮产生可信事件与默认行为；中文输入正常；后台 parked 标签读写可用且不抢前台。
- **INV-3 旧通道清理**：`xh_eval` / `EvalWrapper` / CEF `evaluateJavaScript` / `evaluateJavaScriptRaw` 全部删除，`--cef-probe` 改走 CDP；WK compat 旧路径不回归。
- **INV-4 工具可见度与路由**：主循环 browser 只暴露 `list_tabs`，plan 模式仍不可见；`browser` worker 组含 `web.search/fetch`，`content` 不变，5 组不变，`web` 不重复；playbook 含新约束。
- **INV-5 用户标签授权**：用户标签写授权按 `(conversationId, tabId)` 缓存（`conversationId` 为父对话 ID）；首次写强制确认优先于 fullTrust；拒绝返回明确错误；读免费；关闭用户标签受保护；`ownerKind` 从 agent 视角正确。
- **INV-6 指纹原生性**：UA-CH 在首次加载（无 reload）即原生：主 frame / iframe / Worker 的 getter/method 为原生，Worker 的 brands/高熵完整；JS UA-CH 补丁已删；override 失败可见；既有四层伪装/窗口尺寸/编解码不回归。
- **INV-7 错误不静默**：所有错误路径返回明确错误或落日志，不静默变 `nil`、不挂起、不重复完成请求。
- **INV-8 既有门禁**：`swift test`、`make ci`、`make ci-frontend`、`cef-regression.sh` 全绿；Debug/Release 真机编译通过。

## 二、测试分层与责任

| 层级 | 跑法/时机 | 证明什么 | 证明不了什么 |
|---|---|---|---|
| L1 纯逻辑单测 | `swift test` / `make ci`，每次提交 | 键位表、CDP 参数与响应解析、坐标、isolated world/ref、调用状态机、工具编排、授权 key 与状态机、Go 可见度/工具组/prompt | 真实 CEF 行为、真实 DOM 默认行为、模型是否遵守提示词 |
| L2 CEF 探针回归 | 真实 CEF 测试实例，改 CEF/探针/升级内核必跑 | strict-CSP、isolated world、主世界零足迹、Input.* 可信、parked focus、UA-CH 原生形态与首屏时机、既有伪装/编解码 | 生产 UI 工具完整链路、真实站点风控 |
| L3 生产链路 UI 自动化 | uitestd 队列 + pytest + Playwright + fake_llm | 生产 `BrowserToolProvider.execute` 行为、真实 DOM 效果、错误路径、测试桥不绕过授权、SSE/`client_tool_call` 协议 | 真实模型路由遵守、真实站点验证码 |
| L4 门禁与人工验收 | 真机 ⌘B、`cef-regression.sh`、真机站点与日志 | ObjC++/CEF/入口编译、模型行为、登录/下载/弹窗/视频、真实站点验证码表现 | 不能自动化保证零验证码 |

原则：

1. **探针必须走生产路径与生产 CDP 原语**，不能探针另写一套实现；指纹 override 必须由正常 browser 创建路径触发，探针只收集/断言。
2. **纯逻辑单测断言协议契约与结果**：精确错误类别、调用序列、落库/返回结果；禁止“调用一下不报错”和只验 200。
3. **不可自动验证的明确标注**：模型遵守提示词、真实站点风控、确认条完整 UX 等走人工验收，不假装自动覆盖。

## 三、测试基座（Phase 0：先于功能实现落地）

### 3.1 SwiftPM targets

- `BrowserControlCore` + `Tests/BrowserControlCoreTests/`：放不依赖 CEF/AppKit/SwiftUI 的纯逻辑源文件（与 `BrowserEngineCore` 同款，`Package.swift` 指向 `xHelper/Shared` 共享源文件），生产 app 仍编同一份源码。
- `BrowserUserTabGrantCore` + `Tests/BrowserUserTabGrantCoreTests/`：授权 key 构造与授权状态机。
- 可测接缝先留好：CDP transport 以协议/闭包注入、clock 可注入、随机延迟/坐标偏移的 RNG 可注入、`BrowserPage` 能力可 mock、授权 key 为纯函数。

### 3.2 Debug 测试桥 `browser_tool`（`XHTestBridge.swift`）

- 仅 `#if DEBUG` + 测试实例（`--test-bridge` + `XHAN_UITEST_SLUG`）可用，绑定 127.0.0.1。
- 接收 `tool`、`arguments`、测试 `owner`（及测试范围 `conversationId`），直接调生产 `BrowserToolProvider.execute(...)`；返回 `serverResult` / `serverError` / `clientAction` 等结构化结果供 pytest 断言。
- 不经过 LLM；**不绕过执行层授权**（用户标签无授权写操作必须返回生产错误文案，不能由桥直接放行）。确认条本身与授权记账接线点由真机人工与授权纯逻辑单测覆盖。
- 日志仍走现有 `logs` 命令读取，供断言无 CSP/EvalError/override 失败等。

### 3.3 本地 fixture 服务（入 git）

建议 `client/xHelper/scripts/browser-fixtures.py`（UI 用例与探针共用或共享同一批 HTML 模板），至少提供：

- `/csp`：严格 CSP 页（`default-src 'self'; script-src 'self' 'nonce-...' 'strict-dynamic' 'wasm-unsafe-eval'`），页面内自带 `eval` 对照探针、DOM 操作目标；
- `/form`：表单页：文本输入（含已有值覆盖）、受控组件风格（input/change 事件）、checkbox（含隐藏 input + 关联 label）、原生 select、提交按钮、事件可信记录（`isTrusted`/`userActivation`）；
- `/iframe`：跨端口/同源 iframe 嵌套与坐标定位目标；
- `/media` 或现有 fixture：媒体列表、滚动区、动态加载内容；
- `/fingerprint`：跨端口 iframe、Blob Worker、ServiceWorker、请求头回显；
- 可配置响应头（CSP、缓存）与端口；探针脚本与 UI 用例使用独立端口避免冲突。

### 3.4 探针脚本（入 git）

- `scripts/browser-cdp-probe.sh`（名称实现时可调）：起 fixture 服务 → 用测试实例构建/启动 `--cef-devtools-probe=<url>` → 轮询报告 → Python 断言 JSON → 失败退出码非 0；超时/报错明确失败。
- `scripts/cef-regression.sh`：保留并扩展主 frame/Worker UA-CH 原生形态、Worker 一致性等断言；继续使用现有 probe。
- 指纹首屏断言：通过 `--cef-fingerprint-probe=<url>`（或并入 `cef-regression.sh`）执行同一套脚本化断言，覆盖首次加载无 reload 的原生形态与 override 状态。
- 每次运行使用唯一报告路径并清理旧文件，避免读到上一次报告；脚本跑完清理测试实例/子进程。

### 3.5 确定性与隔离规则

- 测试中不写死 `sleep` 等条件：用轮询 + 超时；随机间隔 40–200ms 与点击偏移 0.4 通过注入 RNG/测试配置缩短或固定，单测断言边界而非固定随机值。
- UI 测试使用测试实例数据根与独立端口；探针用独立 CEF profile（如现有 `$TMPDIR/xh-cef-probe` 模式），不影响用户正在运行的 App。
- 探针/UI 测试结束清理进程与临时 fixture；同一机器上设备队列规则照常生效。

## 四、分层测试详表

### 4.1 L1 纯逻辑单测（每次提交）

#### 4.1.1 cdp-control：`BrowserControlCoreTests`

| ID | 区域 | 用例与断言要点 |
|---|---|---|
| CORE-KBD-1 | 键位表 | 字母大小写、数字、Shift 符号、方向键、Enter/Tab/Escape/Backspace/Delete；修饰键位掩码（Meta+A、Shift+Enter 等）；未知键报错；中文/emoji 走 `Input.insertText` 分支 |
| CORE-KBD-2 | 键位不变量 | 每个单字符 US 键都有 code/virtualKeyCode/text；修饰键两侧对称；组合键事件序列为 rawKeyDown→char（如有）→keyUp |
| CORE-CDP-1 | 参数构造 | `Input.dispatchMouseEvent`（moved→pressed→released、button、clickCount、buttons 位掩码、坐标）；`Input.dispatchKeyEvent`；`Input.insertText`；mouseWheel；`Runtime.evaluate`（expression/returnByValue/awaitPromise/contextId） |
| CORE-CDP-2 | 响应解析 | `result.value` 各类型；`unserializableValue`（NaN/Infinity/-Infinity/-0/undefined）；`exceptionDetails` 带 description/行号抛错；顶层 CDP error 抛错；畸形响应抛错；**绝不变 nil** |
| CORE-COORD-1 | 坐标 | 矩形中心；iframe 偏移累加；zoomScale 换算；滚动裁剪；零尺寸/屏幕外元素明确报错；注入 RNG 下偏移在边界内 |
| CORE-WORLD-1 | isolated world / ref | frameId→contextId 缓存命中；导航后失效并只重建一次；context destroyed 重试；过期 ref 报错并提示重新 snapshot；元素销毁报错；snapshot ref 稳定映射；fake clock 驱动缓存失效 |
| CORE-CDP-3 | 调用状态机 | 请求 id 唯一；并发乱序回包各自路由；未知 id 不崩；超时只完成一次；超时后迟到回包不双完成；关页让全部 pending 失败一次；关页后新调用立即报错；事件帧不干扰请求路由 |
| CORE-ORCH-1 | 工具编排 | mock transport 断言 `click`/`click_text`、`fill`、`type`、`press`、`select`、`check`/`uncheck`、`scroll` 的调用序列与失败分支（元素不存在、ref 无效、`_blank` 预检、敏感字段禁 selector、隐藏 checkbox 用 label 坐标）；断言精确错误类别与顺序 |
| CORE-ALL-1 | 26 工具防漏 | 枚举客户端全部 26 个 browser 函数，逐个确认注册表/处理链有对应入口且不走旧 `xh_eval` 路径；CEF 路径源码不再依赖 `__xhanA11y` / `data-xh-*` |
| CORE-ERR-1 | 错误语义 | 每个抛错分支同时断言错误类型/关键文案与资源清理（pending 表清空、重试次数不被污染） |

#### 4.1.2 user-tab：Go 单测 + `BrowserUserTabGrantCoreTests`

| ID | 位置 | 用例与断言要点 |
|---|---|---|
| GO-MAIN-1 | `server/internal/agent` 测试 | `mainLoopClientWhitelist["browser"] == ["agent_browser_list_tabs"]`；`mainLoopClientTools` 对 26 函数客户端集只返回 `list_tabs` 一个 function 定义；`mainLoopAllowsClientTool("browser","agent_browser_list_tabs")==true`，`click`/`fill`/`open` 等为 false |
| GO-MAIN-2 | 同上 | plan 模式仍拦 `list_tabs`（复用/扩展现有 plan-mode client tool 测试）；主循环其它客户端工具白名单不回归 |
| GO-WORKER-1 | `worker_test.go` / 新 `browser_group_test.go` | `buildWorkerToolset(["browser"], client, registry)`：服务端 defs 含 `web`（search/fetch）、客户端 defs 含 `browser`（26 函数）+ `ui`（ask_user）；`browser` 组仍 `requiresClient=true` |
| GO-WORKER-2 | 同上 | `["content"]` 仍含 `web`；`["content","browser"]` 同开时 `web` 定义只出现一份且服务端工具去重正确；`buildWorkerToolset` 组枚举仍为 5 组、顺序与校验不变；`task.go` 校验仍只认 5 组 |
| GO-PROMPT-1 | `worker_test.go` | `buildWorkerSystemPrompt(["browser"])` 含新 playbook 关键约束：`web.search`、用户明确要求/brief 提供 tabId 才用用户标签、不关闭用户标签、读免费写首次确认；`content` prompt 不回归 |
| SWIFT-GRANT-1 | `BrowserUserTabGrantCoreTests` | 同对话同 tab 命中；同对话不同 tab 不命中；不同对话同 tab 不命中；**同一父对话下两个不同 subagent owner 共用授权**；缺 `conversationId` 退回 `fallbackOwner#tabId`；都缺返回 nil 不授权 |
| SWIFT-GRANT-2 | 同上 | 旧 `subagent:xxx` owner key 不命中新 key；授权状态机按 (conversationId, tabId) 记录/查询/清理；跨对话/跨 tab/重启（空状态重建）均为未授权 |
| SWIFT-CONFIRM-1 | 现有 `ToolConfirmPolicyTests` + 新增 | 用户标签写首次 `mandatory=true` 时即使 `fullTrust=true` 仍需确认；非用户标签/已授权不放宽为无条件 mandatory；拒绝路径返回明确拒绝结果（如决策层有纯函数则补单测） |

#### 4.1.3 fingerprint

| ID | 区域 | 用例与断言要点 |
|---|---|---|
| FP-CORE-1 | 参数事实源 | 探针期望值由 `xhdisguise` 现有函数（UA、AcceptLanguage、BrandList、ChromeVersion、PlatformVersion）生成，Swift/ObjC++ 不另写第二套品牌/版本算法；期望值与 `cef-regression.sh` 的 GREASE 计算一致 |
| FP-CORE-2 | 错误解析 | CDP override 返回 error / 空回包时不得当成功（若含 Swift 侧解析/调度纯逻辑，补单测；ObjC++ 薄层由探针与人工日志覆盖，见残余风险） |

### 4.2 L2 CEF 探针回归（真实 CEF，硬门）

运行方式：构建 Debug 测试实例（`client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh <slug>`）→ 起 fixture → 执行探针脚本 → Python 断言报告。**探针走生产 CDP 原语与生产创建路径。**

| ID | 探针/断言 | 通过标准 |
|---|---|---|
| CDP-P1 | strict-CSP 读取 | 生产 CDP `Runtime.evaluate` 成功读取 fixture；页面自身 `(0,eval)` 仍被 CSP 拦（对照）；无 `unsafe-eval`/EvalError |
| CDP-P2 | isolated world + 主世界零足迹 | `Page.createIsolatedWorld` 可创建并执行抽取脚本；主世界无 `window.__xhanA11y`、无 `data-xh-*`、`EventTarget.prototype.addEventListener` 为原生 `[native code]`；页面看不到 agent 注入属性 |
| CDP-P3 | Input.* 可信语义 | 点击 `isTrusted=true`、`userActivation` 符合预期、触发默认行为；中文 `insertText` 写入成功；按键事件可信；滚轮使页面滚动 |
| CDP-P4 | parked 后台标签 | 后台标签调用 `Emulation.setFocusEmulationEnabled` 后 `document.hasFocus()==true`；读写/输入可用；不切活动 tab、不抢前台 |
| CDP-P5 | CDP 原语健壮性 | 真实 CEF 下并发两个调用各自正确回包；未知/超时/关页期间调用返回明确错误（与 CORE-CDP-3 互相印证） |
| CDP-P6 | 旧通道清理 | `--cef-probe` 改走 CDP 仍全过；源码无 `xh_eval`/`EvalWrapper`/`evaluateJavaScriptRaw` 残留；`evalRaw*` 对照项已删 |
| FP-P1 | 首次加载 UA-CH 原生 | 首屏**不 reload**：主 frame/iframe/Worker 的 UA-CH getter/method `getNative/valueNative=true`；Worker `brands` 为期望 GREASE+Chromium+Google Chrome 序列、`fullVersionList`/`platformVersion` 完整；与 `cef-regression.sh` 期望一致 |
| FP-P2 | 覆盖状态可见 | 探针报告记录 UA override 应用结果（成功/错误）；脚本断言无错误且报告无 `UA-CH override 失败`；首屏值不对直接失败，不靠 reload 补救 |
| REG-P1 | 既有伪装回归 | `cef-regression.sh` 既有 UA/语言/Intl/UA-CH 值/GREASE/platformVersion/window.chrome/窗口尺寸/媒体编解码全 PASS；新增主 frame UA-CH 原生 descriptor/toString 断言与 Worker UA-CH 断言 |
| REG-P2 | 残差固定记录 | ServiceWorker 仍 Chromium-only 且 SW fetch 无 Sec-Ch-Ua 作为已知残差记录（不误判成本期失败）；iframe outer/窗口 getter 非原生记录在报告里 |
| REG-P3 | 正常导航不退化 | 若 fingerprint 采用 about:blank→override→LoadURL：打开 URL 首次加载成功、无多余历史项/双导航、load 完成回调正常、后台标签行为不变（不采用该方案则记为不适用） |
| REG-P4 | 探针脚本可重复 | 连续运行两次均通过；无残留进程/端口占用；报告文件每次唯一且正确清理 |

### 4.3 L3 生产链路 UI 自动化（uitestd + pytest）

新增 `tests/xhan_helper/test_browser_agent_tools.py`（非侵入，进 `--fast`/`--regress`），复用现有 Debug 桥、`web` fixture 与 Playwright。

| ID | 用例 | 断言要点 |
|---|---|---|
| U-CD1 | strict-CSP 全流程 | `open → snapshot → read → get_text → click/click_text` 成功；页面 DOM 真实变化；日志无 CSP/EvalError/unsafe-eval |
| U-CD2 | 表单语义 | `fill`（覆盖已有值）、`type` 中文/emoji、`press Enter`、`select`、`check`/`uncheck`：页面事件 `isTrusted=true`、`userActivation` 正确、受控组件收到 `input`、表单默认提交触发、select 值/checkbox 状态正确 |
| U-CD3 | 主世界零足迹 | 操作前后断言 `__xhanA11y` 不存在、无 `data-xh-*`、`addEventListener` 为 `[native code]`；isolated world 变量主世界不可见 |
| U-CD4 | 后台/parked 标签 | `background:true` 标签整套读/点/输入可用、`hasFocus=true`、不抢前台、当前活动 tab 不变 |
| U-CD5 | 错误路径 | 无效 ref、已关闭 tab、调用中导航、过期 ref：返回明确错误（断言错误语义），不崩、不挂起，下次调用自动重建 isolated world |
| U-CD6 | 其余工具冒烟 | `click_text`、`wait_for_load`、`wait_for_selector`、`go_back`/`go_forward`、`scroll`、`get_media_sources`、`switch_tab`、`close_tab` 在 fixture 上真实调用并断言结果；`download` 等确认类只验确认/风险决策，不绕确认实际写盘 |
| U-CD7 | WK compat 不回归 | 本地文件 / PDF 走 compat 引擎：旧 JS 路径工具可用，CDP 能力分支返回 unsupported 不崩溃；既有 `test_browser_bridge.py` 相关用例保持通过 |
| U-CD8 | 授权不绕过 | 测试 owner 对用户标签写操作无授权时返回明确拒绝、不能关用户标签；自己的 agent 标签无需授权；读用户标签免费；`list_tabs` 的 `ownerKind` 为 user/mine/other，`activeTabId` 仍为用户激活页 |
| U-UT1 | fake_llm 授权/协议旅程 | 脚本化主循环 `list_tabs` → `task(tools=["browser"], brief 带 tabId)` → worker 读用户标签 → 首次写触发确认/授权记账 → 同对话第二次 task 不再确认 → 换对话重新确认；走完整 SSE/`client_tool_call` 协议（自动化能覆盖到的确认记账点以测试实例实际能力为准，完整确认条 UX 归人工） |
| U-UT2 | fake_llm 浏览器主旅程 | `open → snapshot → click` 完整聊天链路：SSE 事件、`client_tool_call` 下发/结果回传、页面 DOM 变化；不经过 LLM 直接调用 |
| U-FP1 | 指纹首屏 + 导航回归 | 正常测试实例打开 fingerprint fixture：主 frame/Worker UA-CH 首屏原生正确；无 override 失败日志；若采用 about:blank 方案，无多余历史/双导航且加载完成正常 |

### 4.4 L4 既有门禁（按改动范围执行）

- 每次改动/提交前：
  - `cd client/xHelper && swift test`（新增纯逻辑单测 + 既有 target 全绿）；
  - `make ci`（Go build/vet/覆盖率 ≥ COVER_MIN，新 Go 逻辑必有测试）；
  - `make ci-frontend`（前端不改也按 pre-push 门跑全量）；
  - 带真实工程设置的 `swiftc -typecheck`（仅本地自检；复现不了 `import Combine` 与 `@main` 入口盲区，不能替代真机编译）；
  - `gitleaks git --pre-commit`。
- 涉及 CEF/探针：跑 `scripts/browser-cdp-probe.sh`（或并入的脚本）+ `scripts/cef-regression.sh`，全绿才算过；**每次升级 CEF 必跑**。
- 删除旧通道与条件编译探针后：Debug 与 Release 都真机 ⌘B 编译一次（防 `#if DEBUG` 内外引用不一致）；ObjC++/CEF/入口只能真机编译验证。
- UI 套件：离场走设备队列 `$UITESTD submit --worktree . --new --wait --json`；改既有用例用 `--only <nodeid>`；收尾按门禁跑 `--fast`/`--ship`/`--regress`。在场不跑，交付手工清单并标「UI 未验（你在场）」。

### 4.5 L4 真机人工验收（需真机编译/体验，逐条勾）

**cdp-control**

- [ ] strict-CSP 真实站点（Bing / DuckDuckGo / 京东搜索 / 知乎）`open → snapshot → read → click` 成功，无 CSP 报错。
- [ ] 表单页：`fill` / `type` / `select` / `check` / `press` 默认提交行为正常，中文输入正常。
- [ ] 后台 agent 标签完成整套读/点/输入，不抢用户前台；用户已有 tab 读免费、首次写确认流程不变。
- [ ] 验证码/登录墙 `wallReason` 手递手与通知不变。
- [ ] 缩放、iframe、视频 codec（H.264/AAC）、下载/弹窗/重定向无回归；`cef-regression.sh` 全绿。

**user-tab**

- [ ] 默认浏览器调研（用户没提自己的 tab）仍只使用 agent 工作区后台标签，不抢前台、不碰用户标签。
- [ ] 用户打开已登录页后说「用我打开的 XX 页……」：日志可见主循环先 `list_tabs` 拿到 `ownerKind=user` 的 tabId → 派 `task(tools=["browser"])`，`known_context` 带 tabId → worker 直接 `snapshot/read(tabId)` 成功不新开页；首次 `click/fill` 弹确认条（含本对话说明）；允许后同一对话再派新 task 操作同一标签不再弹；换新对话或操作另一用户标签重新弹；重启 App 后重新弹。
- [ ] 完全信任下用户标签首次写仍弹确认（mandatory）；拒绝后工具返回明确错误；未授权不能改/关用户标签；读用户标签免费；`ownerKind` user/mine/other 正确。
- [ ] browser worker 搜索先 `web.search`（必要时 `web.fetch`），不默认打开 Bing/DDG 搜索结果页；需要 JS/交互才 `browser.open`；验证码/登录墙 `ui.ask_user` 手递手不变。
- [ ] 主循环工具定义只多 `list_tabs` 一个函数；plan 模式仍看不到 browser；`web_tools` 关闭/额度耗尽时的降级行为观察并记录（方案未定义预期行为，见 §6.2）。

**fingerprint**

- [ ] 测试实例打开 `--cef-probe` 与 `--cef-fingerprint-probe`：首次加载（不 reload）主 frame/Worker UA-CH 正确且原生形态通过；日志无 `UA-CH override 失败`。
- [ ] `cef-regression.sh` 全绿（含新增原生 descriptor/toString 与 Worker UA-CH 断言）；ServiceWorker/iframe/窗口几何残差记录在 `docs/bugs/080-cef-fingerprint-residuals.md`。
- [ ] 真机站点（三个问题都落地后复测）：谷歌登录假邮箱能进到密码步骤；百度三站（首页/地图/百科）无验证码或明显减少；抖音不因指纹出验证码；Bing/DDG/京东搜索/知乎可读可点；结果记录，不承诺零验证码。
- [ ] 视频 codec/媒体检测、登录/重定向/弹窗/下载无回归。

## 五、分阶段执行计划与完成标准

| 阶段 | 先落测试资产 | 退出标准 |
|---|---|---|
| Phase 0 基座 | SwiftPM target 骨架、fixture 服务、探针脚本框架、Debug `browser_tool` 桥 | `swift test` 能跑基础测试；fixture 可起；探针脚本能拉起测试实例并读报告；桥只读/测试 owner 可调且不绕授权 |
| Phase 1 cdp-control | `BrowserControlCoreTests`、`browser-cdp-probe.sh` 与 fixture、`test_browser_agent_tools.py`、fake_llm 浏览器旅程 | CORE-* 单测全绿；CDP-P1~P6 与 REG-P1~P4 PASS；U-CD1~U-CD7 通过；`make ci`/`ci-frontend`/`swift test` 绿；真机人工 cdp 项完成 |
| Phase 2 user-tab | Go 单测（main loop/worker/prompt）、`BrowserUserTabGrantCoreTests`、U-CD8/U-UT1 | GO-*、SWIFT-* 全绿；U-CD8/U-UT1 通过；真机人工 user-tab 项完成（含真实模型日志验收） |
| Phase 3 fingerprint | 探针/`cef-regression.sh` 断言、FP-CORE/FP-P/REG 断言、文档更新 | FP-*、REG-* 全绿；U-FP1 通过；真机人工 fingerprint 项完成；`docs/bugs/080` 与 `browser-chromium-migration.md` 已更新 |
| 收尾 | 全部回归 + 真机验收记录 | INV-1~INV-8 全部有证据；未验项明写原因；无静默吞错误；三份设计文档「后续变更」已同步 |

## 六、Review 修订记录与残余风险

### 6.1 Review 后并入计划的修订

| 发现 | 已并入本计划的处理 |
|---|---|
| 探针硬门不在常规 CI 里，易漂移；fixture 若留临时目录不可重复 | 规定 fixture/探针脚本/断言入 git；改 CEF/升级内核必跑；探针脚本可重复运行（REG-P4）；结果记入验收记录 |
| 探针可能只证明探针自身路径 | 规定探针走生产 CDP 原语/生产创建路径；指纹 override 由正常 browser 创建触发；工具链路由 UI 自动化补证；code review 把“探针专用捷径”列为阻塞项 |
| 26 工具枚举只防漏注册，不证语义 | 枚举测试留单测；UI 补其余工具冒烟（U-CD6）；高风险交互（原生 select、隐藏 checkbox label、iframe、zoom、`_blank`）列真机人工验收 |
| LLM 是否遵守提示词无法自动化 | fake_llm 只验协议；真实模型路由/`list_tabs`/`known_context`/`web.search` 用日志人工验收；不达标按方案加服务端硬约束，不加假测试 |
| fingerprint override 失败分支缺自动覆盖 | 探针报告记录覆盖结果并断言无错误；成功路径首屏值不对直接红；错误分支仍部分依赖日志/人工（见 6.2） |
| about:blank→override→LoadURL 可能污染历史/触发重复 load | 若有该方案，加 REG-P3 与 U-FP1 守导航/历史/回调 |
| 授权接线点（`ChatViewModel+ClientTools` 确认条/记账）自动化缺口 | 纯 key/状态机单测覆盖父对话共享/回退；U-UT1 覆盖协议与执行层拒绝；确认条 UX、跨对话/重启重弹、fullTrust 仍弹归人工；建议实现时把授权决策尽量抽纯函数 |
| WK compat 保留路径可能变死代码 | 纳入 U-CD7 与既有 `test_browser_bridge.py`（PDF/本地文件/compat 引擎） |
| 随机延迟/偏移与探针超时导致测试慢或 flaky | RNG/clock 注入，单测断言边界；UI 用条件轮询 + 超时；探针唯一报告路径与进程清理 |
| `web_tools` 关闭/额度耗尽的降级路径方案未覆盖 | 不假装覆盖：在人工验收记录观察并记录；行为预期未定前不写成自动断言 |
| 测试过度锁实现细节 | 单测钉协议契约（方法/关键参数/顺序/错误语义/返回值），不钉脚本源文本与随机具体值 |

### 6.2 残余风险与未覆盖项（实现与验收时必须明写）

1. **探针需真实 CEF 实例**：不能由常规 `make ci` 自动触发，靠流程纪律与版本回归戳/验收记录执行；若未跑新探针脚本，CEF 升级仍可能绿而漏测。
2. **真实模型遵守提示词**不能自动化保证；依赖真机日志验收，不达标时需追加服务端硬约束。
3. **真实站点风控/验证码**只能真机抽样复测，受 IP、频率、行为模型与已知残差影响，不承诺零验证码。
4. **fingerprint 失败分支**若无法通过公开探针路径注入失败，只能靠“覆盖结果字段 + 首屏值断言 + 日志”间接守，失败注入自动化覆盖不足。
5. **确认条完整 UX 与跨重启授权**由人工验收覆盖；若 `ChatViewModel` 授权接线出现回归，单测可能只保住纯逻辑核心。
6. **`web_tools` 关闭或额度耗尽**时浏览器 worker 的降级行为方案未定义预期，当前无自动断言。
7. **ServiceWorker UA-CH、iframe outer 尺寸、窗口几何 JS getter 的 `toString` 可检测性**是第三问题已记录的已知残差，测试中固定为记录项，不作为本期失败条件。
8. **WK compat 旧 JS 路径**仅靠既有用例与 U-CD7 回归，后续下线 WK 引擎时需同步删旧路径与测试。
