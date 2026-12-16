# 浏览器验证码问题（第三问题）：UA-CH 原生化与指纹残差

> 日期：2026-12-15
> 分支：`feat/browser-fingerprint`
> 状态：方案定稿 · 探针已跑（CEF 156 + 真 Chrome 159 对照）· 已实现（待真机复测）
> 范围：macOS 客户端 CEF 伪装层与探针（`xHelperMac/CEF/CefBridge.h/.mm`、`CefDisguise.h`、`CefSmokeWindow.swift`、`scripts/cef-regression.sh`），不改服务端、前端、agent 工具语义。
> 依赖：第一问题方案 `docs/design/mac-apps/browser-cdp-control/design.md` 的进程内 CDP 原语（`tools/devToolsCallMethod:paramsJSON:completion:`，当前在探针分支已有原型，正式实现按第一问题方案生产化）。
> 关联：`docs/design/mac-apps/browser-chromium-migration.md`、`docs/bugs/079-cef-ua-version-reduced.md`、`docs/bugs/080-cef-fingerprint-residuals.md`、`docs/design/mac-apps/browser-cdp-control/design.md`、`docs/design/mac-apps/browser-user-tab/design.md`
> 估算（开工）：5 面 / 1 缝（CDP override 首次导航前生效时机需真机探针）/ 1 次真机往返 / 2 个待拍决定 · ~3–6h
> 估算（定稿）：5 面 / 1 缝（真机站点验证码表现需真机验收）/ 1 次真机往返 / 0 个待拍决定 · ~2–4h

## 一、问题与范围

前两个问题解决的是**控制通道**（CSP 求值/可信输入/主世界注入）和**机制/路由**（复用用户 tab、browser 组挂 `web.search`）。第三个问题是剩下的真实抓破绽：

- `CefDisguise.h` 用 JS 补丁改 `navigator.userAgentData`（`NavigatorUAData.prototype` 的 `brands/mobile/platform` getter 与 `getHighEntropyValues` / `toJSON`），以及 `window.outerWidth/outerHeight/screenX/screenY/screenLeft/screenTop`。这些在真 Chrome 是原生 `[native code]`，我们这里是 JS 函数，风控可以通过 `Object.getOwnPropertyDescriptor(...).get.toString()` / `Function.prototype.toString` 直接区分。
- Worker / ServiceWorker 的 UA-CH 与主世界不一致（`docs/bugs/080` 已记录：worker 只报 `Not:A-Brand` + `Chromium/156`、高熵为空，而主世界/请求头报 `Google Chrome/156`）。
- CEF 是嵌入子视图，原生 `outerWidth/outerHeight/screenX/screenY` 为 0，只能 JS 覆盖；iframe 里当前按 iframe 自身 `innerWidth/innerHeight` 算出的 `outer` 也是错的。

已由前两个问题覆盖、不在本期重复做的：strict-CSP 读取、可信事件、主世界注入移除（第一问题）；用户 tab 复用、搜索走 `web.search` 而非开搜索引擎结果页（第二问题）。

## 二、探针实测证据（CEF 156，2026-12-15）

已扩展 `--cef-fingerprint-probe=<url>`：本地 fixture 页含跨端口 iframe、Dedicated Worker、ServiceWorker 与请求头回显 `/echo`；同时用 Playwright 启动本机真 Chrome（159，headless）跑同一 fixture 作为原生形态基线。报告落在 `~/Library/Application Support/xhanHelper-dev-fpprobe/cef-fingerprint-probe.json`（Chrome 基线在同次临时目录）。

### 2.1 主世界：JS 伪装可检测性坐实

