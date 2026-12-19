# 浏览器 Agent 控制通道升级：CEF 进程内 CDP 方案

> 日期：2026-12-15
> 分支：`feat/browser-cdp-control`
> 状态：方案定稿（§六 3 个待拍决定已全部拍板）· 探针已通过（CEF 156）· 待实现
> 范围：macOS 客户端浏览器控制层（`xHelperMac/CEF/{CefBridge, CefDisguise}`、`Shared/Services/BrowserPage.swift`、`Shared/Tools/BrowserToolProvider.swift`、debug 探针 `CefSmokeWindow.swift`）
> 关联：`docs/design/mac-apps/browser-chromium-migration.md`、`browser-agent-workspace.md`、`browser-main-session.md`、`browser-agent-hardening/design.md`、`browser-user-tab/design.md`、`browser-fingerprint/design.md`
> 估算（开工）：10 面 / 2 缝（1 条靠探针搬回面内）/ 2 次真机往返 / 3 个待拍决定 · ~8–14h
> 估算（定稿）：11 面 / 1 缝（真实站点的风控表现需真机验收）/ 1 次真机往返 / 3 个待拍决定 · ~6–10h

## 一、要解决什么

Agent 控制 macOS 内嵌浏览器（CEF）目前有三处硬伤：

1. **读/取不到 strict CSP 页**：所有 agent JS 都走 `xh_eval` → `CefDisguise.h::EvalWrapper`，它在里面又套了一层 `(0,eval)`。CEF 的 `CefV8Context::Eval` 本身能绕页面 CSP，但页面级 `eval` 受 `script-src` 限制（Bing / DuckDuckGo / 京东 / 知乎等都没有 `'unsafe-eval'`），报 `Evaluating a string as JavaScript violates ...`，snapshot/read/click 直接失效。
2. **交互不是可信事件**：点击/输入用 `dispatchEvent(new MouseEvent/KeyboardEvent)` 实现，`isTrusted=false`、没有 user gesture、不触发浏览器默认行为（表单提交/弹窗/焦点），也是页面最容易识别自动化的一层特征。
3. **主世界注入留下指纹**：`window.__xhanA11y`、改写 `EventTarget.prototype.addEventListener`、`data-xh-down` / `data-xh-type` 标记都会暴露给页面并影响 SPA 自身事件处理。

本轮只解决**控制通道**（第一问题），把读、取、交互的统一底座换成 **CEF 进程内 DevTools 协议（CDP）**。用户 tab 的使用机制（第二问题）、搜索入口路由（`web.search` 与 browser worker）、更细的指纹伪装不在本文范围。

## 二、探针定论（CEF 156 实测）

已用 `--cef-devtools-probe=<url>` 在 Debug 测试实例（`build_instance.sh cefprobe`）上跑过，页面为本地 HTTP strict-CSP 页：`default-src 'self'; script-src 'self' 'nonce-abc123' 'strict-dynamic' 'wasm-unsafe-eval'`。

| 探针项 | 实测结果 |
|---|---|
| 页面 nonce 脚本内 `eval('1+1')`（对照） | ❌ 被 CSP 拦：`ERR:EvalError:Evaluating a string as JavaScript...` |
| 现有 `EvalWrapper`（`xh_eval`） | ❌ 同样被 CSP 拦 |
| 直接 `CefV8Context::Eval`（脚本不再套 `(0,eval)`，`evalRawSimple`） | ✅ 返回 `2` |
| 直接 `CefV8Context::Eval` 的脚本里再 `(0,eval)`（`evalRawNestedEval`） | ❌ 被 CSP 拦 |
| CDP `Runtime.evaluate("1+1")` | ✅ `2` |
| CDP `Runtime.evaluate` 包一层 `(0,eval)` | ✅ `{"ok":true,"json":"2"}` |
| CDP `DOM.getDocument` / `DOMSnapshot.captureSnapshot` / `Accessibility.getFullAXTree` | ✅ 全部可用 |
| CDP `Page.getFrameTree` + `Page.createIsolatedWorld` + isolated world 读 DOM / eval | ✅ `executionContextId=2`；读 DOM `"click me"`；eval `2` |
| CDP `Input.dispatchMouseEvent` 点击 | ✅ `mousedown/mouseup/click` 全部 `isTrusted=true`，click 回调执行、`clicked=1`，`navigator.userActivation.active/hasBeenActive=true` |
| CDP `Input.insertText("hello中文")` | ✅ 输入框值 `hello中文` |
| 全程不调用 `*.enable`（无 `Runtime.enable` / `Console.enable` / `Log.enable`） | ✅ 上述方法全部直接可用 |
| 可见页 `visibilityState / hasFocus` | `visible / hidden=false / focus=true` |
| parking window 里的后台标签（真实 agent 标签同款承载） | `visibilityState=visible`、`hidden=false`、`focus=false`；CDP Runtime/DOM/Input 全部同样可用（点击 `isTrusted=true`、`clicked=1`） |
| 后台标签调用 `Emulation.setFocusEmulationEnabled({enabled:true})` 后 | ✅ `hasFocus()` 变 `true`（`visibilityState` 仍 `visible`） |

