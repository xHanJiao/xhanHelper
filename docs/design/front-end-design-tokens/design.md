# 前端设计 token 化 + 双端颜色对齐（macOS「云影」为基准）+ 小字清理

- 日期：2026-12-25
- 状态：已实施（2026-12-25），待代码评审与真机外观确认
- 分支：`feat/front-end-design-tokens`
- 估算（开工）：改动面 ~40 个前端文件 / 3 个待拍决定 · ~4–8h
- 估算（定稿）：10 面 / 3 缝（0 条需先建探针）/ 1 次 macOS 真机确认 / 0 个待拍决定 · ~10–16h

## 定锚

- **做什么**
  1. 建立一份共享颜色 token 源（`design-tokens/tokens.json`），生成 Web CSS/JS、macOS/iOS 资产与 Swift 类型化访问器；两端颜色（含背景「云影」）同源。
  2. Web 背景从自造的绿/橙光斑换成 macOS `AppBackdrop` 的「上蓝下米白 + 两个光晕」；清理 Web 硬编码颜色与组件/全局暗色覆写；静态启动壳、manifest 颜色同步；加门禁防回退。
  3. 清理面向用户页面里的说明性灰色小字（删除为主，必要信息折进标签/选项）。
- **不做什么**
  - 不做视觉改版：不改布局、字体、间距、圆角、材质/玻璃效果；不统一两端排版 token。
  - 不重命名现有 token（沿用 `appAccent` / `assistantText` / `--color-primary` 等名字，只补缺口）。
  - 不改后端、不动 Naive 的 `darkTheme` 体系、不做管理后台统计副标题改造。
  - iOS 资产随共享源更新，但 iOS 不单独真机验证（当前不维护）。
- **怎么算做完**
  - `make ci-frontend` 与 GitHub Actions frontend job 绿（新增 token 门禁 + 生成器 `--check` + 现有 `node --test` + `vite build`）。
  - 非生成/非测试区 hex/rgba 字面量归零（门禁豁免清单为空）；`.vue`/`.css` 内 `[data-theme="dark"]` 颜色覆写归零；Swift 裸 `Color("...")` 迁到类型化访问器且生成器校验通过。
  - headless 亮/暗截图确认：背景与 macOS `AppBackdrop` 同色系；删掉小字后页面无塌陷；启动壳色与页面衔接。
  - macOS 侧 `swiftc -typecheck` 通过；外观由用户 ⌘B 真机确认（唯一人工往返）。

## 现状与问题（证据）

两端各有一份手写颜色表：Web `front-end/src/style.css` 的 `:root{}/[data-theme="dark"]{}`，macOS/iOS 两套 `Assets.xcassets/*.colorset`。只有核心色值被刻意抄成一样，其余已漂移：

| 项 | Web | macOS | 结论 |
|---|---|---|---|
| 主强调/辅助/正文/用户文字/输入/工具/聊天底 | `--color-primary` 等 7 组 | `appAccent` 等同值 | 仅 macOS 同值；iOS `appAccent` 浅色是蓝 `#008DDA`、`surfaceInput` 浅色 `#F2EDE6`（macOS/Web `#F2F7F3`） |
| 聊天底浅层 | `--color-bg-page` 浅色 `#F7EEDD` | `chatBackgroundDeep` 浅色 `#EFE2C8` | 不一致 |
| 用户气泡底 | `--color-user-bubble` 浅 `rgba(42,127,88,.10)` / 深 `rgba(144,212,168,.12)` | `bubbleUserTint` 浅 `#7DB5A0@.10` / 深 `#92C8B4@.33` | 不一致 |
| 自绘气泡色 | 无 | `bubbleSelf` `#6CAA92`/`#3D5A4A` | 无任何 Swift 引用（死资产） |
| 背景底图 | `--app-bg-image`：米白底 + 左绿/右上橙/下绿径向光斑 | `AppBackdrop.swift`：上蓝 `#6398BD`→`#AFC7D6`→`#E5E7E2`→米白 `#F7EEDD`，右上白光晕 + 左下暖米白光晕，veil+frost | 两套设计语言 |
| 表面/边框/危险/警告 | Web 有 `--color-surface`、`--color-border`、`--color-danger` 等 | 资产无 | 单向缺口 |
| 资产目录 | — | macOS 12 个 colorset；iOS 9 个，**缺** `bubbleReply/bubbleSelf/bubbleTool`；`AccentColor` macOS `#7DB5A0`、iOS 蓝 | 两端资产自身不齐 |