| 探针项 | CEF 156（现状） | 真 Chrome 159 基线 |
|---|---|---|
| `NavigatorUAData.prototype.brands/mobile/platform` getter 是否原生 | ❌ 全为 JS getter（`getNative=false`） | ✅ 全为原生（`getNative=true`） |
| `getHighEntropyValues` / `toJSON` 是否原生函数 | ❌ JS 函数（`valueNative=false`） | ✅ 原生 |
| `navigator.userAgentData` accessor 本身 | 原生（`getNative=true`，未替换实例） | 原生 |
| `window.outerWidth/outerHeight/screenX/screenY/screenLeft/screenTop` getter | ❌ JS getter（`getNative=false`） | ✅ 原生 |
| `window.chrome` 键序 / 关键函数 | `loadTimes/csi/app`、无 `runtime`、`loadTimes/csi` 原生 | 同 |
| `navigator.webdriver` 形态 | `in:true`、值 `false`、原型原生 getter | 真 Chrome 同为原生形态（Playwright 基线值为 true 是自动化所致） |

> 注：通过 CDP `Page.createIsolatedWorld` 看到的 isolated world 里也有同样的 JS 补丁（`getNative:false`），说明 CEF 的 `OnContextCreated` 注入对每个 context 都生效（或无隔离），它不能作为“原生真相”的对照；真 Chrome 基线才是。

### 2.2 CDP `Emulation.setUserAgentOverride`（带 `userAgentMetadata`）在 CEF 156 可用

探针在页面加载后调用 `Emulation.setUserAgentOverride`（传入与现有伪装一致的 `userAgent` / `acceptLanguage` / `platform` / `brands` / `fullVersionList` / `fullVersion` / `platformVersion` / `architecture` / `bitness` / `model` / `wow64` / `formFactors`），返回 `ok:true`；`Page.navigate` 重载后复测：

| 上下文 | 覆盖前（CEF 现状） | 覆盖后（CEF 156） |
|---|---|---|
| Dedicated Worker `navigator.userAgentData.brands` | `Not:A-Brand/8` + `Chromium/156`（缺 Google Chrome） | ✅ `Not:A-Brand/8` + `Chromium/156` + `Google Chrome/156` |
| Dedicated Worker `getHighEntropyValues` | 高熵全空（`platformVersion=""`、`fullVersionList=[]`） | ✅ 完整（`platformVersion=27.2.1`、`fullVersionList` 完整版本、`uaFullVersion=156.0.8078.88` 等） |
| Worker fetch 请求头 `Sec-Ch-Ua` | 已由 `XHCefResourceRequestHandler` 设为 Google Chrome | 保持 Google Chrome |
| ServiceWorker `navigator.userAgentData` / 高熵 / fetch 请求头 | Chromium-only、高熵空；SW fetch 请求头**没有** `Sec-Ch-Ua` | ❌ **不变**（CDP 覆盖不传播到 ServiceWorker；SW fetch 仍无 `Sec-Ch-Ua`） |
| 主 frame / iframe | 仍被 JS 补丁覆盖（值对、形态非原生） | 仍被 JS 补丁覆盖（本轮未删补丁，所以形态不变；删补丁后的原生形态待实现后验） |

### 2.3 窗口几何与 iframe

- `Emulation.setDeviceMetricsOverride` 返回 `ok:true`，能把 `innerWidth/innerHeight` 改成 1000×700，但没有可用的原生 `outerWidth/outerHeight` 替代（当前探针里 outer 仍走 JS 公式）；`window.outer*` 保持 JS 覆盖。
- 跨端口 iframe 实测：CEF 里 iframe 的 `outer = [400,387]`（由 iframe 自身 `inner 400×300` + 87 算出），真 Chrome 基线里 iframe 的 `outer` 是顶层窗口的 `[1100,720]`；`screenX/Y` 也按每 frame 各自计算。即 **iframe 的 outer 尺寸目前是错的**。
- 主 frame 尺寸值本身与真 Chrome 口径一致（`outerWidth = innerWidth`、`outerHeight = innerHeight + 87`，屏幕内位置），但 getter 形态仍是 JS。

## 三、方案

### 3.1 CDP 原生接管 UA / UA-CH