**定论**：

- CSP 根因是 `EvalWrapper` 里那层 `(0,eval)`，不是 CEF 的 `CefV8Context::Eval`；CDP 通道是更完整的解法（读 + 输入 + 隔离 world 一把抓）。
- CEF 156 进程内 CDP（`CefBrowserHost::ExecuteDevToolsMethod` + `CefDevToolsMessageObserver`）**不需要开端口、不需要打开 DevTools 前端、不需要 enable 任何 domain**；所有需要的方法都已实测可用。
- 后台 agent 标签不是 `visibilityState=hidden` 问题，只有 `hasFocus=false`；`Emulation.setFocusEmulationEnabled` 可补齐，不需要改标签承载架构。
- 输入走 `Input.*` 在后台标签也能拿到 `isTrusted=true` + user gesture，可彻底替换 `dispatchEvent` 合成事件。

## 三、方案

### 3.1 分层

```
BrowserToolProvider（26 个 agent 浏览器工具）
        │  读/抽取 JS、DOM、坐标
        ▼
BrowserPage 协议（CEF 走 CDP；WK compat 保留旧 JS 路径）
        │  CefPage
        ▼
XHCefBrowserView（CefBridge.mm）
  devToolsCallMethod:paramsJSON:completion:
        │  CefBrowserHost::ExecuteDevToolsMethod
        │  CefDevToolsMessageObserver（按 message id 路由，5s 超时 / 关页失败）
        ▼
CEF 156（无端口、无 DevTools 窗口、无 *.enable）
```

- 不引入外部框架或 Swift CDP 包（现有框架都控外部 Chrome，且我们不需要 WebSocket）；只保留一层薄 CDP 调用原语。
- 协议字段/键位表抄 Puppeteer（Apache-2.0）的输入序列与 `USKeyboardLayout`；「不开 `Runtime.enable`、读走 isolated world」照 Playwright/Patchright 的做法。

### 3.2 CefBridge：进程内 CDP 调用

`CefBridge.h/.mm` 新增（探针里已落地原型的生产化）：

```objc
- (void)devToolsCallMethod:(NSString *)method
                paramsJSON:(NSString *)paramsJSON
                completion:(void (^)(NSString * _Nullable resultJSON,
                                     NSString * _Nullable error))completion;
```

- 每个 `XHCefBrowserView` 第一次调用时注册一个 `CefDevToolsMessageObserver`（`AddDevToolsMessageObserver`），按自增 `message_id` 路由回包；超时 5s（可配置）或 `cefBrowserDidClose` / `dealloc` 时失败所有在途请求；`ExecuteDevToolsMethod` 返回 0 直接报错。
- **不调用任何 `*.enable`**（尤其 `Runtime.enable` / `Console.enable` / `Log.enable`），不启用 `remote_debugging_port`；所有调用都在浏览器进程内完成。
- 结果解析：成功时 `resultJSON` 是 CDP result 字典的 JSON 文本；失败时 `error` 是 CDP error JSON 文本，由 Swift 层转成 `LocalToolResult` 错误原因（不静默吞）。