硬编码与未执行：

- Web：`style.css` 之外 **32 个文件约 343 处** hex/rgb/rgba 字面量；`style.css` 自身还有 4 条阴影 rgba、2 处半透明白底、2 条 `[data-theme="dark"]` 覆写（`.icon-btn` / `.filter-chip`）；**15 个 `.vue` 文件 26 处**组件级 `[data-theme="dark"]` 颜色覆写（ChatView、DocumentReadView、ConversationSwitcher、PageHeader 等），token 形同虚设。
- Web 静态壳：`index.html` 手写 12 处启动色（`--boot-bg` = 旧 `--bottom-chrome`），`public/manifest.webmanifest` 的 `background_color/theme_color`，`public/splash/*.png` 22 张启动图都依赖旧底色。
- macOS/iOS：`Shared` 58 文件约 245 处 + `xHelper/App.swift`、`xHelperMac` 7 文件 64 处裸 `Color("...")`（共约 65 文件 309 处；`client/xHelper/scripts` 10 处不参与编译，不计）；另有约 109 处 `.white/.black`/`Color(hex:)`/`Color(red:)` 字面量（部分是有意的玻璃高光，部分是语义色），`AppBackdrop` 的渐变色标全写死在 Swift 里。
- 没有任何检查保证两端一致或组件不写死颜色；GitHub Actions 的 frontend job 直接跑 `npm test` + `npm run build`，不会经过 `make ci-frontend`。

小字问题（用户截图 + 扫）：面向用户页面有一批解释性灰字，很多是复述控件本身或导航/设备限制。典型：

- `MeView`：`已连接 · 本机`、`在设置中查看`、`仅桌面端`。
- `SettingsView`：`字号只作用于聊天气泡；文档阅读器的字号在阅读页单独调。`、`只影响语音回复的朗读；切换后下一句生效。`、近场档位两行长解释、PWA 安装步骤、`管理后台只在桌面端提供…`。
- `DocumentsView` / `ArtifactsView` 的 `filter-hint`（`单选` / `可多选，取交集`）、`FunctionMenu` 的 `管理后台仅桌面端显示`。

## 设计

### 1. 共享 token 源（唯一事实来源）

新增 `design-tokens/tokens.json`（手工维护，机器可读），消费端在条目上标明（`"consumer": "both" | "web" | "print"`，缺省 `both` = CSS+Swift 资产）：

```json
{
  "colors": {
    "appAccent": { "light": "#2F7D63", "dark": "#92C8B4" },
    "surface":   { "light": "#FFFFFF80", "dark": "#FFFFFF0F", "consumer": "web" },
    "bubbleUserTint": { "light": "#7DB5A01A", "dark": "#92C8B454", "consumer": "web" }
  },
  "backdrop": {
    "light": {
      "stops": [{ "at": 0, "color": "#6398BD" }, "…"],
      "cloud": { "color": "#FFFFFF", "opacity": 0.55, "center": [0.72, 0.12], "radiusRatio": 0.46 },
      "warm":  { "color": "#FBF5E7", "opacity": 0.25, "center": [0.24, 0.88], "radiusRatio": 0.52 },
      "veil":  { "color": "#F7EEDD", "opacity": 0.03 },
      "frost": { "color": "#FFFFFF", "opacity": 0.12 }
    },
    "dark": { "…": "AppBackdrop 深色定稿值：stops #1E3140→#293C48→#242829→#18181A；cloud .08 / warm .05 / veil .06 / frost .03" }
  },
  "shadows": { "light": { "sm": "0 1px 3px #3B2E1F0D", "…": "…" }, "dark": { "…": "…" } },
  "webOnly": {
    "pwaTopColor": { "light": "#…", "dark": "#…" },
    "bottomChrome": { "light": "#…", "dark": "#…" },
    "docAnnoFlash": { "light": "#CFE8DA", "dark": "#2E5749" },
    "boot": {
      "text":   { "light": "#3B2E1F80", "dark": "#FFFFFF8C" },
      "shadow": { "light": "0 12px 32px #2F7D632E", "dark": "0 12px 32px #00000059" }
    }
  },
  "print": { "text": "#111111", "muted": "#E0E0E0", "accent": "#6366F1" }
}
```