- **每个 CEF browser 在首次导航提交前**调用一次 CDP `Emulation.setUserAgentOverride`，参数由 `xhdisguise` 现有函数生成，避免两套事实源：
  - `userAgent`: `xhdisguise::UserAgent()`（与 `CefSettings.user_agent` 同串）
  - `platform`: `"macOS"`
  - `acceptLanguage`: `xhdisguise::AcceptLanguageList()`（与 `CefSettings.accept_language_list` 一致）
  - `userAgentMetadata`:
    - `brands`: `xhdisguise::BrandList(false)`（已有 GREASE 算法，随 `CHROME_VERSION_MAJOR` 自动更新）
    - `fullVersionList`: `xhdisguise::BrandList(true)`
    - `fullVersion`: `xhdisguise::ChromeVersion()`
    - `platformVersion`: `xhdisguise::PlatformVersion()`（取自系统，与 `bugs/080` 口径一致）
    - `architecture: "arm"`、`bitness: "64"`、`model: ""`、`mobile: false`、`wow64: false`、`formFactors: ["Desktop"]`
- `CefBridge.h` 暴露生成参数的入口（ObjC++ 用 `xhdisguise` 拼 JSON/NSDictionary，Swift 不重复写品牌/版本算法），通过第一问题的 `devToolsCallMethod:@"Emulation.setUserAgentOverride" paramsJSON:...` 下发；失败必须 `NSLog` 明确报错（不静默吞），并在探针/回归里判红。
- **生效时机**：现在 `XHCefBrowserView.createBrowserIfNeeded` 直接把 `_startURL` 传给 `CreateBrowser`，没有“先覆盖再首次 commit”的钩子。实现先试 `OnAfterCreated` / 创建后立即调用 `ExecuteDevToolsMethod`（不阻塞创建）；若探针发现首屏 document/worker 仍拿到 Chromium-only 的原生 UA-CH（即在 override 完成前已 commit），改为「初始先开 `about:blank`（或不给 URL）→ override 回调成功后再 `LoadURL(startURL)`」。以首次加载无重载即全部正确为验收，不靠后续 reload 补救。
- `CefSettings.user_agent` / `accept_language_list` / `locale` 保留不动（第一层 UA、语言、Intl 仍由它们管）；`XHCefResourceRequestHandler` 的 `Sec-Ch-Ua*` 请求头补丁**保留**：探针里它和 CDP 覆盖同时在，无法区分请求头是否也能被 CDP 原生接管；它不是 JS，不存在 `toString` 暴露问题，先保留更稳。

### 3.2 删除 JS 的 `navigator.userAgentData` 补丁

`CefDisguise.h::JavaScript()` 中整段 `navigator.userAgentData` 相关代码删除：

- `NavigatorUAData.prototype` 的 `brands/mobile/platform` getter；
- `getHighEntropyValues` / `toJSON` 重写；
- 兜底的 `if (!navigator.userAgentData) …` fallback。

删除后主 frame / iframe 直接暴露 Chromium 原生 `NavigatorUAData`（getter/method 恢复 `[native code]`），值由 3.1 的 CDP override 提供；Dedicated Worker 同样由 CDP override 修正（探针已验）。`JavaScript()` 里其余部分保留：`window.chrome` 清理、窗口尺寸覆盖、媒体探针（另段）。

### 3.3 明确不做/留作已知残差

- **ServiceWorker 的 UA-CH**：CEF 156 的 `Emulation.setUserAgentOverride` 不传播到 ServiceWorker，SW fetch 也不经过 `XHCefResourceRequestHandler` 的请求头补丁（无 `Sec-Ch-Ua`）。本期不为此引入 CEF patch 或复杂 workaround，作为已知残差写进 `docs/bugs/080` 与风险；后续若真实站点因此触发风控，可再探 `Network.setUserAgentOverride` 或升级 CEF。
- **窗口尺寸 JS 覆盖**：保留现有 `outerWidth/outerHeight/screenX/Y` 覆盖（CEF 原生为 0，没有 CDP 原生替代）；`getNative=false` 的 `toString` 可检测性作为已知残差记录。不采用 `Function.prototype.toString` 伪装（会引入新的可检测面，收益未证实）。
- **iframe 的 outer 尺寸**：当前按 iframe 自身 inner 算，已知与真 Chrome 不一致；本期记录残差，不改注入机制（跨源 iframe 要拿顶层尺寸需额外浏览器→渲染进程同步通道，收益未证实，另开）。
- **其余指纹项**： plugins / WebGL / deviceMemory 等不改（不动“越少越好”原则；探针未显示新的高置信差异）。
- **行为/风控层**：不承诺零验证码；第二问题的用户 tab 复用与 `web.search` 先搜仍是主要降风控手段；搜索站/目标站的 IP、频率、行为模型风控不靠本期解决。