### 3.3 BrowserPage / CefPage：求值

- `BrowserPage` 增加一个 CDP 通道能力（CEF 实现；WK 返回 `.unsupported`）：
  - `cdpCall(method:params:) async throws -> [String: Any]`
- `CefPage.evaluateJS` 从 `evaluateJavaScript`（旧 `xh_eval`）切换到 `Runtime.evaluate`：
  - `{ expression, returnByValue: true, awaitPromise: true }`
  - 解析 `result.value`；`result.unserializableValue`（NaN/Infinity/-0）按需转换；`exceptionDetails` 抛出可读错误（带 description/行号）；不把 CDP error 吞成 `nil`。
- `WKPage.evaluateJS` 保持 `WKWebView.evaluateJavaScript`（compat 页仅在非 http / PDF / CEF 起不来时出现）。
- 旧 `xh_eval` 通道：**整个删除**（已拍板）——渲染进程 `xh_eval`/`xh_eval_raw` 消息处理与 `EvalWrapper`、浏览器侧 `evaluateJavaScript`/`evaluateJavaScriptRaw` 一并清掉；生产代码里它除探针外已无调用者。`--cef-probe` 回归探针改走 CDP `Runtime.evaluate`。`CefDisguise.h` 的 document-start 伪装注入继续用同步 `CefV8Context::Eval`（不经过 `EvalWrapper`，不受影响）；WK compat 的 `WKPage.evaluateJS` 是 WKWebView 自己的 `evaluateJavaScript`，不受影响。

### 3.4 读 / 抽取：isolated world，主世界零写入

- 每个 frame 首次需要时调用 `Page.createIsolatedWorld({frameId, worldName: "xhan-agent", grantUniveralAccess: true})` 拿 `executionContextId`，缓存到 frame 导航结束。
- **现有提取脚本原样复用，但全部搬到 isolated world 执行**（`Runtime.evaluate({contextId, ...})`）：
  - `read`（article/outline/filter/below/full）、`get_text`、`get_value`、`snapshot`、`contentHash`、`mediaSources`、`wallProbe` 等；
  - `Readability.js` 一次性 `Runtime.evaluate` 注入 isolated world（不注入主世界）；
  - page DOM 是共享的，isolated world 能读/改 DOM 并与主世界隔离 JS 全局；页面看不到 `window.__xhanA11y`、也看不到 `EventTarget.prototype.addEventListener` 被改。
- **快照的交互性判定**：不再 patch 主世界 `EventTarget.prototype`。返回给模型的元素列表改为用 DOM 语义 + `role`/`aria-*`/`tabindex`/`onclick` 属性/可聚焦/可编辑等启发式；如需真实 listener 信息，走 CDP `DOMDebugger.getEventListeners`（按需查，默认不查，避免额外开销）。
- `snapshot` / 定位脚本产出的 ref 状态保存在 isolated world 的 `WeakMap` / 隔离上下文里（元素稳定句柄），不再往 DOM 写 `data-xh-*`。
- CDP `DOM.getDocument` / `DOMSnapshot.captureSnapshot` / `Accessibility.getFullAXTree` 已实测可用，作为后续增强（如更快 AX 快照 / 页面结构）的现成备选；第一期只用于需要「不跑页面脚本」的兜底读取，不重写已有抽取算法。
- 删除主世界注入：`a11yRegistryScript` 的主世界版本、`window.__xhanA11y`、`window.__xhDiag`、`data-xh-down` / `data-xh-type`。

### 3.5 交互：CDP `Input.*`

