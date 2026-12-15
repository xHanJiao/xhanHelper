# 080 · CEF 的 UA-CH / Intl / window.chrome 残差

## 问题表现

`docs/bugs/079` 修完 UA 精简形态和 `Accept-Language` 后，CEF 仍有几处和同机真 Chrome 对不上，单独看都是小信号，合起来是自动化/非 Chrome 的特征：

| 项 | CEF 156（修复前） | 真 Chrome 158 |
|---|---|---|
| `Intl.DateTimeFormat().resolvedOptions().locale` | `en-US`（日期 `1/1/1970, 8:00:00 AM`） | `zh-CN` |
| `navigator.userAgentData.brands` 的 GREASE | `Not:A-Brand` / `99` | 158 是 `Not.A/Brand` / `24`；156 按算法应为 `Not:A-Brand` / `8` |
| `getHighEntropyValues().platformVersion` | `27.2.0` | `27.2.1` |
| `navigator.userAgentData` 形态 | plain object：`instanceof=false`、own 属性 5 个、brands 不冻结、`constructor.name=Object` | 原生实例：`instanceof=true`、own 0 个、brands 冻结、`NavigatorUAData` |
| `getHighEntropyValues([])` | `{}`（漏 low-entropy 三项） | 始终带 `brands/mobile/platform` |
| `window.chrome` | 原生对象 + 空 `runtime`；键序 `app,csi,loadTimes` | 无 `runtime`；键序 `loadTimes,csi,app` |

## 根因

1. **CEF 的 `CefSettings.locale` 默认是 `en-US`**，和 `accept_language_list` 是两套东西。只设后者，`navigator.language` 会变，但 WebKit/Intl 的默认 locale 仍是 en-US。老构建用 `--lang=zh-CN` 启动后 `Intl` 立刻变 `zh-CN`，证明这条可用。
2. **GREASE 被写成了常量**。Chromium 156 的 `components/embedder_support/user_agent_utils.cc` 是按 major 算的：品牌字符 `%11`、版本 `{"8","99","24"}` 取 `%3`、品牌表按 `%6` 洗牌。156 应是 `Not:A-Brand`/`8`（CEF 原生 worker 也报这个值），我们假对象却报 `99`。158 实测 `Not.A/Brand`/`24`、顺序 `[Chromium, GREASE, Google Chrome]`，与算法完全一致。
3. **`platformVersion` 被强行抹成 `.0`**。Chromium 的 `GetPlatformVersion()` 取完整 `major.minor.bugfix`，macOS 上是 `27.2.1`。
4. **UA-CH 整体替换成了 plain object**。`Navigator.prototype.userAgentData` 的 accessor 被 JS getter 覆盖后，原生实例的内部槽、原型、own 属性、constructor、`instanceof` 全丢了；`getHighEntropyValues` 还漏了真 Chrome 始终返回的 low-entropy 三项。CEF 本身有原生 `NavigatorUAData`（worker 里可见），原型的属性可重定义，应该保留原生实例、只补原型。
5. **`window.chrome` 整体替换实际没生效**。探针看到的是原生对象：`loadTimes`/`csi` 是 `[native code]`、`chrome.app.installState` 是原生函数；注入的假对象（`runningState` 字符串、缺 `installState`）从未出现。CEF 156 原生 chrome 已经和 Chrome 同形，只多一个空 `runtime`，键序也不同。整体替换反而会丢掉原生形态。

## 方案