### 3.4 探针与回归

- 保留 `--cef-fingerprint-probe=<url>` 作为 Debug 指纹探针（本地 fixture 页可后续脚本化）；正式回归仍以现有 `--cef-probe` + `scripts/cef-regression.sh` 为主：
  - `CefSmokeWindow.swift::probeScript` 增加主 frame 原生形态字段（`NavigatorUAData.prototype` 的 `brands/mobile/platform` getter、`getHighEntropyValues`/`toJSON` 的 `getNative/valueNative`、`window.outer*` getter 形态）和 Dedicated Worker 的 `navigator.userAgentData` 低熵/高熵采集（Blob Worker）；
  - `scripts/cef-regression.sh` 增加断言：各 UA-CH getter/method 原生 `[native code]`；Worker 的 `brands` 等于期望 GREASE/Chromium/Google Chrome 序列、`fullVersionList`/`platformVersion` 正确；既有四层值断言保持通过；窗口尺寸断言保持通过。
  - 探针 fixture 与报告不进 git；若 `--cef-fingerprint-probe` 保留，fixture 服务脚本随后按需收进 `scripts/`（先不强行加入）。
- 手工真机验收（需要你 ⌘B 或用测试实例运行）见 4.2。

### 3.5 改动位置

| 文件 | 改动 |
|---|---|
| `client/xHelper/xHelperMac/CEF/CefBridge.h` | 增加生成 `Emulation.setUserAgentOverride` 参数（JS/NSDictionary/JSON）的入口；必要时暴露覆盖是否成功的状态/日志 |
| `client/xHelper/xHelperMac/CEF/CefBridge.mm` | 每个 browser 创建后、首次导航提交前调 `devToolsCallMethod(@"Emulation.setUserAgentOverride", paramsJSON, …)`（先试创建后立即调用，不行改 about:blank → override → LoadURL）；失败 `NSLog("[cef] UA-CH override 失败: …")`；参数复用 `xhdisguise::UserAgent/BrandList/ChromeVersion/PlatformVersion/AcceptLanguageList` |
| `client/xHelper/xHelperMac/CEF/CefDisguise.h` | 删除 `JavaScript()` 中 `navigator.userAgentData` 整段补丁；保留 `window.chrome` 清理、窗口几何覆盖、媒体探针 |
| `client/xHelper/xHelperMac/CEF/CefSmokeWindow.swift` | `--cef-probe` 的 `probeScript` 增补原生形态 + worker UA-CH 字段；`--cef-fingerprint-probe` 探针代码（本次已加，实现时整理/保留） |
| `client/xHelper/scripts/cef-regression.sh` | 增加原生 descriptor/`toString` 断言 + worker UA-CH 断言 |
| `docs/bugs/080-cef-fingerprint-residuals.md` | 追加 2026-12-15 结果：UA-CH 改 CDP 原生、worker 已对齐；更新仍留的 ServiceWorker/iframe/窗口几何与 JS 形态残差 |
| `docs/design/mac-apps/browser-chromium-migration.md` | 第三章第 3 层伪装口径更新为「CDP `Emulation.setUserAgentOverride` 原生接管，不再 JS 改原型」；尾部「后续变更」记一条 |

## 四、测试与验收

### 4.1 自动可判

- `scripts/cef-regression.sh`（真机 CEF 实例）：既有的 UA / 语言 / Intl / UA-CH 值 / GREASE / platformVersion / window.chrome / 窗口尺寸 / 媒体编解码全部保持 PASS；新增主 frame UA-CH getter/method 原生性与 Worker UA-CH 一致性的 PASS。
- 构建与类型检查：测试实例构建通过；`make ci` / `make ci-frontend` 不涉及服务端前端但按 pre-push 门跑全量；`swiftc -typecheck` 自检（CEF ObjC++/入口改动仍需真机 ⌘B 验证）。
- 探针（`--cef-fingerprint-probe`）：主 frame / iframe / Worker 的 `uadNative` 全为 `getNative/valueNative=true`，Worker 的 `brands`/`highEntropy` 完整；确认 ServiceWorker 仍为已知残差（不作为本期的失败项，但探针记录状态）。