| 工具 | 新实现 | 说明 |
|---|---|---|
| `click` / `click_text` | isolated world 定位元素 → `scrollIntoView` → 取 `getBoundingClientRect` 中心（随机 0.4 内偏移）→ CDP `Input.dispatchMouseEvent`：`mouseMoved` → `mousePressed` → 50–150ms 延迟 → `mouseReleased`（`button:"left", clickCount:1`） | 保留 `target="_blank"` 预检（isolated world 查目标 href 返回，不直接点）；坐标是顶层视口坐标（跨 iframe 坐标转换沿用现有累加逻辑） |
| `fill` | isolated world 聚焦 + 选中现有文本（`select()`/`setSelectionRange`）→ `Input.insertText(value)` → isolated world 回读值校验 | 原生输入管线产生 `input`/`change` 事件，React/Vue 受控组件可感知；不需要合成 `InputEvent` |
| `type` | 聚焦（同上）→ 逐字符 `Input.dispatchKeyEvent`（`rawKeyDown` / `char` / `keyUp`，优先 `insertText` 处理中文/emoji）→ 40–200ms 随机间隔 | 键位表抄 Puppeteer `USKeyboardLayout`（`key/code/virtualKeyCode/text`）；不再发合成 `KeyboardEvent` |
| `press` | `Input.dispatchKeyEvent` 映射键位 + 修饰键 | 删除 WK 专属的 CGEvent 可见性限制（CEF 不再需要真实屏幕键；WK compat 仍走旧路径） |
| `scroll` | 取滚动容器/视口中心坐标 → `Input.dispatchMouseEvent({type:"mouseWheel", deltaX, deltaY})` | 滚动位置读写仍在 isolated world |
| `select` | isolated world 校验选项 → 设 `e.value=_hit.value` + `input`/`change` 事件 → 回读校验 | macOS 聚焦 `<select>` 后按 `ArrowDown/ArrowUp/Space` 会弹原生 Cocoa 菜单阻塞主线程，不走键盘；事件 `isTrusted=false`，标注为低风险例外（bug 098） |
| `check` / `uncheck` | 同 click 坐标 → `Input.dispatchMouseEvent` → isolated world 回读 checked | 隐藏 input 用关联 label 坐标 |
| `wait_for_load` / `wait_for_selector` | `Runtime.evaluate`（isolated world）轮询 + 原有 CDP load 事件/超时 | 不走主世界 |

补充：
- **后台 agent 标签**：创建/挂载后调用一次 `Emulation.setFocusEmulationEnabled({enabled: true})`，让 parked 标签的 `document.hasFocus()` 与可见页一致（探针已验 `focus:false → true`，`visibilityState` 本来就是 `visible`）。用户标签不动。
- 输入坐标在页面缩放（zoom）下需按 CSS 像素换算（`Input` 使用 CSS 像素视口坐标）；实现时用现有 zoomScale 校对并在真机复核。
- 不再需要 `agent_browser_press` 的「需页面在屏幕可见（真实系统事件）」限制（CEF 路径）；WK compat 保留旧逻辑。

### 3.6 安全与既有契约不动

- untrusted 来源信封与提示保留；taint 门控已于 main `6ac8f96c` 拆除（`client_tool_call` 不再下发 `tainted`、无客户端 taint 确认/服务端 taint 写拦截），本方案不依赖 taint；
- 用户标签读取免费、写入首次强制确认（`mandatory` 优先于 fullTrust）不变；授权缓存粒度改为 `(conversationId, tabId)`，见 `browser-user-tab/design.md`，本文不另改授权逻辑；
- 验证码/登录墙 `wallReason` + 手递手 + 通知不变；
- 标签归属/配额/TTL/关闭保护、活动埋点上下文（`owner` / `conversation_id` / `turn_id` / `bridge_event_id`）不变；
- 客户端不新增端口、不新增外部依赖、不改变任何网络出口。

### 3.7 改动位置