- `CefDisguise.h::PreferredLocale()`：`NSLocale.preferredLanguages` 首选 → `languageCode` + `regionCode`（`zh-Hans-CN → zh-CN`），`AcceptLanguageList()` 基于它补基础语言。
- `CefBridge.mm` 设 `CefSettings.locale = PreferredLocale()`。
- `BrandList(bool full)` / `BrandsJson(bool full)`：按 Chromium 算法从 `CHROME_VERSION_MAJOR` 生成品牌/版本/顺序；`SecChUa()`、JS 的 `brands`、`fullVersionList` 共用。
- `PlatformVersion()` 用完整 `patchVersion`。
- UA-CH：不再定义 `Navigator.prototype.userAgentData`；保留原生 `NavigatorUAData` 实例，覆盖 `NavigatorUAData.prototype` 的 `brands/mobile/platform` getter（brands 冻结），重写 `getHighEntropyValues`（始终带 low-entropy 三项，补 `formFactors: ["Desktop"]`）。**`toJSON` 也必须覆盖**：Blink 的原生实现走 C++ 的 `brand_set_`，不读我们覆盖的 JS getter，不换会 `JSON.stringify(navigator.userAgentData)` 漏 Google Chrome。
- `window.chrome`：删除整段假对象，改成清理函数——删 `runtime` 和旧版 CEF 专属加密键，按 `loadTimes/csi/app` 重排；同步执行一次 + `queueMicrotask` + `setTimeout(0)` 三重兜底（真机上原生 chrome 的安装时机还没实测）。
- `cef-regression.sh` 增加断言：Intl locale、GREASE 品牌/版本/顺序（header + brands）、platformVersion、UA-CH 原生性/冻结/own/constructor、high-entropy 契约、chrome 键精确匹配。

## 回归 / 复发防线

- `scripts/cef-regression.sh` 每次升级 CEF / 改伪装后必跑；GREASE 和 platformVersion 的期望值都由脚本按算法/系统现算，不写死。
- 语言 / Intl 只能真机验；探针同时查主上下文和 worker 的 `langs` / `Intl`。
- `window.chrome` 清理时机是本批唯一可能多一次构建的点；同步 + `queueMicrotask` + `setTimeout(0)` 三重兜底仍失败时，下一步是更长延时或 CDP 注入。
- 未修（记录）：worker / ServiceWorker 的原生 UA-CH 仍只有 `Not:A-Brand/8 + Chromium/156`、高熵为空，和窗口假对象/请求头跨上下文不一致；要 CDP `Network.setUserAgentOverride` 或 CEF patch 才能根治。TLS/ALPS/ECH 指纹也未动。

## 追加（2026-11-30）：窗口尺寸暴露 webview

抖音仍然出验证码，继续对照发现一个比 UA-CH 更显眼的信号：

| 项 | CEF 嵌入视图（修复前） | 真 Chrome 正常窗口 |
|---|---|---|
| `window.outerWidth` | `0` | `1100`（= `innerWidth`） |
| `window.outerHeight` | `0` | `760`（= `innerHeight` + 87） |
| `window.screenX / screenY` | `0 / 0` | `200 / 140`（随窗口位置） |
| `window.screenLeft / screenTop` | `0 / 0` | 同上 |

`outerWidth/outerHeight = 0` 是典型的无头 / 嵌入 webview 检测项；ByteDance 的 `byted_acrawler` 会采集窗口尺寸。真 Chrome 在 macOS 上 `outerWidth - innerWidth = 0`、`outerHeight - innerHeight = 87`（tab strip + toolbar）。

修复（`CefDisguise.h::JavaScript`）：

- `outerWidth` → `innerWidth`；`outerHeight` → `min(innerHeight + 87, screen.height)`，且不低于 `innerHeight`（全屏/贴边时不能比屏幕还高）。
- `screenX/screenLeft` → `availLeft + availWidth * 5%`，再夹进 `[availLeft, availLeft + availWidth - outerWidth]`；`screenY/screenTop` 同理（上界只用当前屏的 `avail*`，不能再并 `screen.* - outer`，否则副屏在主屏右侧/下方时会把坐标夹回主屏）。
- 回归探针加 `dims` 断言：outer 非 0、不超屏幕、delta 为 `87` 或屏幕 clamp、screenX/Y 在可用区域内且不同时为原点、`screenLeft/Top` 与 `screenX/Y` 一致。

真机验证：`xcodebuild` 构建后 `scripts/cef-regression.sh` 全绿；探针 `dims` 实测 `inner [1100,720]`、`outer [1100,807]`、`screenX/Y [72,56]`、`chrome` 仍为 `loadTimes/csi/app`。

仍未解决：worker / ServiceWorker 的原生 UA-CH 仍缺 Google Chrome / 高熵，和窗口不一致；iframe 的 `outerWidth/Height` 仍取 iframe 自身 inner 尺寸（跨源读不到 top），screen getter 也不是 native 形态；如果抖音验证码还在，下一层是 CDP `Network.setUserAgentOverride`（带 `userAgentMetadata`）或 CEF patch。TLS/JA4 已实测与 Chrome 158 一致（`ja4=t13d1517h2_8daaf6152771_cb7bf5808d99`、Akamai/peetprint 同），可排除 TLS 层。