- `index.html` 的 12 处启动色全部有源可对：`html`/`--boot-bg`/`manifest background_color` ← `webOnly.bottomChrome`；`theme-color`/`manifest theme_color` ← `chatBackground`；`--boot-accent` ← `colors.appAccent`；`--boot-text`/`--boot-shadow` ← `webOnly.boot`。标记区间覆盖 `html`/`html[data-theme="dark"]` 的全部启动色。

- 颜色统一 sRGB `#RRGGBB` 或 `#RRGGBBAA`；`backdrop` 参数逐项照抄 `AppBackdrop.swift` 定稿值。
- **语义 token 清单**：两端已有色 + Web 现有语义色（`surface*`、`textSecondary/Muted`、`primaryHover/Soft`、`danger*`、`warning*`、`success*`、`border*`、overlay/scrim/borderSubtle/onAccent 等）全部进源；新增色先加源再引用，禁止组件自造。`consumer` 只给 Web 的色不写进 xcassets/Swift。
- **别名只定义一次**：等价名在生成器里映射（源里一份值）——`appAccent` → CSS `--app-accent`/`--color-primary`、资产 `appAccent` + `AccentColor`；`assistantText` → `--color-text`；`chatBackground` → `--color-bg`；`chatBackgroundDeep` → `--color-bg-page`；`surfaceInput` → `--color-input`（现有 `bubbleReply` 不再单独保留）；`bubbleTool` → `--color-tool`；`bubbleUserTint` → `--color-user-bubble`；`userText` → `--color-user-text`。
- 死资产清理：`bubbleSelf`、`bubbleReply`（与 `surfaceInput` 同值）、`bubbleUserTint` 在 Swift 无引用，从两端 xcassets 删除（`bubbleUserTint` 值留在源里只供 Web）；`bubbleTool` 仅预览使用，保留并标注 `both`。`AccentColor` 视为 `appAccent` 别名，两端统一（修正 iOS 蓝色 / macOS `#7DB5A0` 分叉）。
- 颜色以共享源为准：`--color-bg-page` 改取 `chatBackgroundDeep`、`--color-user-bubble` 改取 `bubbleUserTint`（浅/深观感有轻微变化，属对齐代价）。

### 2. 生成器与门禁

新增 `scripts/design-tokens.mjs`（Node，零依赖）：

- `--write` 产出：
  1. `front-end/src/styles/tokens.css`：`:root` 与 `[data-theme="dark"]` 的全部颜色/阴影/背景/`webOnly` 变量（`--app-veil`、`--app-frost` 各一层），并写入 `article.doc-body::highlight(doc-anno-flash)` 的明暗两条规则（`::highlight` 不支持 `var()`，由生成器按源输出，Vue 里不再手写）；带「generated, do not edit」头。
  2. `front-end/src/styles/tokens.js`：light/dark 颜色与 `PRINT` 色板映射（供 Canvas/Chart/`useExportPDF`）；不透明色保留 6 位 hex（`AdminView` 的 `color + '22'` 仍可用），带 alpha 的用 8 位 hex/rgba。
  3. 两端资产：`client/xHelper/xHelperMac/Assets.xcassets/<name>.colorset/Contents.json` 与 `client/xHelper/xHelper/Assets.xcassets/<name>.colorset/Contents.json`；**只写 `both`/未标 `web` 的 token**，覆盖已有、补齐 iOS 缺项、删除上述死资产文件；图片资源不动。
  4. `client/xHelper/xHelper/Shared/Views/DesignTokens.swift`：`enum XHColor { static let appAccent = Color("appAccent") … }`（只含消费资产的颜色）+ `enum XHBackdrop`（stops/光晕/veil/frost 的 Swift 常量/函数）。保留 `XHColor` 而不是依赖 Xcode 生成的 asset symbol：agent 用 `xcrun swiftc -typecheck` 自检时源集不含 Xcode DerivedData 里的生成符号文件，且 `XHColor` 是 Swift 侧统一封装；颜色名仍与资产一致。
  5. `front-end/index.html` 标记区间 `<!-- design-tokens:start/end -->` 内的 `theme-color` meta、启动壳 `--boot-*` 颜色，以及 `front-end/public/manifest.webmanifest` 的 `background_color/theme_color`：由生成器按源改写（避免启动壳/系统栏与页面不一致）。