| 文件 | 改动 |
|---|---|
| `client/xHelper/xHelperMac/CEF/CefBridge.h/.mm` | 生产化 `devToolsCallMethod:paramsJSON:completion:`（保留 observer 注册、超时、关页失败）；删除旧 `evaluateJavaScript` / `evaluateJavaScriptRaw` 探针通道；`parkForProbe` 保留为 Debug 探针辅助（仅 `--cef-devtools-probe` 用） |
| `client/xHelper/xHelperMac/CEF/CefDisguise.h` | document-start 伪装注入保持 `CefV8Context::Eval`；删除旧 `xh_eval`/`xh_eval_raw` 消息处理与 `EvalWrapper`（旧通道整条移除） |
| `client/xHelper/xHelper/Shared/Services/BrowserPage.swift` | `BrowserPage` 加 CDP 调用能力；`CefPage.evaluateJS` 改 `Runtime.evaluate`；`WKPage` 原样 |
| `client/xHelper/xHelper/Shared/Tools/BrowserToolProvider.swift` | isolated world 初始化/缓存、提取脚本搬迁、snapshot 去注入、输入改 `Input.*`、移除 `data-xh-*`/`__xhanA11y`、后台标签 focus emulation |
| `client/xHelper/Package.swift` + `Tests/BrowserControlCoreTests/` | 新增纯逻辑 SwiftPM target（`USKeyboardLayout` 键位表 / CDP 参数构造与解析 / 坐标 / isolated world & ref 状态机 / 可注入 CDP transport）与 `swift test` 单测 |
| `client/xHelper/xHelper/Shared/Services/XHTestBridge.swift` | 新增 Debug-only `browser_tool` 命令：测试 owner 直调生产 `BrowserToolProvider.execute(...)` |
| `client/xHelper/scripts/uitest/tests/xhan_helper/test_browser_agent_tools.py` + `conftest.py` + `fake_llm.py` | 非侵入 UI 用例、本地 strict-CSP / 表单 fixture、一条 fake_llm 浏览器工具旅程 |
| `client/xHelper/xHelper/Shared/ViewModels/ChatViewModel+ClientTools.swift` | 只改注释/错误文案（若涉及 CDP 失败原因） |
| `client/xHelper/xHelperMac/CEF/CefSmokeWindow.swift` + `App.swift` | 保留 `--cef-devtools-probe`（`#if DEBUG`）作 debug 回归探针；探针改走生产 CDP 原语并删掉依赖 `evaluateJavaScriptRaw` 的 `evalRaw*` 对照项；补本地 strict-CSP 页脚本/说明 |
| `client/xHelper/scripts/cef-regression.sh` 或新增 `scripts/browser-cdp-probe.sh` | 探针可重复跑：起本地 CSP 页 → 拉起 app → 断言报告关键字段 |

### 3.8 与其他两份方案的衔接

- **browser-user-tab**（`browser-user-tab/design.md`）：主循环 `list_tabs` 可见度、`ownerKind`、用户标签授权按对话+标签缓存、`browser` 组挂 `web` 都在该方案；本文只负责控制平面，不改工具可见性与授权语义。两份方案都改 `BrowserToolProvider.swift` / `ChatViewModel+ClientTools.swift`，实现顺序先本文后该方案。
- **browser-fingerprint**（`browser-fingerprint/design.md`）：UA-CH 由 CDP `Emulation.setUserAgentOverride` 原生接管（每个 browser 首次导航前调用）+ 删除 `CefDisguise.h` 的 JS `NavigatorUAData` 补丁，复用本文生产化的 `devToolsCallMethod` observer/超时。本文生产化 `CefBridge` 时须保留「browser 创建后、首次加载前」可调用的接口（与 parked 标签的 `Emulation.setFocusEmulationEnabled` 共用同一 observer 生命周期）；实现顺序：本文 → user-tab → fingerprint。

## 四、测试与验收（质量保证）

分四层：能自动判的留在代码层（纯逻辑 SwiftPM 单测）；CEF / 页面语义只有真实 CEF 能验（探针 + UI 测试实例）；最后只剩真实站点风控与手感留给人工。实现时把这份矩阵同步到验收记录。

### 4.1 SwiftPM 单测（纯逻辑，`swift test`）

实现时把不依赖 CEF / AppKit / SwiftUI 的纯逻辑抽成独立 SwiftPM target（例如 `BrowserControlCore`，与 `BrowserEngineCore` 同款：`Package.swift` 指向 `xHelper/Shared` 源文件；`Tests/BrowserControlCoreTests`）：