### 4.2 真机人工验收

1. 用测试实例或构建的 App 打开本地 `--cef-probe` 与 `--cef-fingerprint-probe`，确认首次加载（不 reload）后主 frame/Worker 的 UA-CH 即正确、原生形态通过。
2. 观察日志无 `UA-CH override 失败`；`cef-regression.sh` 全绿。
3. 真机站点（在问题 1 + 2 方案也落地后复测更有意义）：谷歌登录假邮箱能进到密码步骤、百度首页/地图/百科无验证码或明显减少、抖音不再因指纹出验证码、Bing/DDG/京东搜索/知乎可读可点；不承诺完全无验证码。
4. 视频编解码/媒体检测不受影响（H.264/AAC 或 codec 构建回归）；登录/重定向/弹窗/下载等既有行为无回归。

## 五、风险与不做

**风险**

- **首屏时机**：`Emulation.setUserAgentOverride` 若在首次 document/context 创建后才完成，首个页面可能短暂呈现 Chromium-only 原生值（虽然随后导航会正确）；实现必须先验证避免，否则需要 about:blank → override → LoadURL 方案，增加一点启动路径复杂度。
- **ServiceWorker 残差**：SW 仍暴露 Chromium-only 高熵且在 SW 内 fetch 缺 `Sec-Ch-Ua`；如果目标站风控在 ServiceWorker 里做深度校验，这个残差仍在（本期接受，记录在 080）。
- **窗口几何 JS 补丁**：`window.outer* / screen*` getter 仍可被 `toString` 检测；iframe outer 仍错。不伪装 `Function.prototype.toString`。
- **CDP override 的副作用**：override 同时改了 `acceptLanguage`/`platform`/UA metadata，要回归确认不影响 `navigator.userAgent` 之外的下载请求 UA、语言、登录和媒体站行为；探针已确认与现有设置同值。
- **不保证零验证码**：风控还看 IP、频率、行为、cookie/登录态；本期只是消掉高置信的 UA-CH 原生性残差。真实站点效果以真机验收为准。
- **依赖第一问题**：本方案依赖 `devToolsCallMethod` 生产化落地；若第一问题实现改动 CDP 原语接口，需同步调整调用。

**不做（本轮之外）**

- 不做 ServiceWorker 的 UA-CH CEF patch / 复杂 workaround；
- 不用 CDP `Emulation.setDeviceMetricsOverride` 替代窗口几何（探针未见原生 outerWidth 收益）；
- 不改 iframe outer 尺寸跨进程同步；
- 不伪装 `Function.prototype.toString` / 不打深层 plugins/WebGL/Canvas 指纹补丁；
- 不改 `XHCefResourceRequestHandler` 的 `Sec-Ch-Ua*` 头覆盖；
- 不动服务端/前端/agent 工具语义（第二问题的用户 tab 复用与 `web.search` 另案）。

## 六、待拍决定

无。已确认方向：UA/UA-CH 走 CDP 原生覆盖 + 删 JS UA-CH 补丁；ServiceWorker/iframe/窗口几何残差记录，不强行 workaround。

## 七、AGENTS.md 影响（实现完成后回填）

- 「macOS 浏览器（CEF）」段：UA-CH 由 CDP `Emulation.setUserAgentOverride` 原生接管（每个 browser 首次导航前），`CefDisguise.h` 不再 JS 改 `NavigatorUAData.prototype`；`window.chrome` / 窗口几何 / 媒体探针仍由 document-start JS 注入；ServiceWorker UA-CH 与 iframe outer 尺寸、窗口尺寸 getter 的 `toString` 可检测性为已知残差（`docs/bugs/080`）。
- 回归命令补充 `cef-regression.sh` 新增断言；若保留 `--cef-fingerprint-probe` 作为 Debug 探针，补一句入口说明。