- `--check`：内存生成并与所有产物逐文件比对（含 index.html/manifest），不一致则列过期文件并非零退出；同时校验 `Shared/**/*.swift`、`xHelper/App.swift`、`xHelperMac/**/*.swift` 中（剥注释后）不得再出现裸 `Color("...")`（跳过生成文件、`Tests/**`、`client/xHelper/scripts/**`）。
- 接入：`server/Makefile` 的 `ci-frontend` 加 `node ../scripts/design-tokens.mjs --check`；`.github/workflows/ci.yml` 的 frontend job 在 `npm test` 前加 `cd .. && node scripts/design-tokens.mjs --check`（或直接走 `make ci-frontend`）。pre-push 已走 `make ci-frontend`。
- `--check` 还校验 `index.html`/`manifest` 的颜色与 `webOnly`/共享源一致；`tokens.json` 是唯一手改入口。

### 3. Web 落地

- `style.css` 去掉手写颜色值：`main.js` 先 import `styles/tokens.css` 再 import `style.css`；颜色、阴影、背景、`webOnly` 变量全部来自生成文件；`style.css` 只留非颜色 token（radius/space/font/transition/safe-area/bottom-tabs）与布局样式。删掉 `style.css` 里两条 `[data-theme="dark"]` 覆写（`.icon-btn`/`.filter-chip`）和 `rgba(255,255,255,.24)` 半透明白底（收成 token `overlaySoft`）。
- **背景换「云影」**：`--app-bg-image` 用生成的 stop/光晕变量按 `AppBackdrop` 顺序重写：上→下 4 个渐变 stop + 右上白色光晕（半径 `46vmax`）+ 左下暖米白（`52vmax`）；`body::before` 与 `PageHeader` 的遮罩改成 `--app-veil` + `--app-frost` 两层（两处规则同改）。几何用视口 `vmax` 近似窗口 `max(w,h)`，颜色/位置/透明度与源一致。
- **PWA 顶/底色**：新背景落地后用 headless 实测取色（一次性，不进 CI）：先 `npm run build && npm run preview -- --port 4173`；亮色用 `"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new --screenshot=/tmp/light.png --window-size=1340,940 http://localhost:4173/`；深色用 CDP 设 `Emulation.setEmulatedMedia({ media: '', features: [{ name: 'prefers-color-scheme', value: 'dark' }] })` 后再截图（headless 默认不保证命中 dark 媒体查询，不能只靠命令行开关）；再用 `python3 -c "from PIL import Image; print(Image.open('/tmp/light.png').getpixel((670,4)), Image.open('/tmp/light.png').getpixel((670,930)))"` 取顶部/底部像素（深色同理），值写回 `tokens.json` 的 `webOnly`，再生成 `tokens.css`/`index.html`/`manifest`（`--check` 只管各产出与源一致，不重复取色）。
- **启动图**：`public/splash/` 22 张为静态 PNG，不在 `--check`；`--bottom-chrome` 定稿后按 `docs/design/pwa-offline-shell/design.md` 的 CDP 方法（逻辑尺寸×DPR、临时 `display:block` 显示启动壳）用新底色重生成浅/深各 11 张，列入验证清单。
- **清硬编码（32 文件 / ~343 处）**：按文件换 token/生成变量；优先 `WaitingAnimation`、`PromptXmlBlocks`、`useExportPDF`、`ChatView`、`PlanGraph`、`MessageDebugView`、`App.vue`、`ImageLightbox`。JS/Canvas/SVG/导出：能写 `var(--x)` 的写变量；需要具体色值的从 `tokens.js` 取（`utils/cssTokens` 只做取值与缺失时报错，不内置颜色）。`useExportPDF` 用独立的 `PRINT` 色板；`AdminView` 的 `color + '22'` 依赖不透明色 6 位 hex。
- **暗色覆写改法**：不是「多数直接删」。先把覆写里 token 外的语义中间色补进源（`onAccent`、`overlay*`、`scrim*`、`borderSubtle`、`framePaper`、`userBubbleBorder` 等），再逐条改成 token 引用（多数规则最终可删，但以观感不变为准）：`MessageBubble` 气泡边框、`ArtifactDetailView .frame`、`ConversationSwitcher` 面板、`PwaNotice`、`ChatView.chat-card/.seg.on`、`DocumentReadView` 等。
- **门禁测试**：新增 `front-end/src/utils/designTokens.test.js`（`node --test`）：
  - 扫描 `front-end/src` 下 `.vue/.css/.js`（排除生成文件 `styles/tokens.css`、`styles/tokens.js` 和 `**/*.test.js`）：不得出现 `#hex`、`rgb()/rgba()/hsl()/hsla()` 字面量。正则排除 HTML 数字实体（`&#9203;` 等，`(?<!&)#...`），不误伤 `ToolCallToast` 等；
  - 扫描 `.vue` 与 `.css`：不得出现 `[data-theme="dark"]` 选择器；
  - 豁免机制：测试内只允许带理由注释的显式逐文件/逐规则豁免；首轮豁免清单为空（`::highlight` 与打印色板已迁移到生成物）。