- **键位映射表**（Puppeteer `USKeyboardLayout`）：`key / code / virtualKeyCode / text`，大小写、符号、方向键、Enter/Tab/Escape、组合键与修饰键位掩码；中文/emoji 走 `insertText` 分支。
- **CDP 参数构造与响应解析**：`Input.dispatchMouseEvent`（moved → pressed → released，button/clickCount/buttons 位掩码）、`Input.dispatchKeyEvent`（rawKeyDown/char/keyUp）、`Input.insertText`、wheel、`Runtime.evaluate` 参数；返回值覆盖 `value` / `unserializableValue`（NaN/Infinity/-0/undefined）/ `exceptionDetails` / CDP `error`，明确结果或明确错误，不静默变 `nil`。
- **坐标计算**：元素矩形 → 中心点 + 随机偏移边界、iframe 偏移累加、`zoomScale` 换算、滚动裁剪；零尺寸 / 屏幕外元素报错。
- **isolated world / ref 状态机**：`frameId → executionContextId` 缓存、导航后失效并重建一次、过期 ref 报错、snapshot 后 ref 稳定映射；用 fake clock / fake transport 驱动。
- **CDP 调用层**：把请求 id 路由、并发、超时、关页失败中断做成可注入 transport 的状态机；ObjC++ observer 只留最薄转发（其行为由 4.2 探针守）。
- **工具编排**：`click / fill / type / press / select / check / scroll` 的「定位 → 发送 Input → 回读校验」流程用 mock transport 断言 CDP 调用序列和失败分支。

### 4.2 CEF 探针升级为可重复回归（真实 CEF，不进 UI 队列）

把当前一次性的 `--cef-devtools-probe` 改成脚本化回归（类似 `cef-regression.sh`：起本地 fixture 页 → 拉起 app → Python 断言 JSON 报告），且**探针走生产 CDP 原语与纯逻辑构造器**，不另写一份实现。fixture 至少覆盖：

- strict-CSP 页：CDP 读取与 isolated world 可用；页面自身 `eval` 仍被拦（对照）；主世界没有 `window.__xhanA11y`、`EventTarget.prototype.addEventListener` 原生、无 `data-xh-*`。
- 输入页：点击 `isTrusted=true` + `userActivation`、中文 `insertText`、按键事件可信、滚轮能滚动。
- parked 后台标签：`Emulation.setFocusEmulationEnabled` 后 `hasFocus=true`，读 / 输入均可用。
- 每次升级 CEF 必须跑它和 `cef-regression.sh`，是内核兼容性的硬门。

### 4.3 生产链路 UI 自动化（uitestd + pytest）

新增 `tests/xhan_helper/test_browser_agent_tools.py`（非侵入，进 `--fast` / `--regress`），复用现有 Debug 测试桥 + 本地 `web` fixture + Playwright CDP：

- 测试桥加一个 **Debug-only 命令**，用测试 owner 直接调用生产 `BrowserToolProvider.execute(...)`，不经过 LLM，参数可控、结果可断言。
- 用 Playwright 在页面侧验证真实 DOM 效果：
  1. strict-CSP 页 `open → snapshot → read → click / click_text` 成功，日志不再出现 `unsafe-eval` / EvalError；
  2. 表单页 `fill` / `type`（中文）/ `press Enter` / `select` / `check` / `uncheck` 触发默认提交行为；`fill`/`type` 等页面记录的事件 `isTrusted=true`、受控组件收到 `input`（`select` 例外走 isolated world，见 §3.5）；
  3. 主世界零足迹：操作前后页面内断言 `__xhanA11y` 不存在、无 `data-xh-*`、`addEventListener` 是 `[native code]`；
  4. 后台 agent 标签（`background:true` / parked）整套读 / 点 / 输入可用，`hasFocus=true`，不抢前台、不改活动 tab；
  5. 错误路径：无效 ref、已关闭标签、调用中导航 → 工具返回明确错误不崩溃，下次调用自动重建 isolated world；
  6. 如第一期范围包含：iframe、缩放、隐藏 checkbox 的 label、原生 select。