## 复测结果（2026-11-30）

清掉 CEF 里 `*douyin*` 的 cookie（74 行，操作时 app 未运行）后，用户复测抖音不再出验证码。

口径：当次运行的是 `/Applications/xhanHelper.app` 的 15:37 构建，二进制里没有 `NavigatorUAData` / `outerWidth` / `window.chrome` 这些新补丁标记，只有第一版 UA 的 `Not:A-Brand`；20:37 的新构建只过了 `cef-regression.sh` 53/53 和探针，**尚未在抖音上端到端复测**。所以这次结果至少证明清 cookie 有效（可能叠加了第一版 UA 补丁），不能作为 UA-CH / Intl / window.chrome / 窗口尺寸补丁的已验证证据。

## 追加（2026-12-15）：UA-CH 改 CDP 原生接管（第一版）

- **问题坐实**：CEF 156 + 真 Chrome 159 基线对照（本地 fixture：主 frame / 跨端口 iframe / Dedicated Worker / ServiceWorker / 请求头回显）显示：
  - 主世界 `NavigatorUAData.prototype` 的 `brands/mobile/platform` getter、`getHighEntropyValues`、`toJSON` 全是 JS 函数（`toString` 可检测，`getNative/valueNative=false`），真 Chrome 全为原生 `[native code]`；
  - Dedicated Worker 的 `navigator.userAgentData` 只有 `Chromium/156` + GREASE，缺 `Google Chrome/156`，`getHighEntropyValues` 高熵全空；
  - ServiceWorker 仍 Chromium-only、高熵为空，且 SW 内 fetch 请求头没有 `Sec-Ch-Ua`。
- **方案**：每个 CEF browser 创建后、首次导航提交前由浏览器进程用 CDP `Emulation.setUserAgentOverride` 原生接管 UA-CH：
  - `XHCefUserAgentOverrideParamsJSON()` 复用 `xhdisguise::UserAgent/BrandList/ChromeVersion/PlatformVersion/AcceptLanguageList` 生成 `userAgentMetadata`（`brands`/`fullVersionList`/`platformVersion`/`architecture=arm`/`bitness=64`/`model=""`/`mobile=false`/`wow64=false`/`formFactors=["Desktop"]`），不另写第二套品牌/版本算法；
  - 主 tab 路径严格串行：先建 `about:blank` → 初始空白加载结束 → 应用 override → 成功后 `LoadURL(目标)`，保证首屏（不 reload）即原生；override 失败 `NSLog("[cef] UA-CH override 失败: …")` 并继续加载，由探针/回归判红；
  - `CefDisguise.h::JavaScript()` 删除整段 `navigator.userAgentData` JS 补丁（原型 getter / `getHighEntropyValues` / `toJSON` / fallback）；保留 `window.chrome` 清理、窗口几何覆盖、媒体探针与 `XHCefResourceRequestHandler` 的 `Sec-Ch-Ua*` 头覆盖。
- **回归**：`scripts/cef-regression.sh` 新增主 frame UA-CH descriptor/`toString` 原生性断言、Worker `brands`/`fullVersionList`/`platformVersion`/`uaFullVersion` 一致断言；`--cef-probe` 探针已同步采集。探针数据（CEF 156）显示 `Emulation.setUserAgentOverride` 返回 ok，Worker 修好；主/iframe 删补丁后由回归守原生形态。
- **已知残差（记录不改）**：
  - ServiceWorker UA-CH 仍 Chromium-only，且 SW fetch 无 `Sec-Ch-Ua`（CDP override 不传播到 SW）；
  - `window.outerWidth/outerHeight/screenX/Y/screenLeft/Top` 仍由 JS 覆盖（getter 非原生，可被 `toString` 检测）；`Emulation.setDeviceMetricsOverride` 不提供原生 outer 尺寸替代；
  - 跨源 iframe 的 `outer` 尺寸/`screenX/Y` 仍按 iframe 自身算错；不伪装 `Function.prototype.toString`，不做 plugins/WebGL 等深层指纹。
  - 真机站点验证码频率需在 1+2+3 三个问题落地后复测，不承诺零验证码。