- 静态壳：`index.html` 标记区间与 `manifest.webmanifest` 由生成器维护（见上）；`--boot-bg` 等启动色跟随 `webOnly.bottomChrome`，`theme-color` 跟随 `chatBackground`。

### 4. macOS / 共享 Swift 侧接入

- 两端 `Assets.xcassets` 颜色资产由生成器维护：补齐 **iOS** 缺的 `bubbleTool`（预览用）；`bubbleReply` 不补（并入 `surfaceInput`）；`bubbleSelf`/`bubbleReply`/`bubbleUserTint` 死资产删除；`AccentColor` 统一到 `appAccent`；iOS `appAccent`/`surfaceInput` 随源改成与 Web/macOS 一致（iOS 当前不维护，不单独验证）。
- 约 65 个文件 309 处 `Color("name")`（Shared 58 文件约 245 处 + `xHelper/App.swift` 1 文件 + `xHelperMac` 6 文件，合计 7 文件约 64 处）替换为 `XHColor.name`；生成访问器仍解析同名 colorset，行为不变，拼写错误变编译错误。
- `AppBackdrop.swift` 的 stops/光晕/veil/frost 改读 `XHBackdrop` 生成常量，删除手写十六进制（外观值不变）。
- 语义色字面量清理：`MermaidDiagramInlineView`、`DocumentPDFExporter` 的明暗两套图配色、`InputBarButtons`、`AnnotationDrawer` 划线色（复用 `appAccent`）等改从 `XHColor`/`XHBackdrop` 取；`Mermaid/PDF` 独立渲染色板在共享源里显式建模（如 `mermaid.*`/`print.*`），不写死。纯材质高光 `Color.white.opacity(...)` / `.black.opacity(...)` 保留（物理叠层，不是色板 token）。`Test`/`scripts` 不参与替换。
- 验证边界：agent 只跑 `swiftc -typecheck` / `swift test`；外观由用户 ⌘B 真机确认（1 次往返）。

### 5. 小字清理

**判定标准**

- **删**：自明的导航/设备限制（`在设置中查看`、`仅桌面端`、`管理后台仅桌面端显示`）、重复状态（`已连接 · 本机`）、复述控件效果的说明（`只影响语音回复的朗读；切换后下一句生效。`）、操作步骤教程（PWA 安装）、长段档位解释（近场两行）。
- **折叠**：必须让用户在操作前知道的行为区别，写进标签或选项名，不再另起灰字。例：`字号` 标签改「聊天气泡字号」后删说明。
- **留**：不可逆/对外后果提示（分享 `链接 30 天内有效，过期后可重新分享`）、动态警告（`voiceNotice`，保留 `.note.warn` 样式）、状态/数据副行（KPI `kpi-sub`、`ImageCards.card-sub` 等）、手势操作提示（聊天的按住/上滑/松开发送提示、首次 PTT coach）、归档/后台空态说明。