- owner / 用户 tab 授权逻辑保持不动且有回归断言（桥只用测试 owner，不绕过授权）。
- 给 `fake_llm` 加一条最小的浏览器工具旅程（open → snapshot → click），补「聊天 → SSE → client_tool_call → 浏览器工具 → 回传」这层协议（桥直调会绕过它）。

### 4.4 既有门禁回归

- `swift test`：新增纯逻辑单测 + 既有 target 全绿；
- `make ci` / `make ci-frontend`（服务端无改动，仍跑全量，pre-push 硬门）；
- `client/xHelper/scripts/cef-regression.sh`（伪装层不受影响）+ 新探针脚本；
- UI 套件按 AGENTS.md：你在场不跑，交付手工清单并标「UI 未验（你在场）」；离场走 `$UITESTD submit --worktree . --new --wait --json`（改旧用例用 `--only`），再 `--fast` / `--ship`；
- `swiftc -typecheck`（带项目真实设置）只算本地自检：漏 `import Combine`、`@main` 入口盲区它查不出，最终仍需真机 ⌘B 编译。

### 4.5 真机人工验收（留给你）

1. strict-CSP 页（Bing / DuckDuckGo / 京东搜索 / 知乎）`open → snapshot → read → click` 全部成功，无 CSP 报错；
2. 表单页：`fill`/`type`/`select`/`check` 后提交能触发表单默认行为；
3. 后台 agent 标签（不进主栏）能完成整套读/点/输入，且不抢用户前台；
4. 用户已有 tab：读 + 首次写确认流程不变；
5. 验证码/登录墙手递手正常；`cef-regression.sh` 全绿；
6. H.264 / 视频路径未被迁移脚本弄坏（mediaCheck / pauseMedia）、缩放与 iframe 实际表现；
7. 真实搜索引擎/目标站风控表现不劣化（不承诺完全无验证码，那是第二问题 + 后续指纹治理）。

### 4.6 完成标准

- 新增纯逻辑每个分支有单测，`swift test` 全绿；
- 探针脚本与 `cef-regression.sh` PASS；
- 新 UI 用例入队列并通过（或明确标未验原因）；fake_llm 浏览器旅程通过；
- `make ci`、`make ci-frontend` 绿；
- 真机 ⌘B 编译 + 4.5 真机验收完成。

### 4.7 探针命令现状

```bash
# 构建 Debug 测试实例（含探针代码）
client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh <slug>
# 起本地 strict-CSP HTTP 页，然后：
open -n <xhanHelper.app> --args "--cef-devtools-probe=http://127.0.0.1:<port>/"
# 报告：~/Library/Application Support/xhanHelper-dev-<slug>/cef-devtools-probe.json
```

## 五、风险与不做

**风险**
- CDP 方法/字段跨 CEF 升级可能漂移：每次升级 CEF 后跑 `cef-devtools-probe` + `cef-regression.sh`。
- `Input.*` 坐标受 iframe/滚动/缩放影响：沿用现有跨 frame 坐标累加，真机复核；失败要能回退到 isolated world 定位 + 明确错误，不静默。
- 去掉主世界 `addEventListener` patch 后，snapshot 的交互性判断会变弱：用 DOM/AX 启发式补齐；必要时对可疑元素补 `DOMDebugger.getEventListeners`（按需）。
- `select` 原生下拉无法靠 CDP `Input.*` 键盘驱动：macOS 上 `ArrowDown/ArrowUp/Space` 会弹原生 Cocoa 菜单阻塞消息泵（bug 098），统一走 isolated world 设 value + `input`/`change`（低风险例外，`isTrusted=false`）。
- 旧代码里其他主世界脚本（`mediaCheckScript` / `pauseMediaScript` / `scrollStateScript` 等）也要逐条迁到 isolated world，漏迁会在 strict-CSP 页继续报错；用全局搜索 `evaluateJS(` / `jsResult(` 收口。
- `Runtime.evaluate` 本身仍可能被页面对 DOM API 的 monkey-patch 观察：敏感读取优先走 isolated world / CDP DOM API；不做页面级反检测承诺。

**不做（本轮之外）**
- 第二问题（主循环 `list_tabs`、用户 tab 授权/`ownerKind`、`browser` 组挂 `web.search/fetch`）见 `browser-user-tab/design.md`；本文不改工具可见性与授权语义；
- 第三问题指纹伪装（CDP `Emulation.setUserAgentOverride` 原生接管 UA-CH、删除 JS `NavigatorUAData` 补丁；ServiceWorker/iframe/窗口几何残差记录）见 `browser-fingerprint/design.md`；
- 外部自动化框架 / 远程调试端口 / 任何外部依赖；
- 本文不改服务端与前端（服务端改动仅见 user-tab 方案）。

## 六、已拍板决定（2026-12-15）

1. **WK compat 保留旧 JS 路径**：仅 CEF 走 CDP；WK compat（PDF / 非 http / CEF 起不来时的自动兜底）继续用 `WKWebView.evaluateJavaScript` 旧路径和 WK 侧旧脚本/`a11yRegistryScript`，行为不回归。等以后下线 WK compat 引擎时再连同旧路径一起删。
2. **探针入口：保留两个 Debug 回归探针，清掉一次性 raw eval 通道**：保留 `#if DEBUG` 的 `--cef-devtools-probe`、`--cef-fingerprint-probe`（以及 `parkForProbe` 供 parked 标签探针用）；删除 `evaluateJavaScriptRaw` / 渲染进程 `xh_eval_raw` 及探针里依赖它的 `evalRawSimple` / `evalRawNestedEval` 对照断言（第一问题结论已记录在 §二）。
3. **旧 `xh_eval` / `EvalWrapper` 通道：整条删除**：CEF agent 路径全走 CDP 后，`xh_eval` 除探针外已无生产调用者；删除渲染进程 `xh_eval` 消息处理、`EvalWrapper`、浏览器侧 `evaluateJavaScript`，并把 `--cef-probe` 改走 CDP `Runtime.evaluate`。document-start 伪装注入的同步 `CefV8Context::Eval` 保留不动；WK compat 的 `WKPage.evaluateJS` 不受影响（见决定 1）。

## 七、AGENTS.md 影响（实现完成后回填）

- 「macOS 浏览器（CEF）」段：补充 agent 控制层走进程内 CDP（`CefBridge` `devToolsCallMethod`）、读走 isolated world、输入走 `Input.*`、不开 `Runtime.enable`/调试端口、`--cef-devtools-probe` 探针入口与回归命令。
- 「macOS 浏览器（CEF）」段：`<select>` 选择走 isolated world 设 value + `input`/`change`，禁止用 `ArrowDown/ArrowUp/Space` 键盘（macOS 弹原生 Cocoa 菜单会卡住 CEF 消息泵，bug 098）。
- 如新增脚本/测试入口，补「常用命令 / UI 验收」相关行。

## 后续变更

### 2026-12-19 · macOS `<select>` 禁走键盘，统一 isolated world 赋值

- **问题**：macOS 上聚焦闭合 `<select>` 后 CDP `Input.dispatchKeyEvent` 发 `ArrowDown/ArrowUp/Space` 会弹原生 Cocoa 弹出菜单（`ExternalPopupMenu`/`NSMenu`）；菜单模态追踪期间 CEF `external_message_pump` 心跳与 GCD main queue 无法推进，CDP 5s 超时和测试桥 `Task { @MainActor }` 全部失效，`agent_browser_select` 的 bridge 请求挂到 60s 超时（bug 098）。
- **决定**：`cefSelect` 删除 focus + `ArrowDown/ArrowUp` 键盘路径，统一在 isolated world 校验选项后设 `e.value=_hit.value`、派发 `input`/`change`、`blur` 并回读校验；事件 `isTrusted=false`，属已记录低风险例外。
- **影响文件**：`client/xHelper/xHelper/Shared/Tools/BrowserToolProvider.swift`、`docs/bugs/098-agent-browser-select-macos-popup.md`。
- **未做**：`agent_browser_press` 对聚焦 `<select>` 发方向键/空格仍会触发同一原生菜单，另行评估。