**逐处清单（首轮）**

| 位置 | 处理 |
|---|---|
| `views/MeView.vue` `已连接 · 本机` / `在设置中查看` / `仅桌面端` | 删（含对应 `.sub`/`.row-meta` 规则） |
| `views/SettingsView.vue` 字号说明 | 标签改「聊天气泡字号」，删 `.note` 元素 |
| `views/SettingsView.vue` 语音后两条说明 + 近场长段 | 删文字；近场行标签改「近处声音过滤」，选项文案折进短限定：`关闭` / `宽松` / `标准·忽略远处` / `近场·只听近处`（移动端截图确认 320px 宽不溢出）；不再留单独灰字长段 |
| `views/SettingsView.vue` PWA 安装步骤 / 管理后台说明 | 删（手机安装入口由浏览器自带；管理后台入口本就不显示） |
| `views/SettingsView.vue` 的 `.note` 样式 | 只删普通 `.note` 说明样式；保留 `.note.warn` 给 `voiceNotice` 用 |
| `views/DocumentsView.vue` / `ArtifactsView.vue` `filter-hint` | 删（多选/单选行为由控件自显） |
| `components/FunctionMenu.vue` `管理后台仅桌面端显示` | 删 |
| `views/DocumentReadView.vue` `share-hint` | 留 |
| Chat PTT/上滑/按住提示、`ptt-coach` | 留（功能性操作提示） |
| `layouts/AppShell.vue` `admin-blocked` 空态说明、`SettingsView` 归档空态 | 留 |

实现时按同一标准把面向用户的其余 `.note`/`.sub`/`hint` 类说明扫一遍；管理后台数据副行不动。

## 影响面

- 新增：`design-tokens/tokens.json`、`scripts/design-tokens.mjs`、`front-end/src/styles/tokens.css`（生成）、`front-end/src/styles/tokens.js`（生成）、`front-end/src/utils/designTokens.test.js`、`client/xHelper/xHelper/Shared/Views/DesignTokens.swift`（生成）、`utils/cssTokens`（如需要）。
- 改：`front-end/src/style.css`、`front-end/src/main.js`、32 个前端硬编码文件 + 15 个暗色覆写文件、约 10 个面向用户页面/组件的小字；`front-end/index.html`、`front-end/public/manifest.webmanifest`、`front-end/public/splash/*`（22 张重生成）；`server/Makefile`、`.github/workflows/ci.yml`；Swift `AppBackdrop.swift` + 约 65 个裸 `Color("...")` 文件 + Mermaid/PDF/划线色等；两套 `Assets.xcassets`（生成并删 3 个死 colorset）。
- 不进 git：`.opencode/` 过程产物。
- 文档同步：若实现中调整既定取值，更新本文件尾部「后续变更」；release 收口按 `AGENTS.md` 处理（功能分支不改 AGENTS）。

## 测试与验证

- 自动化：
  - `node scripts/design-tokens.mjs --check`（生成物一致 + index/manifest 颜色 + Swift 裸 `Color("...")` 检查）。
  - `front-end/src/utils/designTokens.test.js`（硬编码/暗色覆写扫描）+ 现有 `npm test` + `vite build`（`make ci-frontend`）；GitHub Actions frontend job 也跑 `--check`。
  - `xcrun swiftc -typecheck`（macOS 真实设置，`-default-isolation MainActor -D DEBUG`，目标 macOS 26.3）；有纯逻辑进 `swift test` 则跑；iOS 不单独验。
- 视觉/人工：
  - headless Chrome 截图：`我的`、`设置`、聊天、文档列表、灵阅、图片、共享文档、管理后台错误态，亮/暗各一张；核对背景色系与 AppBackdrop 一致、文字/边框/气泡无异常、删小字后布局正常；设置页近场四个选项在 320px 宽下截图确认不溢出。
  - 启动壳与 splash：浅/深色启动壳截图背景 = 新 `--bottom-chrome`；22 张启动图重生成后抽看浅/深各一张与启动壳衔接。
  - macOS：用户 ⌘B 确认 `AppBackdrop` 渐变、`AccentColor`/按钮主色、气泡底色、Mermaid/PDF 导出配色、新增/删除 colorset 后无 `Color("...")` 解析成透明；未确认前不宣称 macOS 观感通过。
- 回滚：纯代码/资产/生成物改动，无数据迁移；`git revert` 即可。若背景/气泡观感不合意，改 `design-tokens/tokens.json` 重新生成。

## 风险

- **有意的观感变化**：Web 背景从暖绿/橙换成蓝→米白「云影」；Web `--color-bg-page`（浅色更偏米黄）、用户气泡底色；iOS `appAccent`/`surfaceInput` 从旧值改为共享值，macOS `AccentColor` 从 `#7DB5A0` 改为 `#2F7D63`（iOS 未验证）。
- Web 背景是 CSS 近似 macOS `AppBackdrop`（视口 `vmax` 对窗口 `max(w,h)`），极端比例下光晕大小略有差别；统一以参数为准，不追求逐像素。
- 静态启动壳/manifest 由生成器同步，但 22 张 splash 是静态二进制，改色后忘重生成会与启动壳有轻微色差（不入门禁，列验证清单）。
- macOS 外观 agent 验不了（需用户 ⌘B）；若真机发现新增 colorset 未被 actool 收录（表现为透明），重开 Xcode 工程/确认 xcassets 收录即可。
- 生成器是仓库级脚本：只做文本/JSON 读写与比对，不执行用户代码；`--check` 在 CI 与 pre-push 都接入后漏生成会红。

## 后续变更

- 2026-12-25（实现落地）：
  - 共享源新增 `modelDeep`（`#6B5CF2/#A194FF`）替换 `InputBarButtons` 原字面量；Mermaid/PDF 独立色板以 `palettes.diagramLight|diagramDark`、`print.*` 入源。
  - `XHPalette` 生成十六进制字符串，Swift 侧经 `BMColor(hex:)` 构造（`BMColor` 是 `NSColor`/`UIColor` 别名，不直接接收 SwiftUI `Color`）。
  - 启动色按 headless 实测回填 `webOnly.pwaTopColor = #9EBED5/#2C3D4A`、`bottomChrome = #F6F0E2/#232325`，22 张 splash 同步重生成（静态二进制，不入门禁）。
  - `DocumentsView` 修复原有缺失变量 `--color-text-tertiary` → `--color-text-muted`；设置页近场行允许换行（`.nearfield-row`），`FunctionMenu` 页脚仅留快捷键提示；删除无引用的 `.filter-hint` 规则。
  - UI 用例：未新增。macOS 可见变化仅为颜色渲染（`targets/xhan_helper/baseline/coverage.md` 明确截图/像素不在 harness 覆盖），小字清理仅 Web（harness 不覆盖 Web）；由 `designTokens.test.js`、`--check`、headless 截图与用户 ⌘B 覆盖。
  - 评审修订：`MeView` 行尾箭头恢复右贴；生成器严格校验 `consumer`/`webOnly`/`print`/`palettes`，`--write` 清理多余 colorset、`--check` 拒绝未登记 colorset（详见 `docs/code-review/front-end-design-tokens/2026-12-25.md`）。
- 影响文件：`design-tokens/tokens.json`、`scripts/design-tokens.mjs`、`front-end/src/**`、`front-end/public/splash/*`、`client/xHelper/**/Assets.xcassets`、`DesignTokens.swift`、`AppBackdrop.swift`、`server/Makefile`、`.github/workflows/ci.yml`。

## AGENTS.md 影响

- 本分支未改根 `AGENTS.md`；release 收口需补：`design-tokens/` 与 `scripts/design-tokens.mjs` 的共享源/生成器说明、`front-end/src/styles/` 生成物、`make ci-frontend` / GitHub Actions frontend job 的 `--check` 门禁、Web 禁裸色字面量与组件暗色覆写、Swift 统一用 `XHColor/XHBackdrop/XHPalette`（禁裸 `Color("...")`）。
