# 浏览器后台 UI 测试底座（P0a 探针 + P0b 方案）

- 日期：2026-12-02
- 状态：P0a 已实测；P0a.5（构建 / 多实例 / 锁）已验证；P0b（bridge + CEF CDP + 用例）已落地；
  P0c（macOS 原生 UI）已落地；P2（自起 worktree 后端）已落地；
  P3（覆盖补全 + 多实例自愈）已落地
- 估算（P0a 探针）：3 面 / 2 缝 / 1–2 次真机往返 / 1 个待拍决定 / 2–3 小时
- 估算（开工·多实例）：4 面 / 5 缝（2 需探针）/ 3 次真机往返 / 3 个待拍决定 · ~2.5–3.5 天
- 估算（定稿·多实例）：6 面 / 4 缝（1 需探针：构建缓存命中）/ 2 次真机往返 / 0 个待拍决定 · ~5–8h（P0b 另 ~1 天）
- 估算（P2 自起后端）：5 面 / 4 缝（2 需探针：随机端口自起、归属校验）/ 2 次真机往返 / 1 个待拍决定 · ~4–6h
- 关联：`docs/design/mac-apps/browser-host-parity/design.md`（浏览器宿主能力第一刀）

## 1. 要解决什么

给 xhanHelper 的 macOS 客户端做一套**不占用用户电脑**的 UI 测试：

- 测试在后台跑，用户同时刷视频/用别的 App；
- 不抢前台、不动鼠标键盘；
- 原生 SwiftUI 控件能点、能断言；CEF 网页走 CDP；
- 领域动作（开浏览器、切引擎、清数据）用一个小桥，不靠猜菜单；
- 测试清单/报告沿用离线 HTML；
- 3–4 个需求并行时，每个 worktree 一个实例，排队跑（不加硬件/云成本）。

## 2. P0a：双工具实测（2026-12-02）

### 环境

- M1 MacBook Air，8GB，macOS 27.2.1；测试对象是 Xcode 构建的 **Debug 实例**（PID 74136，窗口 1379×870），
  右栏浏览器打开知乎页；本机同时有一个 release 实例，探针用 `--pid` 精确选择 Debug。
- agent-desktop 1.4.0；Peekaboo 4.9.10（npm 安装；brew 因本机 GitHub 443 不通失败）。
- 宿主进程已有辅助功能/屏幕录制权限；屏幕保持唤醒，前台一直是 OpenCode。

### 探针

`client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py`（可复跑）。每个工具各点一次引擎切换
（新开一个目标引擎的 tab），验证状态后按坐标+标题只关掉这颗新 tab，记录前台 App、鼠标位置、
tab 数、截图、App 进程资源。原 tab 不动。

### 结果

| 项 | agent-desktop | Peekaboo |
|---|---|---|
| 读 AX 树 | ✅ 0.8s | ✅ 2.5–4.0s |
| 后台点引擎按钮 | ✅ `delivered_verified`，compat→cef | ✅ AXPress，compat→cef |
| 不抢前台 | ✅ OpenCode → OpenCode | ✅ OpenCode → OpenCode（元素点击和菜单都是） |
| 鼠标 | ✅ 完全没动 | ✅ 完全没动 |
| 关探针新建的 tab | ✅ 正常窗口内自己关；窄窗/边缘裁切时 Peekaboo 兜底（复测这次自己关成功） | ✅ 自己关掉 |
| 窗口截图 | ✅ 2972×1832 | ✅（`see --path`，不含 popup） |
| 打开 `⋯` 菜单 | ❌ `POLICY_DENIED`（headless 安全策略） | ✅ 后台打开（`screencapture -l` 截图里能看到菜单）；前台不变 |
| 后台键盘（Cmd+W / Escape） | ❌ 需要 `--headed` | ⚠️ 受快照/焦点前置条件限制，不作为主路径 |

App 侧资源（Debug 实例）：约 4–7 个进程，RSS 约 200–350 MB；单轮脚本约 15–25s。
Peekaboo 的 AX 遍历明显更慢（单次 2.5–4s），在 8GB 机器上不适合高频断言；
agent-desktop 的 snapshot 0.8s、click 0.6s。

### 结论（P0a）

1. **原生后台点击主用 agent-desktop**：更快、更轻、语义点击 `delivered_verified`，前台/鼠标不动。
2. **Peekaboo 是兜底，不是主链路**：它能按 AXPress 点中 agent 点不到的“被窗口裁掉的关闭按钮”，
   也能后台打开 `⋯` 菜单且不抢前台；但遍历慢、截图不含 popup，适合低频兜底。
3. **菜单能用 Peekaboo 测，但不作为断言主路径**：本轮 `screencapture -l` 证明菜单确实打开、
   前台仍是 OpenCode；agent 的 `menu/popover` surface 读不到这个 popup（info）。
   P0b 仍建议用 bridge 的 `state` 做菜单/面板断言，截图只作证据。
4. **CEF 仍走 CDP + Playwright**：探针不碰网页层；`remote_debugging_port` 留在 P0b。
5. **WK 不做 DOM 自动化**：未来会移除 WK。

## 3. P0b：落地范围

### 3.1 Debug-only bridge（唯一新增产品代码）

`XHTestBridge`，仅 `#if DEBUG` + 显式 `--test-bridge` 启动时开启：

- 只绑 `127.0.0.1`，token 文件 `0600`，空闲自动退出；
- 命令：`state` / `open_url` / `open_file` / `open_file_panel`（测试专用，打开原生文件面板）/
  `clear_data` / `set_engine` / `select_tab` / `resize_window` / `show_launch_tip`（测试专用，
  按需唤起启动小贴士卡）/ `logs` / `quit`；
- **不做任意 JS eval**，WK 不接；
- 菜单/对话框的状态用 `state` 读，不用原生工具去点。

### 3.2 CEF 调试端口

`CefBridge.mm` 在 `--test-cdp` 时设置 `remote_debugging_port`，只绑回环。
Playwright 用 `connect_over_cdp` 附着，必须用 `browser.contexts[0].pages[0]`，
不能 `new_page()`（会丢登录态/profile）。

### 3.3 原生层

- agent-desktop 作为主原生驱动；Peekaboo 仅在控件被窗口裁切/菜单实验时兜底。
  不写 AX 层、不做点击合成、不做截图管线。
- 关键控件补 `.accessibilityIdentifier`（引擎切换、overflow、首页、tab 关闭等），
  避免依赖「按位置找第二个地球仪」。
- 登录冷启动、TCC 弹窗留 L4 人工；文件面板（NSOpenPanel）在 focus 锁下自动跑。

### 3.4 断言与报告

- `client/xHelper/scripts/uitest/`：agent-desktop helper + bridge client + Playwright + pytest；
- 先写 5–8 条：后台开浏览器/切引擎、CEF 导航/点击/清 cookie、`open_file` 打开本地 PDF/HTML、`file:` 拦截、跑测试时前台不变；
- 报告沿用 `.opencode/html/...` 的离线 HTML（浅/深色、字号、勾选进度）。

### 3.5 实施记录（2026-12-03）

- **桥**：`Shared/Services/XHTestBridge.swift`（`#if DEBUG && os(macOS)`）。`--test-bridge` +
  测试实例才启动；`NWListener` 绑内核分配端口，端口/token 写
  `<dataRoot>/test-bridge.json`（创建即 0600，退出/空闲 30 分钟删除）。HTTP：
  `GET /health`、`GET /capabilities`、`POST /command`（Bearer token）。
- **命令**：`state`（含 `ui_ready` / `frontmost` / `mouse` / 窗口 / 侧栏 tabs / browser tabs /
  `default_engine` / `modal`）、`open_url`、`open_file`、`clear_data`（等两个内核清完才回）、
  `set_engine`（写站点偏好 + 新 tab 重开，与 UI 按钮同语义）、`select_tab`、
  `reset_engine_preferences` / `close_all_tabs`（测试隔离；有活动下载时 close_all_tabs
  返回 409，不会弹无人处理的确认 sheet）、`resize_window`、`show_launch_tip`（测试实例不自动
  弹启动小贴士，按需唤起指定条目）、`logs`、`quit`。
  **不提供 JS eval、shell**；`open_file` 是测试专用例外（只读、只接受存在的本地文件，
  仍可能经 CDP 读回内容；token + 回环 + 测试实例三重限制）。
- **领域接口**：`BrowserToolProvider` 文件尾的 DEBUG extension（tabs 快照 / openURL 返回 id /
  `clearBrowsingDataNow`），HTTP 层不碰 UI 内部状态。
- **CDP**：`CefBridge.mm` 在 `--test-cdp` + 测试实例时设 `settings.remote_debugging_port`
  （CEF 只绑回环）；`CefSettings` 是唯一开关，不依赖子进程继承 argv。
- **稳定标识**：地址栏 `browser.addressBar`、媒体面板
  `browser.mediaPanel`、收藏 `browser.bookmark`、首页/全部关闭/tab/tab 关闭
  `browser.home` / `browser.closeAll` / `browser.tab.<id>` / `browser.tab.close.<id>`。
  地址栏不再有换引擎按钮（2026-12-06 CEF only；引擎切换只走测试桥）。
- **用例**：`tests/xhan_helper/test_browser_bridge.py` 12 条（bridge 契约、CEF 开页、`open_file` HTML/PDF、
  `set_engine` 兼容兜底、select_tab、窗口缩放、clear_data、错误路径、401、token 文件权限、前台/鼠标不变）；
  `cef_check.cjs`（Playwright `connectOverCDP`：现存页面、标题、输入/点击、链接导航、
  bridge 同页、清 cookie）。
- **实测**（本机 8GB M1）：实例构建 8–19s；pytest **12 passed / 3.5s**；CDP 自检
  `PASS`（含 cookie 清理）。跑测试时前台是用户的 Chrome，鼠标坐标不变。
- **入口**：`run_uitest.sh <slug>` 一键 build+launch（`--bridge`）+ pytest + CDP + 离线报告，
  产物 `.opencode/html/uitest-p0b/<时间戳>-<slug>/`（不进 git）。
- **已知未纳入**：原生菜单仍用 P0a 的 Peekaboo 截图证据；WK `file:` 链接拦截不做 DOM 自动化；
  3–4 实例的 8GB 压测未做（`max_parallel=2` 仍是经验值）。

### 3.6 P0c 实施记录（2026-12-03）

- **原生驱动**：`native.py`（agent-desktop 主、Peekaboo 兜底）：按 instance.json 的 pid 选窗口，
  `list-windows` / `find --native-id` / `find --window-id` / `click` / `press`；Peekaboo 负责
  后台打开 SwiftUI Menu 和读菜单项。
- **稳定标识**：顶栏按钮 `topbar.<id>`（含 `topbar.overflow`）、tab 关闭 `browser.tab.close.<id>`；
  tab 标题 `browser.tab.<id>` 挂在 Text 上（挂整颗 chip 会盖掉子按钮的 identifier）。
- **focus 锁**：菜单/确认框/文件面板在 `locks.acquire("focus")` 下串行，进入前记前台，退出后
  `open -b` 还原；交互只走 AX/键盘，不动鼠标。
- **文件面板**：测试实例 `LocalPaths.testOpenDirectory = <dataRoot>/uitest-open`，面板默认打开
  这里；面板由 bridge 的 `open_file_panel` 打开（SwiftUI `⋯` Menu popup 对键盘/坐标都不稳定）。
  面板是 app-modal：打开期间 bridge 会被 `runModal` 阻塞，所以先激活实例再开面板，面板期间
  只用 agent-desktop 按窗口 id 找 `local.html` 并 AXOpen，面板关闭后才回桥断言；不碰系统
  「前往文件夹」sheet。
- **用例**：`tests/xhan_helper/test_native_ui.py` 11 条（标识、默认 CEF 且地址栏无换内核、后台关 tab、`⋯`
  菜单、清数据确认框、打开文件面板、页面全屏进/退、发送历史召回、红/黄/绿窗控；两条全屏
  只在 `--regress`）。
- **实测**：`run_uitest.sh uitest-probe` 18 passed（约 50s）+ CDP PASS；后台用例前台/鼠标不变，
  focus 用例结束后前台恢复；实例/后端/CEF Helper/桥清单全部清理。
- **已知**：focus 用例会短暂抢前台（键盘/AX 交互，不动鼠标）；菜单项断言依赖 Peekaboo
  （agent-desktop 读不到该 popup）；tab 选择仍走 bridge（原生只补了关闭按钮的稳定标识）。

## 4. 多实例与并行测试（2026-12-03 定稿）

目标：同一台 8GB M1 上，3–4 个 worktree 的 UI 测试排队跑，用户照常用电脑；不增加硬件/云成本。
已拍：允许 agent 跑 `xcodebuild`；3–4 个重测试接受排队；菜单/对话框在 focus 锁下自动跑。
2026-12-11 起另有单 worktree 内的并行门（资源类协调器，见 §13），两者共用锁与隔离约定。

### 4.1 构建：每个 worktree 一份可复用构建

问题（实测）：agent 用临时 DerivedData → 每次重跑 Vite/Go、重拷 327MB CEF；SwiftPM 每次解析依赖
（本机 GitHub 443 不通，`xcodebuild -list` 直接因 `networkimage` 解析失败而退出）。

约定：

1. **DerivedData 不另起**：agent 不传 `-derivedDataPath`、不 `clean`，用 Xcode 默认按工程路径
   分出来的那份；与用户 ⌘B 共用缓存和 app 路径。首次冷构建躲不掉，之后增量接近 Xcode。
2. **SwiftPM 共享缓存**：`~/Library/Caches/xhanHelper-uitest/SourcePackages`（从已有 DerivedData
   复制一次，约 673MB）；构建加 `-disableAutomaticPackageResolution -clonedSourcePackagesDirPath <该目录>`，
   完全离线。构建串行，不并发写这份缓存。
3. **后端产物缓存**：`server/dist/xhan-helper`（49MB，内嵌前端）+ `conf/` 按 `server/` + `front-end/`
   的内容哈希缓存。命中时 `SKIP_BUNDLE_BACKEND=1` 构建，再把缓存的二进制/配置拷进 app 并 ad-hoc 签名；
   未命中才跑 Vite + Go（需要 `front-end/node_modules`，用主工作区的软链或 `npm ci`）。
4. **CEF**：共享 `~/Library/Caches/xhanHelper-cef`（已有），装进新 app 只是本地拷贝；wrapper 只编译一次。
5. **构建锁**：`build` 全局锁串行；agent 构建期间用户不要在同一 worktree ⌘B（同一份 build database 会争锁）。

完成后 `instance.json` 记录：slug、worktree、commit、app 路径、bundle id、端口、数据根、CDP 端口。
源码/commit 未变直接复用 app。

**实测（本机 8GB M1，2026-12-03）**：新增 worktree 冷 DerivedData **89s**（含 CEF 本地安装）；
no-op **7s**；改 1 个 Swift 文件 **21–26s**；改 `.mm` **12s**；后端打包 + 重签 **10s**。
后端二进制拷进 app 会破坏签名，必须重签整个 app（`build_instance.sh` 已做）。

### 4.2 实例隔离：一个 worktree = 一个实例

- **bundle id**：Debug 改为 `xhanx.cn.xHelperMac.dev$(XHAN_BUNDLE_SUFFIX)`，后缀来自 gitignored
  `Local.xcconfig`（`#include?` 可选 override）；`build_instance.sh` 临时写该 override，退出时还原
  （含失败 / Ctrl-C），避免后续 Xcode Debug 构建误用测试实例；Release 不变。偏好/窗口 frame/LaunchServices 天然隔离。
- **运行期 slug**：`#if DEBUG` 下从 bundle id 后缀取，`--test-instance <slug>` 可覆盖；Release 忽略。
- **数据根**：`xhanHelper-dev-<slug>`，端口 `18924 + hash(slug) % 50`（占用则 +1 重试），
  CEF cache 在 `<dataRoot>/CEF`，CDP 端口同法派生。
- **Go 后端**：沿用现有「非空才覆盖」风格加 `XHAN_LOCAL_DATA_ROOT`（派生 `xhan_helper.db` + `images/`）/ `XHAN_LOCAL_PORT`；
  `AssertLocalEnv` 放宽为 `xhanHelper-dev` 或 `xhanHelper-dev-<slug>`（仍要求 image_dir 同根、
  token 前缀 `dev:`），prod 路径照旧拒绝。
- **Keychain 不隔离**（service 固定）：测试实例不读用户密钥；浏览器用例不需要后端。
  需要后端的用例走测试专用 env 注入（P0b 再定）。
- **App 自己的 Keychain**：测试实例 token / 密钥不读 Keychain（固定测试值 / env 注入），
  避免换 bundle id 后的 ACL 授权弹窗；正常 dev/prod 路径不变。
- **CEF 的 Keychain**：CEF OSCrypt 会读用户 Keychain 的「Chromium Safe Storage」，换 bundle id
  （签名变）后每次弹系统授权框并抢前台。测试实例在 `CefBridge.mm` 的 `MakeMainArgs` 里追加
  `--use-mock-keychain`（按 `XHAN_UITEST_SLUG` 注入），不再弹。
- **强制本地后端**：测试实例 `LocalBackendManager.isActive` 恒为 true，绝不连 dev `:8080` / prod。
- **TCC 不是缝**：辅助功能/屏幕录制权限属于**驱动工具**（agent-desktop/Peekaboo），与目标 App 的
  bundle id 无关；实例改 bundle id 不需要重新授权。
- 所有实例都在 Application Support 下、名字带 `-dev`；prod 库（`xhanHelper/`）不在派生范围内。

### 4.3 队列与锁

跨 worktree 的锁放 `~/Library/Caches/xhanHelper-uitest/locks/`，用 Python `filelock`；不写自研调度器。

| 锁 | 粒度 | 规则 |
|---|---|---|
| `build` | 全局 | xcodebuild 串行 |
| `instance:<slug>` | 实例 | 一个 App 同时只跑一套用例 |
| `focus` | 全局 | 菜单/对话框/文件面板/`--foreground` 串行；进入前记前台 App，退出后还回去 |
| `mouse` | 全局 | 只给拖拽/hover；Peekaboo 与 agent-desktop 混用时必须持有 |

- 并发上限 `max_parallel=2`（8GB 实测值），用 N 个锁文件实现计数信号量；内存低于阈值时不再取任务。
- agent-desktop 自带跨进程 interaction lock，原生点击本身会串行；并行收益主要在 CDP/等待/断言。
  Peekaboo 不共享该锁，只能兜底。
- 3–4 个重测试全部排队；顺序：后台用例先跑，focus 用例集中串行跑。
- 启动：`open -n -a <worktree 的 .app> --args --test-instance <slug>`；探针用 `--pid`，
  agent 用 `--session <slug>`，Playwright 按 CDP 端口附着。
- 实现：`client/xHelper/scripts/uitest/drivers/locks.py`（stdlib `fcntl`，无第三方依赖；
  `run <name> -- cmd` / `sem <n> -- cmd` / `self-test`）。

### 4.4 测试代码库形态与 adapter 协议

先放仓库内（`client/xHelper/scripts/uitest/`）；**未来整套套件搬独立仓库**，宿主仓库只留
`run_uitest.sh` 验收门与后端准备。2026-12-10 已按这个边界整理：

```
uitest/
├── run_uitest.sh          # 宿主侧验收门（CI/构建/起后端），不随套件搬走
├── protocol/              # 协议版本 + 信封校验（无 App 特征）
├── drivers/               # native / bridge / api / locks / artifacts / report / catalog
├── targets/xhan_helper/   # App 特征唯一来源：常量、build_instance、dev_auth、seed、
│                          #   fake_ark、probe_background、dock_items.swift、cef_*.cjs、baseline/
├── tests/xhan_helper/     # 本 App 的用例
└── CASES.md               # 从 docstring 生成的人话目录（manifest 校验新鲜度）
```

边界规则：

- `drivers/`、`protocol/` 不出现 App 名 / bundle id / 固定路径 / 端口，全部由 target 注入；
- 用例只依赖 drivers/protocol + fixture，不直接碰 App 常量；
- 基线（ax/suite/layout-bugs/api-shapes）跟 target 走；
- 已知例外：`drivers/native.py` 保留平台级菜单/控件文案（「更多」「打开」「取消」等）与
  AX identifier；`drivers/report.py` 保留本套件的「未覆盖/手工项」说明。App 名、bundle id、
  数据根、端口仍只允许出现在 targets。
- 未来搬出时整个 `uitest/`（除 `run_uitest.sh`）进新仓库，补
  `uitest run --app <路径> --server <url>` 的无构建模式；届时再选 submodule 或 pip 分发。

App 只需要遵守很小的 adapter 契约，不需要实现点击/截图/AX 遍历：

1. **Debug-only bridge**：`state` / `open_url` / `open_file` / `open_file_panel` / `clear_data` /
   `set_engine` / `select_tab` / `reset_engine_preferences` / `close_all_tabs` / `resize_window` /
   `reload_conversation`（等价 scene 激活刷新）/ `show_launch_tip` / `logs` / `quit`；`/capabilities` 返回协议版本与命令列表；
2. **稳定标识**：关键控件有 `.accessibilityIdentifier`，tab/面板有稳定 id；
3. **测试模式开关**：CEF 开 `remote_debugging_port`；bridge 只绑 `127.0.0.1` + token。

原则：

- 协议只表达**领域意图 + 状态**（`set_engine("compat")`、`select_tab(id)`），不表达坐标；
- 能力分级：零适配 App 仍可用原生 AX + CDP 测；接了 adapter 才有领域命令与可靠 tab 身份；
- 传输用现成的：CDP 走 Playwright，原生走 agent-desktop JSON，adapter 走 HTTP/JSON（或 MCP）；
- 安全：Debug-only、回环、token 0600、无任意 JS eval、无 shell、不写 prod 库；
- 出现第二个 App 再抽独立包/仓库，并对齐 W3C WebDriver / MCP 的形态，不另造标准。

## 5. 安全边界

- bridge 默认关闭；只在本机回环；token 不进日志/报告；
- 测试只碰 dev 沙盒数据（`xhanHelper-dev*` 实例根）；不写 prod 库；
- 不改用户站点偏好（P0a 探针已做快照/恢复；P0b 的 `set_engine` 由 bridge 自己管）；
- 不启动/杀死用户的 App；不弹系统权限对话框。

## 6. 未验 / 风险

- Peekaboo 首轮「click 成功但没执行」已定位到脚本自身的状态解析 bug（兼容 help 含「主引擎」），
  修复后需复跑确认；在复跑前不采用它做主链路。
- Peekaboo 菜单是否必然抢前台，仍待一次「用户完全不动电脑」的复核；即使不抢，
  它的速度也不适合高频断言。
- agent-desktop 是 computer-use 工具而非测试框架，行为可能随版本变；锁版本并保留
  headed 兜底。
- 8GB 机器上不要同时开 Xcode + 多条重负载测试线；`max_parallel=2` 是实测上限，不是保守值。
- 构建缓存依赖内容哈希：`bundle-backend.sh` 不声明输入依赖（`alwaysOutOfDate`），
  缓存 key 必须覆盖 `server/` + `front-end/`（排除 `node_modules`/`dist`/`data`/`logs`），
  否则会复用过期后端。
- 多 worktree 的 `Local.xcconfig` 是 gitignored 的本机文件：新 worktree 首次构建前必须生成，
  否则 bundle id 退回默认值（多个实例会共享偏好）。
- Keychain ACL 与 bundle id 绑定：测试实例若读用户密钥可能弹授权；浏览器用例不触发，
  需要后端的用例 P0b 再定注入方式。
- `open -g` 启动的 SwiftUI App 不建窗口；测试必须正常 `open` 再还原前台（`build_instance.sh`
  已做，用户会看到一次前台闪烁）。
- CEF 面板刚打开后 agent-desktop 的全局窗口清单可能短暂 `TIMEOUT`
  （`global_window_inventory_unstable`），等 2–3s 重试一次。
- 实例端口是「hash 槽位 + 首次空闲」：上一个实例没退净时会顺延，`instance.json` 的 port
  以启动后从后端进程回填的值为准。
- P0c 的 focus 用例（清数据确认框 / 文件面板）会短暂抢前台（键盘/AX 交互，不动鼠标）；
  后台用例（引擎切换 / 关 tab / `⋯` 菜单）仍不抢前台、不动鼠标。tab 选择仍走 bridge，
  原生只补了关闭按钮的稳定标识。

## 7. 后续变更

- 2026-12-12（窗口缩放崩溃修复）：产品侧把最小宽落
  `WindowMinWidthStore` / `setFrame` 延后到下一次主线程 runloop，避免
  `NSHostingView.updateConstraints` 里改 view graph 触发 AppKit 的约束更新重入
  （根因与证据见 `docs/bugs/093-macos-window-resize-constraint-crash.md`）。
  新增 `test_07b_resize_across_topbar_threshold`（slow + regress）：CEF tab 下
  1377↔1100 连续缩放 100 次，并断言两档 `min_width` 确实不同。
  影响文件：`client/xHelper/xHelper/Shared/Views/ContentView.swift`、
  `tests/xhan_helper/test_browser_bridge.py`、`suite.json`、`CASES.md`、
  `README.md`、`uitest-explained.md`、本文件。

- 2026-12-12（timeout 安全网）：单测超时改用 `pytest-timeout==2.4.0`（用户级安装，和 pytest
  同一方式）。`pytest.ini` 默认 180s；`--regress` / `--deep` / `--targeted` / `--ship` /
  `--intrusive` 300s（`XHAN_UITEST_TEST_TIMEOUT` 可覆盖）。超时按失败算、不重跑，JUnit 保留 `<failure>`，
  报告加 timeout 卡片与 `⏱` 行标记。
  `faulthandler_timeout` 比超时早 10s dump 所有线程栈（插件 signal 法只 dump 其他线程）。
  作业级 30 分钟硬上限（`--job-timeout`，默认 1800s）：协调器 SIGTERM→SIGKILL 整个进程组，
  覆盖插件管不了的 C 层/测试外卡死；作业超时 rc=1、不重跑。`run_uitest.sh` 缺插件直接报错
  并给安装命令。契约测试钉住 `Failed: Timeout (>Ns) from pytest-timeout.` 消息（setup/teardown
  的真实形态是 `failed on setup with "..."`）；pytest 级 timeout 同样不重跑，API worker 的
  超时按 `_spawn` 时刻的剩余预算计算。真实单条 `--timeout=1` 强制超时已验证报告/失败现场；
  最终 3 slot fast 全绿（199 条，234s，0 重跑）。
  影响文件：`pytest.ini`、`run_uitest.sh`、`drivers/coordinator.py`、`drivers/report.py`、
  `tests/xhan_helper/test_coordinator.py`、`targets/xhan_helper/baseline/suite.json`、
  `CASES.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-12（`test_new_tab_tile_navigates` flake）：起始页 tile 来自历史 store，
  `wait_tab_loaded` 只代表页面加载完，不代表历史已落库；改为先等
  `browser_data()["history"]` 出现该 URL，再 `close_all_tabs`。影响文件：
  `tests/xhan_helper/test_browser_surfaces.py`、本文件。

- 2026-12-12（flaky 口径：重跑通过算失败）：并行门不再用重跑结果替换第一次失败。
  首跑失败 + 重跑通过 → `flaky`（仍 `failed`，门保持红），JUnit 保留第一次 `<failure>`，
  重跑状态/详情写 `<system-out>`；首跑失败 + 重跑仍失败 → `failed`，报告同时展示两次。
  `JobResult.flaky` 单独计数，gate 标签与报告卡片都标「flaky 算失败」。首轮 3 slot fast
  实测抓到 `test_bug_033_window_min_width` 首跑读到旧布局、重跑过；已改为
  `_wait_layout_stable`（窗口尺寸 + 探针连续 3 次读数一致）后再断言，3 slot 连跑 4 次全绿。
  影响文件：
  `drivers/coordinator.py`、`drivers/report.py`、`tests/xhan_helper/test_coordinator.py`、
  `tests/xhan_helper/test_layout.py`、`targets/xhan_helper/baseline/suite.json`、`CASES.md`、
  `README.md`、`uitest-explained.md`、本文件。

- 2026-12-12（拖拽极限 + 评审 P1）：新增 `test_bug_033_window_min_width_by_drag`
  （侧栏开/关参数化，真实拖窗口右边缘，断言 `content_width` 停在 `min_width`）与
  `test_bug_resize_seam_drag_limits`（分隔线拖到 424 下限 / 有效上限，继续拖不再增长）。
  窗口边框拖拽不能用 agent-desktop（不触发缩放），改用 Peekaboo drag。评审 P1：
  `test_journey_06_card_size_uniform` 补 `intrusive` 标记并包 `focus()`；完整门带 pytest
  过滤参数时 `gate.json` 记 `partial=1`、报告标题/UI 行标「非完整门」（协调器分片不标）。
  套件 246（fast 191 / ship 194 / deep 55 / intrusive 43 / regress 246）。
  影响文件：`tests/xhan_helper/test_layout.py`、`test_journeys.py`、`run_uitest.sh`、
  `drivers/report.py`、`suite.json`、`CASES.md`、`README.md`、本文件。

- 2026-12-12（`test_native_02` 关后台 tab flake）：桥的 `close_all_tabs` 只关浏览器/工具页，
  前面面板用例留下的面板 tab 把新开 tab 挤出 424pt 可视区，关闭按钮 AX 判 offscreen、点不到；
  重跑是新进程所以必过。用例开跑前改走 UI「全部关闭」清场。顺带修 tab 条不跟激活项：
  `ScrollViewReader.scrollTo` 与 tab 插入同帧调用会落空，改成等 50ms 布局完成再滚。
  影响文件：`RightSidebarTabStrip.swift`、`tests/xhan_helper/test_native_ui.py`。

- 2026-12-12（deep 第二轮排障）：`test_document_pagination_loads_more` 用完搜索没清空，
  搜索词存在共享 `DocumentViewModel` 里（关 tab 不清），把后续用种子数据新建文档的
  `test_narrow_long_title_large_font_no_overflow` / `test_scale_documents_100` /
  `test_theme_screens_render` 过滤掉，首跑必挂、重跑（新进程）才过。用例尾部补
  `_clear_search` + 等列表首行恢复。影响文件：`tests/xhan_helper/test_documents.py`。

- 2026-12-12（分层门：fast / deep / 夜间入口）：日常改跑 `run_parallel.sh --fast`
  （非侵入、非 slow，`uitest.json` 的 `fast_app_slots=2`，目标 6 分钟内），只跑侵入用
  `--intrusive`（当前 43 条独占），fast 的差集（侵入 + slow）用 `--deep`，完整 `--regress`
  只在发布/B10 前跑。新增 `run_nightly.sh`：睡前手动触发，等电脑空闲 5 分钟后，按当天
  `--fast` 标记（同源码且 rc=0）选 `--deep`，否则跑 `--regress`；fast 红则跳过。
  `test_scale.py` 3 条、`test_panel_states.py` 8 条、`test_theme_screens_render`、
  `test_journey_05_bill_and_memory_cards`、`test_images_source_filter` 打 `slow`，
  fast 不跑、regress/deep 保留。套件 246（208 个测试函数）：fast 191（181 app + 10 API/meta）、
  deep 55（43 侵入 + 14 slow，重叠 2 条去重）、intrusive 43、regress 246。
  影响文件：`drivers/coordinator.py`、`drivers/settings.py`、`drivers/nightly.py`、
  `drivers/catalog.py`、`drivers/user_idle.py`、`run_parallel.sh`、`run_nightly.sh`、
  `uitest.json`、`pytest.ini`、`tests/xhan_helper/{test_scale,test_panel_states,test_visual,test_coordinator,test_nightly}.py`、
  `suite.json`、`CASES.md`、`README.md`、`uitest-explained.md`、本文件、`ui-coverage-roadmap.md`。

- 2026-12-12（B7–B9 破坏性操作 / 设置 / a11y / 视觉 / 大数据 / 会话安全）：新增
  `test_destructive.py` 4 条（文档/灵阅/书架卡片菜单删除、被引用图删除确认）、
  `test_settings.py` 3 条（顶栏深浅色、设置页外观持久化、Cmd+=/Cmd+- 字号）、
  `test_a11y.py` 4 条（关键图标 label、灯箱/确认框 Esc、70%/150% 字号不裁切）、
  `test_visual.py` 2 条（浅/深色首页/聊天/文档列表截图留证、窄窗+超长标题+150% 字号不溢出）、
  `test_scale.py` 3 条（100 文档/账单/图片首屏与滚动追加去重）、
  `test_session.py` 2 条（列表 500 错误态且草稿保留、私有图片公开 URL 404/私有接口 401）。
  同时修复 7 条既有侵入失败：设置窗关闭按 `visible=false` 判定；`panel_window()` 过滤
  隐藏/不可访问窗口（不再把设置窗当文件面板）；关窗/最小化按 `visible` 判并等 Dock
  唤回到可见；`test_deep_05` 的 2 秒 toast 断言改成稳定效果（引导关闭 + seen + 空态）。
  滚动统一改 AX 语义滚动（`find --role scrollarea` 多候选 + Scroll），不再依赖物理滚轮/PiP；
  图片分页/账单分页因此转入安全档。菜单/确认框失败会兜底关闭，不再泄漏给下一条。
  套件 234 / 安全档 162 / `--ship` 185 / `--regress` 234，侵入 39。实测：`--safe` 两 slot
  235s / 238s（safe-0 一条布局探针晚一拍，修复后无需重跑）；`--ship` 与两次 `--regress`
  见 13.4。影响文件：
  `drivers/native.py`、`tests/xhan_helper/{test_destructive,test_settings,test_a11y,test_visual,test_scale,test_session,test_deep_probe,test_native_ui,test_layout,test_images,test_bills,test_documents,test_artifacts}.py`、
  `suite.json`、`CASES.md`、`coverage.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-12（B6 浏览器真实界面）：新增 `test_browser_surfaces.py` 6 条（起始页标题 + ≥4 快捷站、
  访问过的 host 成 tile 且点 tile 发起到该 host 的导航、地址栏建议 ↓+Enter、收藏栏/收藏夹面板增删、
  历史清空、下载面板空态/记录行）。起始页是 CEF 的 data: 文档，DOM 断言走
  `targets/xhan_helper/cef_start_page.cjs`（Playwright CDP，只认现存页面）；原生控件补了
  `browser.suggestions` / `browser.bookmarksBar` / `browser.bookmarkBar.item.<id>` /
  `bookmark.row|delete.<id>` / `history.row|clear` / `downloads.row` 等 identifier；
  测试桥新增只读 `browser_data`（bookmarks/history/downloads/收藏栏显隐），仍不做 JS eval。
  点 tile 后 CEF 会导航到 `https://<host>`；测试环境没有 443 的 TLS 服务，落错误页，
  因此断言 tab 标题变成目标 host（仍停起始页时标题是「新标签页」），不断 URL。
  套件 216 / 安全档 158 / `--ship` 178 / `--regress` 216，侵入 31。实测 `--safe` 158 全绿
  （204s / 208s）；`--ship` 178 条中安全档 158 全绿、B6 新增 6 条（含 1 条侵入）全过，
  7 条原有侵入用例失败（设置窗/文件面板/滚动等，失败现场测试窗口全部 `visible:false`，
  环境原因，与 B5 同组）。影响文件：
  `xHelper/Shared/Views/{BrowserTabView,BookmarksBarView,BookmarkPanelView,HistoryPanelView,DownloadHistoryPanelView}.swift`、
  `xHelper/Shared/Services/XHTestBridge.swift`、`drivers/bridge_client.py`、
  `targets/xhan_helper/{config.py,cef_start_page.cjs}`、`tests/xhan_helper/{test_browser_surfaces,test_browser_bridge}.py`、
  `suite.json`、`CASES.md`、`coverage.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-11（B5 输入栏 + 会话）：输入栏补 5 条（完全信任确认框、无痕待生效开关、附件托盘清空后
  发送禁用、空输入发送禁用、Enter 发送 / Shift+Enter 换行），会话新增 `test_conversations.py`
  5 条（下拉切换、`+` 新建、API 改名后刷新、悬停归档、⌘N）。产品代码只补了附件托盘「清空全部」
  的 `chat.attachments.clear` identifier 与测试桥 `refresh_conversations`（下拉重载）；测试驱动补
  `click_ref/click_button(_retry)` 的 `headed`、`hover_native`。实测 agent-desktop 的交互策略
  拒绝 headless 点击 popover 行（`POLICY_DENIED: popover_command`），所以点下拉行/悬停归档走
  `--headed` 并标 `intrusive`，`--ship` 时电脑空闲才跑。套件 210 / 安全档 153 / `--ship` 172 /
  `--regress` 210，侵入 30。实测 `--safe` 153 全绿（154s / 167s）；`--ship` 安全档全绿、
  新增 5 条侵入用例全过，7 条原有侵入用例失败（后台设置/文件面板窗口未暴露给 AX，与本批无关）。
  影响文件：
  `xHelper/Shared/{Views/AttachmentViews.swift,Services/XHTestBridge.swift}`、
  `drivers/{native,bridge_client}.py`、`tests/xhan_helper/{test_input_bar,test_conversations}.py`、
  `suite.json`、`CASES.md`、`coverage.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-11（构建产物复用：base slug 固定 + showBuildSettings 缓存）：实测同一份代码重跑
  xcodebuild 是 no-op（产物 mtime/哈希不变），时间花在「跑一遍确认」与「并行门每次换新
  slug → 重写 Info.plist + 重签整个 app」。并行门的基准 app 改用按 worktree 固定的
  `uitest-base-<hash>` slug（slot 仍每次运行独立），同一份代码的第二次构建不再重签；
  `build_instance.sh` 把 `TARGET_BUILD_DIR` / `WRAPPER_NAME` 缓存到
  `~/Library/Caches/xhanHelper-uitest/settings`（键 = 工程路径 + `project.pbxproj`，产物
  不存在自动回查），省掉第二次 xcodebuild 启动（约 4s）。实测同一份代码第二次 base 构建
  30s → 16–19s；`--safe` 148 条全绿（238s / 238s）。新增 `test_build_settings.py`（2）
  与 `base_slug_for` 单测（`test_coordinator.py` 21）。套件 200 / 安全档 148 / `--ship` 162 /
  `--regress` 200，侵入 25。影响文件：`drivers/coordinator.py`、
  `targets/xhan_helper/{build_instance.sh,build_settings.py}`、
  `tests/xhan_helper/{test_coordinator,test_build_settings}.py`、`suite.json`、`CASES.md`、
  `coverage.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-11（实例定位加固：不再按应用名找窗口）：根因是 `agent-desktop --app` 按应用名
  匹配，同名 dev/prod 与测试实例并存时会只返回其中一个进程（或读不到测试实例）。改为
  身份只认 `pid` / `bundle_id`、操作只认 `--window-id`：`NativeDriver` 删掉 `app_name`，
  `windows()` 永远全量 `list-windows` 再按 pid 收窄，`agent()` 直接拒绝 `--app`；
  `artifacts.py` / `probe_background.py` / `build_instance.sh` / 用例里的 `--app` 一并清掉。
  新增 5 条护栏单测：全量清单+pid、主窗按面积、不可读窗口兜底、运行期拒绝、全仓 AST
  扫描（防未来 target 回潮）。窗口在别的 Space（`accessible=false`）时，`verify_ownership` 会按
  pid/window-id 拉回当前 Space 一次，并立刻把前台还给用户。双实例实测：用户 prod app
  （pid 27395）在跑时，面板/文档/灵阅 3 条用例通过。套件 200 /
  安全档 148 / `--ship` 162 / `--regress` 200，侵入 25。影响文件：
  `drivers/{native,artifacts}.py`、`targets/xhan_helper/{build_instance.sh,probe_background.py}`、
  `tests/xhan_helper/{conftest,test_ownership,test_deep_probe,test_panels}.py`、`suite.json`、
  `CASES.md`、`coverage.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-11（B4.5 脚本化 LLM / API 旅程）：`fake_llm.py` 本地假 LLM（OpenAI 兼容流式
  与非流式 + Ark embedding + `record_memory` 三阶段决策 + topic namer），`run_uitest.sh
  --fake-llm` 注入 `XHAN_LLM_BASE_URL` / `XHAN_EMBEDDING_*`；协调器只给 API worker 传
  `--fake-llm`。8 条真实 LLM API 旅程 **855s → 0.2s**，plan 模式写工具仍被服务端拦住
  （`UITEST_PLAN_BLOCKED` 未落库）。顺带修脚手架：协调器 `_env` 丢失 base env（API worker
  预检误报）、重跑前清同 slug 旧实例、`pkill -f --`、同名 dev/prod 同时运行时窗口清单按
  pid 回退。套件 191 / 安全档 139 / `--ship` 153 / `--regress` 191，侵入 25。影响文件：
  `targets/xhan_helper/fake_llm.py`、`drivers/{coordinator,native}.py`、`run_uitest.sh`、
  `server/internal/config/{config.go,load_test.go}`、
  `tests/xhan_helper/{test_fake_llm,test_coordinator,test_ownership}.py`、`suite.json`、
  `CASES.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-11（覆盖路线图 B4）：文档 / 灵阅 / 图片 12 条（`test_documents.py` 5、
  `test_artifacts.py` 3、`test_images.py` +4），数据仍由数据工厂直写测试 SQLite。
  Picker 的 `.accessibilityIdentifier` 不落到 AX 的 radiogroup 上，模式切换改为按
  `radiobutton` 可见名（列表/词云/回收站）点击；容器上的 identifier 会把子元素
  （图片删除按钮、回收站恢复按钮）的 identifier 覆盖成同一个，因此图片改成独立的
  `image.open.<id>` 透明按钮，恢复按钮用 `CardAction.identifier`（`document.restore.<id>`）。
  套件 184 / 安全档 132 / `--ship` 146 / `--regress` 184，侵入 25；完整回归 182 passed
  后只新增窗口归属 / 重跑清理两条单测，已由安全档覆盖。影响文件：
  `Shared/Views/{ImageListView,DocumentListView,CardView,CardStyle}.swift`、
  `drivers/native.py`、`tests/xhan_helper/{test_documents,test_artifacts,test_images}.py`、
  `suite.json`、`CASES.md`、`coverage.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-11（并行门）：资源类协调器（safe 并行 / exclusive drain / api 不占 App slot）、
  配置化 App slot、构建一次 + `cp -Rc` 克隆 + 改 bundle id + 重签、失败重跑、JUnit/gate/CEF
  汇总；开跑前预检 CASES.md 与 suite.json。套件 168 / 安全档 125 / `--ship` 138 /
  `--regress` 168，侵入 20。影响文件：`drivers/{coordinator,inventory,settings,native}.py`、
  `targets/xhan_helper/{adapter,build_instance.sh,dev_auth.py,config.py,fixtures.py}`、
  `run_uitest.sh`、`run_parallel.sh`、`uitest.json`、`tests/xhan_helper/{test_coordinator,test_surfaces,test_manifest,test_layout_manifest}.py`、
  `suite.json`、`CASES.md`、`coverage.md`、`README.md`、`uitest-explained.md`、本文件。

- 2026-12-11（覆盖路线图 B0–B3）：数据工厂 + 本地故障代理、面板状态矩阵 8、首页/书架 11、
  账单列表 5；B3 收口时套件 151 / 安全档 109 / `--ship` 121 / `--regress` 151，侵入 19。
  新增 `drivers/notice.swift`：只在侵入用例期间显示全屏提示蒙版（忽略鼠标、不抢焦点），
  非侵入用例一开始就撤掉；`run_uitest.sh` 在 `--ship/--regress` 预编译一次。
  影响文件：`targets/xhan_helper/{fixtures,fault_proxy}.py`、
  `tests/xhan_helper/{test_panel_states,test_home,test_books,test_bills}.py`、
  `drivers/{native.py,notice.swift}`、`conftest.py`、`run_uitest.sh`、`suite.json`、
  `CASES.md`、`coverage.md`、`uitest-explained.md`。

- 2026-12-02：P0a 完成，原生驱动从「Peekaboo 主」改为「agent-desktop 主」；Peekaboo 仅保留
  菜单实验入口（`--include-menu`）。影响文件：`client/xHelper/scripts/uitest/probe_background.py`、
  本文件。
- 2026-12-02：探针修掉状态解析 bug（兼容模式 help 也含「主引擎（Chromium）」，必须按
  「当前：」后的前缀判断），并把「点一次 + 关掉新 tab」作为单轮生命周期。
- 2026-12-03：在 Debug 实例（1379×870）复跑，两个工具都 PASS；agent 在窗口边缘点不到被裁的
  关闭按钮，改用 Peekaboo 兜底收尾；Peekaboo 后台打开 `⋯` 菜单且前台不变（`screencapture -l`
  截图证据）。最终结论：agent 主、Peekaboo 兜底；菜单断言仍留给 P0b bridge。
- 2026-12-03（无人干扰复测）：Peekaboo 与 agent-desktop 均 **PASS 无警告**——前台 OpenCode
  与鼠标坐标完全不变、tab 1→1、偏好恢复；菜单 PASS（agent `POLICY_DENIED`，Peekaboo 后台
  打开，前台不变）。agent 这次自己关掉了新 tab，说明上次是窄窗/边缘裁切导致，兜底仍保留。
  最终报告：`.opencode/html/uitest-probe/20261203-075716/report.html`。
- 2026-12-03（多实例定稿）：允许 agent 跑 xcodebuild；每 worktree 一份固定 DerivedData +
  共享 SwiftPM 缓存 + 后端产物缓存；每 worktree 唯一 bundle id 后缀 + `--test-instance`
  派生数据根/端口/CEF/CDP；`max_parallel=2` + build/instance/focus/mouse 锁；菜单/对话框在
  focus 锁下自动跑。P0a.5 实施中，P0b 未开工。
- 2026-12-03（P0a.5 验证）：`build_instance.sh` + `locks.py` 落地。实测冷 DerivedData 89s、
  no-op 7s、改 Swift 21–26s、改 `.mm` 12s、后端打包 10s。实例验证通过：bundle id
  `xhanx.cn.xHelperMac.dev.uitest-probe`、数据根 `xhanHelper-dev-uitest-probe`、后端端口
  18946、偏好域独立、前台/鼠标在后台点击时不变。新增 `--use-mock-keychain` 解决 CEF
  「Chromium Safe Storage」授权弹窗；测试实例 token/密钥不走 Keychain、强制本地后端。
  影响文件：`build_instance.sh`、`locks.py`、`Local.xcconfig`、`TestInstance.swift`、
  `LocalPaths.swift`、`CefBridge.mm`、`App.swift`、`LocalBackend*`、`LocalSecretsStore.swift`、
  `LocalAuthService.swift`、`ToolsDataRoot.swift`、`LocalToolResultStore.swift`、
  `server/internal/config/config.go`、`server/internal/appinit/router.go`。
- 2026-12-03（P0b 落地）：Debug-only `XHTestBridge`（HTTP + token 0600 + 空闲退出）、
  `BrowserToolProvider` 领域接口、CEF `remote_debugging_port`、12 条 pytest + Playwright CDP
  自检 + `run_uitest.sh` 离线报告；关键控件补 accessibilityIdentifier。P2-4（端口 TOCTOU）
  仍延后。影响文件：`XHTestBridge.swift`、`BrowserToolProvider.swift`、`CefBridge.mm`、
  `App.swift`、`BrowserTabView.swift`、`RightSidebarTabStrip.swift`、
  `build_instance.sh`、`bridge_client.py`、`tests/`、`cef_check.cjs`、`run_uitest.sh`、
  `report.py`、`README.md`。
- 2026-12-03（P0c 落地）：macOS 原生 UI 用例接入 `run_uitest.sh`。`native.py` + 6 条
  `test_native_ui.py`；顶栏/tab 关闭补 accessibilityIdentifier；focus 锁下菜单/确认框/文件面板；
  测试实例文件面板默认目录 `<dataRoot>/uitest-open`。文件面板是 app-modal，桥会被 `runModal`
  阻塞，故新增 Debug bridge 命令 `open_file_panel`（先激活实例再开），面板内只用 agent-desktop
  按窗口 id 的 AX 交互，关闭后才回桥断言。实测 18 passed + CDP PASS。
  影响文件：`native.py`、`tests/test_native_ui.py`、`TopBarView.swift`、
  `RightSidebarTabStrip.swift`、`LocalPaths.swift`、`BrowserToolProvider.swift`、
  `XHTestBridge.swift`、`build_instance.sh`、`cef_check.cjs`、`bridge_client.py`、
  `run_uitest.sh`、`README.md`。
- 2026-12-03（P1 定稿）：验收门改用 `make dev` 真实后端 + 每次独立测试用户 + 两条真实旅程
  （聊天 / 文档），dev 未起 exit 3；见第 8 节。影响文件：见第 8 节末尾。
- 2026-12-03（P2 落地）：`--ship` 改为从当前 worktree 自起后端（随机端口 + dev MySQL +
  关后台任务），不再依赖 `make dev`；外部服务器默认校验归属，`--allow-foreign-server`
  放行；无 `server/.env` 时只读借用主 worktree 的。见第 9 节。
- 2026-12-04（P2.1 落地）：自起后端改用独立 SQLite（`APP_ENV=test` + `XHAN_LOCAL_DATA_ROOT`），
  不再写共享 dev MySQL；端口先试 8080–8089、全占才回退内核端口。影响文件：`run_uitest.sh`、
  `dev_auth.py`、`config.go`（注释）、`README.md`、`tests/test_journeys.py`、本文件、`AGENTS.md`。
- 2026-12-04（基线 A 落地）：`seed.py` + 接口/AX 契约 + 5 个原生面板薄片 + 路由 golden；
  `--ship` 52 条。影响文件见第 10 节。
- 2026-12-04（基线 B 落地）：8 条 API/SSE 工具旅程 + `--regress` + 用例清单完整性；
  `--regress` 61 条。影响文件见第 10 节。
- 2026-12-04（P2.2 落地）：补浏览器后退/前进/刷新 `accessibilityIdentifier`（`browser.back` /
  `browser.forward` / `browser.reload`）；新增 4 条深度探针（侧栏 5 入口 + 全部关闭、设置窗、
  会话切换、浏览器历史/刷新）。会话切换走产品现成的 Cmd+Shift+↑/↓（popover 行点击会拿键盘焦点，
  headless 策略拒绝）；地址栏导航走「粘贴 + 回车」，AX set-value 不会更新 SwiftUI 绑定。
  实测 `--ship` 24 passed（12 浏览器 + 6 原生 + 4 深度 + 2 旅程）。影响文件：
  `BrowserTabView.swift`、`tests/test_deep_probe.py`、`README.md`、本文件。
- 2026-12-05（生图基线）：`--ship` 补第 3 条真实旅程 `test_journey_03_image_gen_card`；自起后端
  同时拉本地假方舟（`fake_ark.py`，按请求尺寸返回 PNG），通过测试实例 env
  `XHAN_IMAGE_GEN_ENABLED/BASE_URL/API_KEY` 注入，不调用真实 Ark。断言 Swift 卡片 identifier /
  标题、消息 `image_cards`、`tool_calls_json` 含 `image_gen__generate_image`、私有原图
  带 token 200 / 裸链 401。`--ship` 52 条、`--regress` 61 条；`--dev-server` 复用 `make dev`
  时该用例 skip。影响文件：`fake_ark.py`、`run_uitest.sh`、`tests/test_journeys.py`、
  `baseline/suite.json`、`baseline/coverage.md`、`ImageRefCard.swift`、
  `server/internal/config/config.go` + `config_test.go`、`README.md`、本文件。
- 2026-12-05（图生图基线）：`--ship` 补第 4 条真实旅程 `test_journey_04_image_edit_card`；
  同一轮先 `generate_image` 再 `edit_image`。假方舟把每次请求的形状（`size` / 是否带
  `image`）追加到 `fake-ark.requests.jsonl`（不落 prompt/base64），断言两张卡、
  `tool_calls_json` 含两个函数且 edit 的 `image_ids` 是第一张卡 id、第二次请求带 `image`。
  同时把假方舟 env 移到 source `server/.env` 之后，避免 `.env` 同名变量把测试指向真实 Ark。
  `--ship` 53 条、`--regress` 62 条。影响文件：`fake_ark.py`、`run_uitest.sh`、
  `tests/test_journeys.py`、`baseline/suite.json`、`baseline/coverage.md`、`README.md`、本文件。
- 2026-12-07（CEF 全屏回归）：`--regress` 新增 `native_06`——CDP 点击触发 `requestFullscreen`
  → 窗口铺满屏幕 → 真实 Esc（Peekaboo `--foreground` 全局按键；全屏窗在 AX 里不可见，
  agent-desktop 的按窗口 press 会被拒）退出并回原尺寸，钉 087/088；`test_02` 顺带断言一个
  tab 只有一个 CDP page。`native.activate()` 改走 Peekaboo `window focus --bring-to-current-space`
  ——多实例/跨 Space 时只 `open -b` 不保证测试窗成为 key window，物理拖拽会落到别的窗口。
  `build_instance.sh` 按 slug 收旧实例（工程改过会换 DerivedData，按 app 路径会漏杀），
  桥清单只删自己 pid 的那份（双开时旧实例退出不再删新实例的清单）。014 用例不再要求
  一定缩到 430：顶栏安全网会把宽窗底线顶高，只验证落位后右栏不出窗。
  同轮并入输入框发送历史回归 `native_07`（真键盘 ↑/↓，侵入档，仅 `--regress`）——
  `baseline/suite.json` 77 条；README / coverage 同步。
  影响文件：`cef_fullscreen.cjs`、`tests/test_native_ui.py`、`tests/test_browser_bridge.py`、
  `tests/conftest.py`、`tests/test_layout.py`、`native.py`、`build_instance.sh`、
  `XHTestBridge.swift`、`baseline/suite.json`、`baseline/coverage.md`、`README.md`、本文件。
- 2026-12-10：UI 全量门改为按在场/离场触发——用户在电脑前只交手工测试清单；离场（HID 空闲
  ≥10 分钟）、release 或用户明确要求时才跑 `run_uitest.sh --ship` / `--regress`。判断入口
  `client/xHelper/scripts/uitest/user_idle.py --now`。影响文件：`AGENTS.md`、
  `client/xHelper/scripts/uitest/user_idle.py`、`client/xHelper/scripts/uitest/README.md`、
  `~/.config/opencode/commands/fullship.md`、`~/.config/opencode/commands/release.md`。
- 2026-12-10（092 回归）：红/黄/绿窗控接入 `native_08`–`native_10`。先断言 CEF 1×1 停车窗
  存在；红/黄用**真实 Dock 点击**唤回（`open -a` / `open -b` /
  `NSRunningApplication.activate(options: .activateAllWindows)` 都不触发
  `applicationShouldHandleReopen`，2026-12-10 实测），绿钮走原生全屏、菜单
  「显示 > 退出全屏幕」退出（Esc / Ctrl+Cmd+F 会被 CEF 的 OnPreKeyEvent 吃掉，全屏绿钮
  AXPress 返回 kAXErrorFailure）。`main_windows()` 按 accessible + 宽 >500 排除停车窗与
  全屏退场残留；同路径双开时用 Dock 项的 AXURL + 运行状态定位（`dock_items.swift`）。
  `native_07` 补上 `intrusive` 标记（真键盘，等电脑空闲）。`baseline/suite.json` 85 条。
  影响文件：`native.py`、`dock_items.swift`、`tests/test_native_ui.py`、
  `baseline/suite.json`、`baseline/coverage.md`、`README.md`、本文件。
- 2026-12-10（extraction-ready 整理）：按「未来整套套件搬独立仓库」切开边界：
  `protocol/`（版本/信封）、`drivers/`（驱动与报告）、`targets/xhan_helper/`（App 常量、
  构建、测试用户、种子、假方舟、基线）、`tests/xhan_helper/`（用例）；`run_uitest.sh`
  作为宿主验收门留在原仓库。新增 `CASES.md`（docstring 生成，manifest 校验新鲜度）、
  `drivers/catalog.py`、target 常量注入；`report.py` 显示中文标题。`drivers/`、`protocol/`
  不含 App 名/bundle id/固定路径。`--regress` 92 条（85 + 7 条目录/协议/边界单测）。
  影响文件：`client/xHelper/scripts/uitest/{protocol,drivers,targets,tests,CASES.md,README.md}`、
  `run_uitest.sh`、本文件。
- 2026-12-10（覆盖补全 + 多实例自愈）：`test_journeys` 补聊天文档卡/灵阅卡；新增 `test_input_bar`、
  `test_panels`、`test_window_chrome`；`test_layout` 补宽度矩阵/PiP/分隔线上下限；`build_instance.sh`
  接入 `override_state.py`（SIGKILL 残留自愈）；新增 `run_uitest.sh --doctor`；Dock 角标 `uitest`、
  窗口标题带 slug；conftest 增加实例归属自检。用例 92 → 123；实测 `--regress` **123 passed / 8m31s**
  （报告 `.opencode/html/uitest-p0b/20261210-224754/report.html`）。影响文件：
  `targets/xhan_helper/{override_state.py,doctor.py,build_instance.sh}`、
  `drivers/{native.py,catalog.py}`、`tests/xhan_helper/{conftest.py,test_override_state.py,test_doctor.py,test_ownership.py,test_input_bar.py,test_panels.py,test_window_chrome.py,test_journeys.py,test_layout.py,test_native_ui.py}`、
  `xHelper/Shared/{Views/DocumentRefCard.swift,Views/HTMLArtifactCard.swift,Views/MessageListView.swift,Views/InputBarButtons.swift,Views/ExpandedComposer.swift,Views/ChatView.swift,Views/ArtifactListView.swift,Views/MemoryListView.swift,Views/BillListView.swift,Services/XHTestBridge.swift}`、
  `xHelperMac/App.swift`、`run_uitest.sh`、`README.md`、`CASES.md`、`baseline/{suite.json,coverage.md}`、本文件。



## 8. P1：验收门 + 真实功能旅程（2026-12-03）

底座用例只证明「控件能点、桥能开页面」，不证明「用户点一下真的能用」。P1 把
`run_uitest.sh --ship` 变成交付前的最后一道门：先跑既有 CI，再在真实 dev 后端上跑
UI 底座 + 两条真实旅程，全绿才算 UI 验过。（2026-12-10 起改为按在场/离场触发，见第 7 节。）

**定稿决定**

- 真实后端用 **`make dev`**（dev MySQL + 后端 :8080 + Vite），不做 mock、不复用 local.dev
  沙盒；线上 prod 不碰。dev 没起 = UI 未验（exit 3），不假绿。
- 测试实例新增 `--test-remote-server`（仅 Debug 测试实例）：`LocalBackendManager.isActive`
  返回 false，`DeviceManager` 直接连 `http://localhost:8080`，不再拉起自带 SQLite 后端。
- 每次运行注册独立测试用户 `uitest-<slug>-<时间戳>`，token/user/device_id 只注入测试实例
  自己的偏好域 `xhanx.cn.xHelperMac.dev.<slug>`；不碰正常 dev/prod 账号。跑完清登录键，
  dev 库里的测试数据先保留（后续再加清理）。
- 入口保持一个：`run_uitest.sh --ship`（全门）/ `--dev-server`（只跑 UI + 旅程，调试）/
  `--keep` / `--` pytest 透传。普通 `run_uitest.sh` 仍是本地隔离 + 假 key，真实旅程 skip。
- 旅程：`journey_01` 聊天（输入 → SSE → 气泡 → API 落库）；`journey_02` 文档（聊天触发
  `document` 工具 → MySQL → 右栏列表 `document.row.<id>` → 阅读器 tab + 正文 AX 文本）。
- 失败现场：pytest 钩子落 `artifacts/<用例>/`（截图 / AX / bridge / 测试实例日志 /
  `make dev` 日志 / 测试用户名），报告渲染验收门表与现场链接；只截测试实例窗口。
- dev 服务器 cwd 与当前 worktree 不一致时打 warning（后端改动验不到）；来自进程的
  `lsof -d cwd` + `logs/dev-*.log`。

**新增 UI 标识**：`chat.input`（InputBar TextEditor）、`chat.send`（SendStopButton）、
`document.row.<id>`（文档卡片，补 `accessibilityAction` 让 AX 能 press）。

**风险**：真实 LLM 有不确定性（提示词按「只回复标记 / 明确要求建文档」收敛）；
测试用户数据留 dev 库；`make dev` 跨 worktree 时测的是旧后端（P2 已改为自起，见第 9 节）。

影响文件：`run_uitest.sh`、`build_instance.sh`、`dev_auth.py`、`artifacts.py`、`report.py`、
`native.py`、`tests/conftest.py`、`tests/test_journeys.py`、`TestInstance.swift`、
`LocalPaths.swift`、`LocalBackendManager.swift`、`InputBar.swift`、`InputBarButtons.swift`、
`DocumentListView.swift`、`README.md`、本文件。

## 9. P2：自起 worktree 后端（2026-12-03）

P1 的门连的是「正在跑的 :8080」。在非主 worktree 里，那个进程属于主工作区，门验的是**别的
worktree 的后端代码**；即使合并回 main 也不解决——门验的是进程，不是 git HEAD，先合并再验
等于让红代码先进 main。P2 让门始终验当前 worktree。

**定稿决定**

- `--ship` 不再要求 `make dev`：从当前 worktree `go build ./cmd/xhan-helper/`，二进制在
  `.opencode/uitest/bin/`（按 slug 覆盖），日志落在本次报告目录，跑完停掉；主 worktree 的
  `make dev` 可以同时跑，互不影响。
- 端口先试 8080–8089（空着就用，和 `make dev` 同段好认；被占则顺延），全占才回退内核分配的
  空闲端口（`XHAN_SERVER_PORT` 覆盖，仅非 prod 生效）。启动后核对监听 PID 是自己，抢不到就
  exit 3——不静默验别人的后端。
- 自起后端用 `APP_ENV=test` + `XHAN_LOCAL_DATA_ROOT=<报告目录>/backend-data`：独立 SQLite
  （库 / 图片 / events.db 都在报告目录），不写共享 dev 库；`XHAN_DISABLE_BACKGROUND_TASKS=1`
  保证每次跑不吃后台任务。`--dev-server` 复用 `make dev` 时仍是那个进程自己的 dev MySQL。
- 启动环境：当前 worktree 的 `server/.env` 优先；没有则通过 `git worktree list --porcelain`
  找到主 worktree，只读借用它的 `server/.env`（不复制、不新建）。两处都没有 → exit 3。
- `--dev-server` 优先复用**本 worktree** 的 :8080（按监听进程 cwd 判断）；不属于本 worktree
  就自起，不误连。
- 外部服务器入口只给 `--dev-server`：显式 `XHAN_UITEST_DEV_SERVER` 默认校验 cwd；跨
  worktree / 远程服务器必须加 `--allow-foreign-server`（只改客户端时用）。`--ship` 忽略这个
  变量，始终自起——环境里残留变量不能让门验到旧进程。
- 失败现场：后端日志进 `dev-server.log`；`artifacts.py` 优先用 `XHAN_UITEST_DEV_LOG`，
  不再从 `logs/dev-*.log` 猜。

**风险**

- 自起改用 SQLite 后不再覆盖 MySQL 方言；要冒烟 MySQL 用 `--dev-server` 接 `make dev`。
- 8080–8089 的端口检查是 bind→close→再启动的 TOCTOU，极小概率被别的进程抢走；启动后会核对
  监听 PID，抢不到走 exit 3。
- 借用主 worktree 的 `.env`：主工作区删掉或改名后自起会 exit 3，需要在本 worktree 放一份。
- `disable_background_tasks` 只影响自起进程，不影响你正在跑的 `make dev`。

影响文件：`run_uitest.sh`、`dev_auth.py`、`artifacts.py`、`server/internal/config/config.go`、
`server/internal/config/config_test.go`、`README.md`、本文件。

## 10. 基线回归（2026-12-04）

目标：需求合入后回答「这次改动有没有碰坏别处」。只断言**稳定的效果**（DB 行、接口字段、
控件 identifier、面板加载结果），不看模型措辞、像素和耗时。

**A（本提交，进 `--ship`）**

| 层 | 实现 | 断言 |
|---|---|---|
| 固定起点 | `seed.py` | 每轮独立用户导入 1 条固定账单（CSV 公开写路径）；文档/灵阅/图片无创建 API（图片有上传接口但测试不额外造图），面板按「有数据断言行、无数据断空态」 |
| 后端契约 | `server/internal/controller/routes_test.go` + `testdata/routes.golden` | `r.Routes()` 99 条快照；删/改路由必须显式更新 golden |
| 接口契约 | `tests/xhan_helper/test_contracts.py`（`no_app`，非 App worker）+ `targets/xhan_helper/baseline/api-shapes.json` | 9 个热点 GET 的列表 key 仍在；无 token 401；未知路由 404 |
| AX / UI 契约 | `tests/xhan_helper/test_ui_contracts.py` + `targets/xhan_helper/baseline/ax.json` | 主窗稳定 identifier 一个不少（新增不拦）；桥状态基线字段齐全 |
| 面薄片 | `tests/xhan_helper/test_surfaces.py` | 账单/书架/灵阅/文档/图片 5 个原生面板能打开、加载出真实数据或正确空态 |

**B（本提交）**

- `tests/xhan_helper/test_agent_journeys.py`：8 条 API/SSE 旅程（记账/文档/提醒/记忆/灵阅/检索/子任务/
  plan 安全），断言 `tool_calls_json` 含目标工具 + 对应 DB 行/效果；不点原生 UI，避免鼠标/焦点假红。
  子任务用纯服务端的 `user_context`（`file_explore`/`web_explore` 需要客户端工具回传，不在 API 层测）。
- `--regress`：在 `--ship` 基础上加上述旅程与用例清单完整性（`targets/xhan_helper/baseline/suite.json` +
  `tests/xhan_helper/test_manifest.py`），约 10–15 分钟；`--ship` 保持 4–6 分钟的确定性门。
- pytest marker `regress`：默认 `--ship`/`--dev-server` 用 `-m "not regress"` 排除，
  `--regress` 全跑（62 条）。

**边界**

- 不做截图/像素基线、LLM 文本快照、109 路由全量 schema、自动更新基线（会把真回归洗绿）。
- 后台流水线（摘要/记忆抽取/事件拼装/画像）仍不在门内：测试环境关后台任务，逻辑由 Go 单测覆盖。
- Web 前端（云端 Vue）、admin、分享页、语音、MCP、`client_tool_call` 不在本 harness 内。
- 路由 golden 钉的是测试配置（`LocalSingleUser=false`、无 backup/activity），本地专属路由不在快照里。

**风险**

- 原生点击仍要求跑的时候没人动鼠标/切前台；环境假红在并行门重跑后仍记 `flaky`（按失败算），不会自动变绿。
- API 旅程依赖真实 LLM 的工具选择；提示词用显式工具名，仍可能偶发选错，按「效果断言」收窄。
- `seed.py` 走 CSV 导入；分类枚举改名会先让种子红，这是有意的信号。

影响文件：`seed.py`、`api_client.py`、`baseline/*`、`tests/conftest.py`、`tests/xhan_helper/test_contracts.py`、
`tests/xhan_helper/test_surfaces.py`、`native.py`、`tests/test_deep_probe.py`、`tests/xhan_helper/test_native_ui.py`、
`tests/test_journeys.py`、`server/internal/controller/routes_test.go`、
`server/internal/controller/testdata/routes.golden`、`run_uitest.sh`、`README.md`、本文件。

## 11. 用例覆盖缺口（2026-12-10，已落地）

讲解整理用例时盘出的缺口，按性价比排；只新增用例与 id，不改现有断言口径。

### 缺口

1. **聊天卡片只覆盖 3 种**：账单（`journey_05/06`）、记忆（`journey_05`）、图片（`journey_03/04`）有；
   文档卡、灵阅卡没有用例，且 `DocumentRefCard` / `HTMLArtifactCard` 没有 accessibilityIdentifier。
2. **输入栏只覆盖输入框与发送**：计划模式、完全信任、无痕、停止、语音、附件、展开编辑均无用例；
   输入栏除 `chat.input` / `chat.send` 外没有 id（模型/精炼两个 pill 已下架，排除）。
3. **原生窗口 chrome 偏薄**：16 条里窗口只有 3 条（关窗/最小化/绿钮全屏）；双击标题栏缩放、
   侧栏折叠、分隔线双击复位、⌘N/⌘W/⌘, 未覆盖。浏览器 12 条里 10 条是桥协议，不是 UI。
4. **右侧面板只有「打得开」**：5 个面板各 1 条渲染/空态；点条目进详情、返回、删除、搜索、
   空态→有数据刷新未覆盖。
5. **布局用例全部来自 bug**：缺主动矩阵（宽度扫描、字号三档、分隔线上下限、PiP 进出、长标题截断）。

### 批次

| 批次 | 内容 | 预估 |
|---|---|---|
| A（P1） | 文档卡、灵阅卡：补 id + 「渲染 → 点击 → 打开」 | 2 条，约半天 |
| B（P1） | 输入栏：计划模式、停止、展开编辑（补 id） | 3 条，约半天–1 天 |
| C（P2） | 右侧面板第二次点击：文档 / 灵阅 / 账单筛选（记忆入口在聊天卡，已由 `journey_05` 覆盖） | 3 条，约半天 |
| D（P2） | 布局矩阵 + 分隔线上下限 + PiP | 3 条参数化，约半天 |
| E（P3） | 窗口 chrome：⌘⇧B / ⌘W（双击标题栏需产品补手势后再测） | 2 条，约半天，侵入用例 |

前置：A/B 需要先给对应 SwiftUI 视图补 `accessibilityIdentifier`（文档卡、灵阅卡、输入栏各 pill/按钮），
补完重新构建测试实例。

### 落地（2026-12-10）

- A：`chat.document-card.<id>` / `chat.artifact-card.<id>`；`journey_02` 增加「聊天卡 → 阅读器」，
  新增 `journey_07` 灵阅卡渲染并打开。
- B：`chat.mode` / `chat.stop` / `chat.fullscreen` / `chat.composer.expanded` / `chat.composer.close`；
  桥 `state.chat` 增加 mode/conversation/streaming/turn_active/tab_count；`test_input_bar.py` 3 条。
- C：`artifact.row.<id>` / `bill.filter.<field>` / `memory.card.<id>`（记忆面板入口在聊天卡，详情由 `journey_05` 覆盖）；`test_panels.py` 3 条
  （文档 / 灵阅 / 账单筛选，`--regress`，数据用 API 旅程种）。
- D：`test_layout.py` 增加宽度矩阵 5 档、PiP 往返、分隔线 424–1200 上下限。
- E：`test_window_chrome.py` 2 条（⌘⇧B / ⌘W）；双击标题栏未能自动化——`hiddenTitleBar` 下 topbar 覆盖标题区，真实双击不触发系统缩放（2026-12-10 实测），要产品补手势后再测。
- 用例总数 92 → 123；`--ship` 约 101、安全档 90、`--regress` 123。

## 12. 多实例辨识与构建残留（2026-12-10，已落地）

本机常驻 prod、偶尔有 dev，测试实例与它们同名，人和 agent 都可能认错，导致白跑。

### 现在靠什么区分

- bundle id 后缀：prod `xhanx.cn.xHelperMac`、dev `...dev`、测试 `...dev.<slug>`；
- 进程 pid（`instance.json`）+ 窗口 id（AX find 都带 `--window-id`，按 pid 过滤）；
- 独立数据根 `xhanHelper-dev-<slug>` 与测试桥 token。

**2026-12-11 加固**：自动化路径不再按应用名定位。`agent-desktop --app` 在同名实例并存时
可能只返回另一个进程的窗口，因此 `NativeDriver` 删掉 `app_name`，`windows()` 永远取全量
`list-windows` 再按 pid 收窄，`agent()` 直接拒绝 `--app`；全仓扫描单测防止未来新 target 回潮。
新增 App 的接入契约：实例清单必须有 `pid` + `bundle_id`，元素/按键/截图只传 `--window-id`，
激活用 `open -b <bundle_id>` 或 Peekaboo `--pid`。

### 三个失效点

1. **`Local.override.xcconfig` 会泄漏并永久化**：构建脚本用 `trap ... EXIT` 还原，但 SIGKILL /
   超时杀进程时不会触发；更糟的是下一次运行会把残留文件当成「用户原文件」备份、退出时再还原，
   于是一次中断之后，这个 worktree 的每次 Debug 构建都带测试 bundle id。
   用户自己 ⌘B 出来的 dev 会因此变成同 slug 的「测试实例」：同一数据根、同一套端口，
   脚本的 `--test-instance` 清理按 argv 匹配不到它，双开。
2. **Dock/窗口没有可区分的标识**：测试实例和用户的 Debug 构建都打 `dev` 角标；窗口标题也没有 slug。
3. **手工排查按 app 名操作**：`open -a xhanHelper` / `--app xhanHelper` 会命中 prod 或 dev；
   自动化路径有 pid 过滤，手工/agent 临时命令没有。

### 修法（按优先级）

- **P1 override 自愈**：只备份非脚本管理的文件（按头注释识别）；补 `trap ... INT TERM HUP`；
  启动时若 override 存在且没有同 slug 实例在跑，按残留清理并打印警告。
- **P1 `uitest doctor`**：一条命令列出本机所有 xhanHelper 进程的 pid / bundle id / 数据根 /
  桥端口 / 是否前台，并标出归属（prod / dev / uitest:<slug>）。
- **P2 视觉标识**：测试实例 Dock 角标由 `dev` 改为 `uitest`（或 slug 缩写）；窗口标题追加
  `[uitest:<slug>]`，人眼和 AX 都能分辨。
- **P2 用例自检**：每条用例操作前核对 `instance.json.pid` 与桥 `pid` 一致、主窗属于该 pid；
  不一致直接报「实例归属不明」，不要继续点。

### 落地（2026-12-10）

- `override_state.py`：只备份非脚本管理的用户文件；备份固定放 `.opencode/uitest/override-backup.xcconfig`，
  SIGKILL 后下一次 `begin` 仍能还原；`build_instance.sh` 加 INT/TERM/HUP trap，启动时打印残留警告。
- `uitest doctor`：`run_uitest.sh --doctor`（或直接跑 `targets/xhan_helper/doctor.py`）只读列出
  prod/dev/uitest 的 pid、bundle id、数据根、桥端口、是否前台，并报告双开 / slug 不一致 / override 残留。
- 视觉标识：测试实例 Dock 角标从 `dev` 改为 `uitest`；窗口标题追加 `[uitest:<slug>]`。
- 归属自检：`drivers/native.py::ownership_errors`；conftest 的 `bridge` / `native` fixture 在每条用例前核对
  桥 pid/bundle/slug 与 `instance.json`，主窗必须属于该 pid。
- 单测：`test_override_state.py`（5）、`test_doctor.py`（6）、`test_ownership.py`（4）。

## 13. 并行门：资源类协调器（2026-12-11，已落地）

目标：一次构建，把套件拆成可并行的作业包；safe 并行、exclusive drain、api 不占 App slot，
汇总成一份报告。**不做**常驻 daemon、不做 3 个以上 App slot（8GB 实测上限 2）。

### 13.1 资源类与调度

| 资源类 | 典型用例 | 调度规则 | 并发 |
|---|---|---|---|
| `safe` | 安全 UI、大部分面板/旅程 | 有空闲 App slot 就发 | ≤ `app_slots` |
| `exclusive` | 菜单 / 文件面板 / 拖拽 / 全屏 / Dock / 快捷键 | 等所有 App slot 空出来，单独跑 | 1 |
| `api` | 8 条 API 工具旅程（真 LLM） | 不占 App slot，独立 worker | 1 |
| `build` | 代码门 + xcodebuild | 全局 `build` / `gate` 锁 | 1 |

实现：`drivers/coordinator.py`（一次性进程）+ `targets/xhan_helper/adapter.py`（App 差异）。
planner 先收集 4 类 nodeid，断言 `safe ∪ exclusive ∪ api ∪ meta` 恰好等于 pytest 全集，
漏一条就拒绝开跑；按**文件整组**切片（保住模块内顺序），用最近一份 JUnit 的历史耗时配平
（无历史时按条数）。

### 13.2 隔离矩阵

| 层 | 谁共享 | 隔离方式 |
|---|---|---|
| OS 前台 / 鼠标 / Dock / 全屏 Space | prod + dev + 所有测试实例 | `focus` / `mouse` 锁；侵入用例只在 exclusive job 里串行 |
| 单个 App 实例（筛选/搜索/PiP/tab） | 同一 slot 的用例 | 用例内「谁改谁还原」；`test_surface_*` 按当前数据断言行/空态 |
| 数据根 / 偏好 / CEF / 书架 / 桥端口 | 同一 slug | `xhanHelper-dev-<slug>` + 独立 `CFBundleIdentifier`；协调器每 job 一个唯一 slug |
| 每次 run 的 SQLite | 一次 run 的 UI + API | `<job>/backend-data`；数据工厂守卫只写含 `uitest` 的路径 |
| 构建产物 | 同 worktree 的多个 slug | 协调器构建一次 → `cp -Rc` 克隆 → 改 bundle id → 重签；`--reuse` 跳过 xcodebuild |
| 后端端口 | 并发 job | 每个 job 分不重叠的 10 口段（`--port-start`），段内再找空闲 |
| 完整门 | 两个 `--ship/--regress` | 全局 `gate` 锁；协调器持有全程，worker 用 `XHAN_UITEST_GATE_LOCKED=1` 跳过 |

### 13.3 命令与配置

```bash
client/xHelper/scripts/uitest/run_parallel.sh                # safe
client/xHelper/scripts/uitest/run_parallel.sh --ship         # 代码门 + safe 并行 + exclusive
client/xHelper/scripts/uitest/run_parallel.sh --regress      # 再加 API worker
client/xHelper/scripts/uitest/run_parallel.sh --plan-only    # 只打印作业包
```

`app_slots` 覆盖顺序：`--slots` > `XHAN_UITEST_APP_SLOTS` > `uitest.local.json` > `uitest.json`
（默认 2）。失败用例按 JUnit nodeid 重跑一次（`retry_failed`，`--retry 0` 关闭），但重跑只
用于诊断：首跑失败 + 重跑通过仍记 `flaky`（按失败算），JUnit 保留第一次 `<failure>`，门保持红。
合并后的 JUnit / gate / CEF / artifacts 由 `drivers/report.py` 汇总成一份 `report.html`。

单实例入口新增的配套参数：`--safe` / `--out` / `--build-only` / `--app` / `--no-app` /
`--own-server` / `--skip-gate` / `--port-start`；`build_instance.sh --reuse <app>` 直接启动
已克隆的 app。开跑前预检 `CASES.md/docstring` 与 `suite.json`（diff ≤40 条），失败 <3s，
不再白跑 7 分钟。

### 13.4 实测（本机 8GB M1，2026-12-12）

- `--safe` 162 条（B9 收口）：两 slot **235s / 238s**，全绿；safe-0 首次一条
  `test_bug_014_pip_floor` 读到缩窗前的旧布局（右栏 1373 > 窗宽 843），重跑即过；
  已改成等布局探针落进窗内再断言。报告
  `.opencode/html/uitest-p0b/20261212-102143-parallel/report.html`。
- `--ship` 185 条（B9 收口）：安全档 162 全绿（208s / 233s）；exclusive 23 条 560s，
  一条既有 `test_native_02_close_tab_in_background` 因标签栏滚动位置把关闭按钮挤出
  可视区，重跑后全绿（已改为先 `close_all_tabs`）。报告
  `.opencode/html/uitest-p0b/20261212-102745-parallel/report.html`。
- `--fast` 192 条（分层门，2026-12-12）：build 15–16s + 三 shard 207–238s，
  三轮 **4m08s / 4m02s / 4m13s** 全绿；报告
  `.opencode/html/uitest-p0b/20261212-122807-parallel/report.html`、
  `.opencode/html/uitest-p0b/20261212-123349-parallel/report.html`、
  `.opencode/html/uitest-p0b/20261212-123959-parallel/report.html`。第二轮
  `test_icon_controls_have_labels` 首次「找不到单选档位 列表」，重跑通过（3 slot 负载）。
- `--deep`（当时 51 条；现 55，2026-12-12 两轮）：首轮 **16m45s**，4 条失败重跑全绿（关后台 tab 的
  offscreen 1 条 + `document.row` 3 条，后者根因是分页用例遗留搜索词）；第二轮 **15m45s**
  （修掉搜索词遗留后），仅关后台 tab 1 条失败重跑全绿（该条同日已修，见「后续变更」）。
  9 条故障代理用例在 deep 下 skip
  （故障代理只在 `--regress` 启动），当时实际执行 42 条。报告
  `.opencode/html/uitest-p0b/20261212-125618-parallel/report.html`、
  `.opencode/html/uitest-p0b/20261212-140704-parallel/report.html`。B10 的 fast 3/3、
  deep 2/2 已在当时 51 条口径上满足；最后一次提交（+3 拖拽、`journey_06` 转 intrusive）
  后 deep 需在 55 条上复跑，完整 `--regress` 发布前跑一次。
- `--safe` 158 条（B6 收口）：两 slot **204s / 208s**，全绿 158 passed；
  报告 `.opencode/html/uitest-p0b/20261212-080004-parallel/report.html`。同一份代码连跑时
  base 构建 30s → 16–19s（xcodebuild 无产物变化，`showBuildSettings` 缓存命中 0.07s）。
- `--ship` 178 条（B6 收口）：安全档 158 全绿（192s / 216s）；B6 新增 6 条（含 1 条侵入）全过。
  另有 7 条原有侵入用例失败（设置窗关闭/文件面板/滚动等）；失败现场所有测试窗口
  `visible:false`、`accessible:false`，环境原因（窗口不在当前前台/Space），与 B5 同组；
  报告 `.opencode/html/uitest-p0b/20261212-081627-parallel/report.html`。
- `--regress` 182 条（B4 收口）：**182 passed / 2 skipped / 14m42s**；报告
  `.opencode/html/uitest-p0b/20261211-193620-parallel/report.html`。当前 216 条的完整回归
  按节奏放到 B7、B10。
- API worker：8 条工具旅程接 `--fake-llm` 后 **0.2s 全过**（原真实 LLM 约 855s）；
  plan 写工具仍被服务端拦截。UI 旅程暂用真实 LLM。
- 双实例：用户 prod app（pid 27395）在跑时，测试实例单跑面板/文档/灵阅 3 条通过
  （报告 `20261211-210634-uitest-probe/report.html`），验证全量清单 + pid 收窄。
- 已知：`--ship` 的 `make ci` 遇到过一次既有 Go flake（`TestSummaryWorker_ProcessSupersedesPrevious`
  TempDir cleanup），重跑即绿，与本改动无关。
- 2026-12-12（L5 状态基线 Phase A）：新增只读探针，每条 UI 用例 setup 后 / teardown 后
  各拍一次 `bridge.state()`，归一化 diff 后写 `<run>/state/leaks.jsonl`；报告新增
  “状态基线（只读）”卡片。Phase A 不改 pytest 结果和门禁；`XHAN_UITEST_STATE_PROBE=0`
  可关闭。新增 `drivers/state.py`、`targets/xhan_helper/state_adapter.py`、
  `state_policy.json`、`test_state.py`（7 条），桥补 `panels.*` / `chat.draft_text` /
  `chat.plan.*` / `sidebar.split.*` 只读字段。语义与政策见
  [`state-map.md`](state-map.md)。套件 264 条 / 226 函数；`--fast` 208、`--ship` 211、
  `--regress` 264。首跑 3 轮 `--fast --slots 3` 全绿（208 条/轮，189–207s，0 重跑 /
  0 flaky）：147 条快照、0 `probe_error`；累计 top 变化 `sidebar.active_tab_id` 104、
  `sidebar.width` 33、`window.content_min_width` 32、`window.min_width` 27。
- 2026-12-12（磁盘与构建缓存）：后端二进制改为按源码内容寻址
  （`.opencode/uitest/cache/backend/<key>/xhan-helper`，保留 5 个）；App 构建
  DerivedData 固定到工作树 `.opencode/uitest/DerivedData`；`run_uitest.sh` 结束后
  `cleanup_slug` 删除测试实例数据根（`--keep` 保留）；`run_parallel.sh` 结束后只保留
  最近 5 个 run 并清 `slots/` / `backend-data/`；可用空间 <15G 直接拒绝开跑
  （`XHAN_UITEST_MIN_FREE_GB`）；新增 `make uitest-clean`。新增
  `build_cache.py` / `clean.py` / `test_build_cache.py`（2 条）。

- 2026-12-12（093 第二次修复）：布局副作用（窗口宽 / 顶栏内在宽 / seam / PiP /
  最小宽 pending）挪进非观察的 `WindowLayoutState`，侧栏宽度、窗口帧、顶栏组刷新
  延后一拍；顶栏补 `onGeometryChange` 自测宽度，写 `@State` 也延后一拍；退出 PiP
  的恢复宽度走统一落地口，`clampRightSidebarWidth()` 以 `pendingSidebarWidth`
  为基准。复验：三条 resize 用例全过，最终构建 3 轮 fast 全绿，无新崩溃报告。
- 2026-12-13（L5 状态基线 Phase B）：会话基线归位 + 闸。`bridge` fixture 启动时
  （清引擎偏好 + 关全部标签后）拍基线；call 结束拍「测完即测」，teardown 只对差异
  发命令（退 PiP → `close_all_tabs` → 窗口 → 宽度 → 开合 → 引擎偏好）；派生字段
  `min_width` / `content_min_width` 只轮询「store == AppKit」+ 两次采样稳定，不硬卡
  基线。`leaks.jsonl` 新增 `restore` / `residual` / `gate`；报告卡片改为「状态残留
  用例（归位后，按失败算）」。`must_restore` 残留（派生字段除外）或归位失败按失败算，
  走重跑 / flaky；`XHAN_UITEST_STATE_GATE=0` 关闸。删除 `test_layout.py` 本地
  `_restore`（归位只剩一处实现）；`test_state.py` 增 9 条（归位计划 / 派生 / 假桥闭环 /
  迟到覆盖重试）。验证：2 轮 `--fast --slots 2` 全绿（311/316s、302/320s，0 重跑）；
  每轮 76 条自动归位、残留 0、`probe_error` 0、归位耗时 21–24s；唯一不可归位字段
  `appearance`（只报告）。
- 2026-12-13（完整门浸泡 + 顺序依赖清理）：`--regress` 274 条全量暴露 5 条顺序/内容依赖，
  逐条修测试：`journey_05` 按卡片条叠卡先点卡背展开；`panel_loading` 延迟 2s→4s、
  loading 超时 3s→10s；`panel_error_retry[图片]` 改用 `scroll_sidebar_until`（种子图可能被
  大数据用例挤出首屏）；`test_07b` 从 1377 向下扫到实际顶栏降级阈值；分隔线拖拽在
  `activate()` 挪窗后重取几何、稳定判据补窗口原点。归位收敛容差从 2.0 / 1.0 收到 0.5，
  与残留闸同口径（修 1377→1379 被当噪声放过）。`test_state.py` +1；套件 274（236 函数），
  fast 218 / ship 221 / regress 274 / safe 198。验证：safe 221 + API 10 全绿；独占档 41/43，
  仅 `test_bug_resize_seam_drag*` 首跑落空、重跑通过（known-flaky，根因手柄位置滞后，
  见 `docs/bugs/094`）；状态残留 0、`probe_error` 0、无新增 `.ips`。
  影响文件：`test_journeys.py`、`test_panel_states.py`、`test_layout.py`、
  `test_browser_bridge.py`、`test_state.py`、`state_adapter.py`、`state-map.md`、
  `README.md`、`uitest-explained.md`、`CASES.md`、`suite.json`。
- 2026-12-13（094 + 跑中暂停续跑 + 旅程会话隔离）：
  - **094**：`SeamMarker` 的 `GeometryReader + onChange` 对“只改宽不改高”不刷新，手柄停在旧缝；
    改为 `.onGeometryChange` 把缝位置写进手柄专用的 `ResizeGhostState.seams`（`WindowLayoutState`
    故意不发布，写它不会触发手柄重算——093 的纪律），并延迟一拍写；删掉测不到 `.offset` 的
    `right_handle` 探针；拖拽落空时打印 AX 手柄与视觉缝的偏差。见 `docs/bugs/094`。
  - **跑中用户回来**：conftest 接管侵入用例的 `pytest_runtest_protocol`，watchdog 每秒读
    `HIDIdleTime`（测试自己的物理注入在注入窗口内被忽略）；检测到硬件输入就丢弃本次结果、
    等空闲后重跑同一条，JUnit 只记最终结果。`--deep`/`--regress` 开跑前等 30 分钟、
    打断后等 2 小时，独占 job 硬超时 4 小时（`drivers/coordinator.py`）。
  - **journey_07**：同分片的长文用例（“不要调用任何工具，写 3000 字”）留在会话历史里，
    模型会先要求澄清；用例开头新建会话后再发请求。
  影响文件：`ResizableDivider.swift`、`LayoutProbe.swift`、`test_layout.py`、
  `test_journeys.py`、`conftest.py`、`drivers/user_idle.py`、`drivers/native.py`、
  `drivers/coordinator.py`、`README.md`、`intrusive-tier.md`。
- 2026-12-13（侵入档准入 + 复审）：侵入档只收 safe 驱动不了的物理输入/系统 UI；
  新增用例必须先回答“safe 为什么测不了”。复审 40 个函数 / 43 条：3 条可直接移 safe
  （`native_02`、`deep_02`、`conversation_new_chat`）、7 条搜索类先用
  `set_value_native` 实验、3 条等 `set_font_scale` / `set_draft_text`（Phase C）、
  1 条观察、26 条保留。排期明确：`--fast` 属于每个 worktree；`--ship` / `--regress`
  是设备任务，进队列串行，不作为每个 worktree 的日常门。详见
  [`intrusive-tier.md`](intrusive-tier.md)。
- 2026-12-13（侵入理由硬校验 + 批次 A）：`@pytest.mark.intrusive("safe 为什么测不了")`
  成为强制格式；`drivers/catalog.py` 收集标记参数，`catalog --check` 对缺理由的侵入用例
  直接失败，`CASES.md` 增加「侵入理由」列；`test_catalog.py` +1 覆盖缺理由/模块级写法。
  批次 A 执行：`test_native_02_close_tab_in_background`、`test_deep_02_settings_window`、
  `test_conversation_new_chat` 移 safe（单跑 3 条通过），侵入档 43 → 40。
  套件 275（237 函数），fast 222 / ship 222 / regress 275 / safe 202。
  影响文件：`drivers/catalog.py`、`tests/xhan_helper/*.py`、`CASES.md`、`suite.json`、
  `README.md`、`uitest-explained.md`、`intrusive-tier.md`。
- 2026-12-14（main 合入 worker 改版后的测试夹具适配）：主循环不再下发 `expose_tools`，
  `document/html/unified_search` 收进 `task` worker；`targets/xhan_helper/fake_llm.py`
  改为「主循环直接调固定工具 → task.run 带 groups → worker 内调组工具 → `<worker_result>`」，
  并还原 ctxflow / worker brief 的两层 XML 转义、objective 只取 `<user_query>`（避免注入
  上下文把 brief 顶到 500 字符上限）。`test_fake_llm.py` +3（worker 分流 / objective 截取 /
  文档+灵阅连做）。同时修两处真实往返用例的脆弱断言：`journey_02` 的灵阅卡改查消息
  `artifacts` + 右栏列表（两张卡在窄栏会收成叠卡，AX 查不到被叠的那张），`journey_07`
  改走 `task(content)`；`test_new_tab_tile` 起始页未重算 tile 时关掉重开一次。
  套件 278（240 函数），fast 225 / ship 225 / regress 278 / safe 205。
  影响文件：`targets/xhan_helper/fake_llm.py`、`tests/xhan_helper/test_fake_llm.py`、
  `CASES.md`、`suite.json`、`README.md`、`uitest-explained.md`、`ui-coverage-roadmap.md`。
- 2026-12-14（B10 收口）：最终代码上 **fast 225 全绿**（`20261214-174310`）、
  **deep 53 全绿**（`20261214-182033`）、**完整 regress 278 全绿**（`20261214-225507`，
  0 重跑 / 0 flaky）。前一晚 deep 唯一 flaky 是 `journey_05` 的测试兜底 bug
  （`pytest.fail` 抛的不是 `AssertionError`，补记指令从未发出），已修并单跑验证。
  B10 关闭；B11 批次 B/C/D 随后于 2026-12-15 完成；B12 唯一 `uitestd` 设备队列同日实现并做过真机验收，
  见 [`uitestd.md`](uitestd.md)。
- 2026-12-15（侵入档批次 B/C/D）：`set_value_native` 写 AX value 后 SwiftUI `TextField`
  绑定不更新（「搜索」按钮仍禁用），按预案加桥命令 `set_panel_search`（文档/账单/灵阅，
  直接调面板 VM 的 `search`），7 条搜索用例移 safe（清空按钮等 UI 路径仍走 AX）；
  桥新增 `set_font_scale`（0.7–1.5 校验）与 `set_draft_text`（当前聊天 tab 草稿），
  3 条用例移 safe；设置页外观去掉 `focus/activate` 纯 AX 点击通过，1 条移 safe。
  共 11 条移 safe：侵入档 40 → 29（28 个测试函数）；`--fast` 234 / `--ship` 225
  （207 safe + 18 独占）/ 安全档 207 / `--deep` 44 / `--regress` 278（278 条不变）。
  验证：移档 11 条 + 桥能力 1 条单跑 **12 passed / 132.8s**
  （`.opencode/html/uitest-p0b/20261215-b11-moved/pytest.log`）；全量 `--fast`
  （`20261215-083444`）首次 233/234 通过，1 条 flaky `test_panel_artifact_row_opens_reader`：
  `test_artifact_pagination_loads_more` 移入 fast 后暴露共享 `ArtifactViewModel.keyword`
  泄漏（原先只在侵入独占档），已补清搜索并让测试桥 `panels.artifacts.keyword` 报真实
  `vm.keyword`，配对回归 2 passed / 26.7s（`20261215-b11-pair3`）；完整 fast 复跑留夜间。
  影响文件：`XHTestBridge.swift`、`drivers/bridge_client.py`、
  `tests/xhan_helper/test_{a11y,artifacts,bills,browser_bridge,documents,panel_states,session,settings,visual}.py`、
  `intrusive-tier.md`、`state-map.md`、`README.md`、`CASES.md`、`uitest-explained.md`、
  `ui-coverage-roadmap.md`。
- 2026-12-17（磁盘治理 / bug 096）：修复 CEF `code_sign_clone` 无清理（`cleanup_slug` 按实例生命周期清该
  slug 克隆与 url_fetcher、等进程退出、活跃跳过；`clean.py` 全局只扫测试前缀 + 活跃保护）；`clean.py` 默认
  保留共享 SourcePackages/CEF/daemon locks，纳入 TMPDIR 残留（peekaboo-see / xh-cef-*-probe / 测试前缀
  url_fetcher）；后端单份缓存覆盖（`xhan-helper` + `xhan-helper.key`）、报告留最新 1 份 + `latest` 软链、
  worker TMPDIR 指向分支 `.opencode/uitest/tmp` 跑前/跑后清空；每分支默认 4G 预算（`workspace.py enforce`，
  顺序 tmp → 旧报告 → 后端缓存 → DerivedData，超限仍超拒绝开跑）与 `uitestd status --disk [--json]`。
  详细表现/根因/验收见 `docs/bugs/096-cef-code-sign-clone-disk-leak.md` 与
  `docs/bugs/096-cef-code-sign-clone-disk-leak.html`。
- 2026-12-19（fast 运行问题 / bug 097）：`test_targeted_main_manifest_and_env` 隔离 `ROOT`（不再清共享分支
  tmp 级联 35+ 错误）；`test_uitestd._env` 清理外层注入的运行标记（`XHAN_INSTANCE_LOCKED`/gate/targeted/
  sharded/system-tmpdir/queue 等），并补直接跑 `workspace.enforce` 回归测试；ResourceGuard 构建期忽略
  swapout 抢占、仅 `mem_free < 8%` 极端不足触发，`pressure_reason` 写入真实触发阈值与
  mem/swap/load 样本；`terminate_group` 按进程树清改 session 的子孙；`build_instance.sh` 加
  `xcodebuild -jobs`（≤12GB 减半，`XHAN_UITEST_XCODE_JOBS` 覆盖）。详见
  `docs/bugs/097-uitest-fast-tmpdir-memory-guard.md`。

- 2026-12-21（看门狗误报修复 + 非 UI 用例分层，bug 099）：`UserActivityWatch` 增加「注入进行中」计数 + 锁（`begin_injection`/`end_injection(cooldown=3s)`，`_run` 先读 idle 再锁内复查抑制）；`native.py` 用 `_suppress_user_activity()` 包住 agent/peek 物理命令、`activate()` focus 与统一 `_run_system_events()` 的 Esc/退出全屏/Dock 点击；`conftest.py` 重试循环每个 attempt 重新 arm/cancel 超时；`coordinator.py` 默认超时 targeted/ship/intrusive/regress/deep=300s、safe/fast=180s。新增 `no_app` marker，204 条既有非 App 用例（加 21 条新增单测后实际 225）路由到 `api` worker（`--no-app --fake-llm --own-server`），`test_ui_contracts.py` 2 条（AX/bridge state）留 UI 分片；`--fast` 对 no_app 应用 slow 过滤。现套件 382（338 函数）：safe 311 / fast 338 / ship 329 / intrusive 29 / deep 44 / regress 382（app 118 + exclusive 29 + api 233 + meta 2）。详见 `docs/design/uitest-watchdog-tiering/design.md`。

## UI 覆盖路线图（2026-12-11，已拍板）

P0/P1/P2 的缺口、批次、预算与验收标准见
[`ui-coverage-roadmap.md`](ui-coverage-roadmap.md)。本轮只覆盖 macOS；数据工厂只写自起
测试 SQLite / 测试实例数据根，故障注入走本地 HTTP 代理，不引入像素基线。

## AGENTS.md 影响

- 客户端约定（agent 不跑 xcodebuild / UI 验收触发）：`build_instance.sh`、`user_idle.py` 路径改为 `targets/xhan_helper/`、`drivers/`。
- 客户端 · UI 测试：新增浏览器真实界面 6 条（`test_browser_surfaces.py`，起始页 DOM 走 CEF CDP + Playwright，收藏/历史/下载面板走 AX + 只读桥 `browser_data`）。
- 文档地图 / 测试约定：UI 用例人话目录在 `client/xHelper/scripts/uitest/CASES.md`，新增/改名用例需同步生成。
- 多实例排查入口：`run_uitest.sh --doctor`（只读列出 prod/dev/uitest 归属、桥端口、双开/残留）。
- 并行门入口：`run_parallel.sh`（`drivers/coordinator.py` + `uitest.json` 的 `app_slots`；按机器用 `--slots` / `XHAN_UITEST_APP_SLOTS` 调）。
- 测试驱动：列表分页改 AX 语义滚动（`find --role scrollarea` 多候选 + Scroll），不再依赖物理滚轮/PiP；侵入档 43 条（菜单/确认框/设置/字号/a11y 等）。
- 新增用例组：B7 破坏性操作/设置、B8 a11y/视觉、B9 100 条大数据/会话安全（`test_destructive/settings/a11y/visual/scale/session.py`）。
- 分层门：`--fast`（非侵入、非 slow，2 slot，目标 ≤6 分钟）/ `--intrusive`（43 条）/
  `--deep`（fast 差集：侵入 + slow）/ `run_nightly.sh`（按 fast 结果选档，不等空闲）；
  完整 `--regress` 只在夜间/发布前跑。
- 触发口径：侵入档与完整门（`--ship` / `--regress`）只在用户给出明确信号后跑；修失败先跑受影响分片，不把完整门当调试循环。
- release 收口时更新 `AGENTS.md` 里的 UI 套件条数（当前 `--fast` 287 / `--ship` 276 / `--regress` 320；安全档 263；侵入 24；deep 33）。
- 状态基线（Phase B）：teardown 按会话基线归位，残留按失败算；`XHAN_UITEST_STATE_GATE=0` 关闸、`XHAN_UITEST_STATE_PROBE=0` 整体关闭；字段语义见 `docs/design/mac-apps/browser-uitest-harness/state-map.md`。
- 磁盘/构建缓存：`XHAN_UITEST_MIN_FREE_GB`（默认 15）、`make uitest-clean`、后端单份缓存
  `.opencode/uitest/cache/backend/xhan-helper`（`xhan-helper.key`）、per-worktree `.opencode/uitest/DerivedData`、
  分支工作区默认 4G 预算（`branch_budget_gb` / `XHAN_UITEST_BRANCH_BUDGET_GB`）、`uitestd status --disk`；
  CEF `code_sign_clone` 按测试实例生命周期由 `cleanup_slug` 清；`clean.sh` 默认不删共享缓存与 daemon locks。
- 构建并发：`XHAN_UITEST_XCODE_JOBS`（≤12GB 默认核数减半）；资源守卫构建期忽略 swapout 抢占（仅
  `mem_free < 8%` 极端内存不足），worker 开跑后恢复原阈值；`terminate_group` 清整棵进程树。
- 2026-12-21（看门狗 + 非 UI 分层）：`--fast`/`--safe`/`--ship`/`--regress` 计数更新为 338/311/329/382；
  非 App 用例由 `api` worker（`--no-app --fake-llm --own-server`）执行，`no_app` 标记 + 看门狗冷却/超时口径
  需在 release 收口同步。
- 2026-12-22（基准 app 按指纹复用 + 定向默认不自动重跑）：`coordinator.run_build` 按
  `targets/xhan_helper/config.py::APP_BUILD_INPUTS`（xHelper/Shared、xHelperMac、CEF、pbxproj、
  workspace/Package.resolved、xHelperMac.xcscheme、Local.xcconfig、CEF 版本三件套、
  fetch-cef/check-cef-version/run_uitest/build_instance 脚本、本地 beautiful-mermaid 的
  Package.swift/Sources）内容 + `xcodebuild -version` 与 `DEVELOPER_DIR` 计算构建指纹，命中
  `.opencode/uitest/cache/base-build.json` 且实例清单、worktree（绝对路径且一致）、app 可执行
  权限、Info.plist bundle id（含损坏 XML）、CEF framework 二进制与 Helper 可执行文件都通过校验时
  跳过 `run_build`（写跳过日志与空 `gate.json`；`XHAN_UITEST_FORCE_BUILD=1` 强制重建；构建前清
  缓存、失败不留指纹；复用旧 app 时刷新清单 `commit`/`reused_at`；缓存损坏/清单坏/plist 坏/git
  读 HEAD 失败均打日志并降级）。`--ship`/`--regress` 始终走完整代码门 + 构建，不凭缓存跳过，
  避免跳过代码门假绿。
  retry 优先级在 `settings.resolve` 统一为 `--retry` > `XHAN_UITEST_RETRY_FAILED` /
  `uitest.local.json` 的 `retry_failed` > 模式默认（targeted=0，其它取 `uitest.json`，默认 1）；
  `coordinator` 直接入口与 `uitestd submit` 快照同口径，`mode=targeted` 在无显式覆盖时默认 0。
  按改前一轮 53s 构建 / 失败重跑 ~57s 估算，同代码重复提交与失败调试各可省掉这部分等待
  （本机复跑实测待在屏幕解锁后补）。合并 Tier A/B 后当前套件 320（294 函数）：safe 263 / fast 287 / ship 276 /
  intrusive 24 / deep 33 / regress 320（app 75 + exclusive 24 + api 219 + meta 2）。影响文件：
  `drivers/{coordinator,uitestd,settings}.py`、`targets/xhan_helper/config.py`、
  `tests/xhan_helper/{test_coordinator,test_uitestd}.py`、`README.md`、`CASES.md`、
  `suite.json`、`coverage.md`、本文件。
- 2026-12-22（移除 HIDIdleTime 看门狗与空闲门）：删除 `drivers/user_idle.py`、运行中暂停/重跑循环、
  物理注入抑制、侵入开跑前空闲守卫、`uitestd` 的 `waiting_user` 门与 `run_nightly.sh` 等空闲；
  测试不再检测用户活动，侵入用例直接跑。新增 `uitestd stop`（取消当前 running job，不用 id），
  提示蒙版与 `submit` 提示中止命令。当时套件 364（326 函数）：safe 293 / fast 320 / ship 311 /
  intrusive 29 / deep 44 / regress 364（app 118 + exclusive 29 + api 215 + meta 2）。

- 2026-12-22（UI 用例精简 Tier A）：按只读逐条审计合并/删除 45 条真 App/UI 用例（152→107）：
  - 首页参数化收口：`test_home_card_opens_panel` 5→1 循环、`test_home_recent_row_opens_detail` 3→1 循环（省 6）；
  - `test_surfaces.py` 只留书架 1 条（省 4）；删除 `test_scale.py` 3 条 100 条大数据量（分页追加由 `test_documents`/`test_bills`/`test_images` 分页用例覆盖）；
  - `test_layout.py` 宽度矩阵 5 档并入 `test_bug_034_topbar_clears_card`（并补 1036×424，共 7 参数），删除 `test_layout_sidebar_width_limits`（测桥入参）；
  - `test_browser_bridge.py` PDF 的 `open_file` 并入 HTML 兼容引擎用例；`08/09/10/11` 与 `test_ui_contracts.py::test_state_bridge_fields` 并入 `test_01`；`test_ax_inventory` 吸收 `native_00`（`ax.json` 补 `chat.mode`/`chat.fullscreen`，并断无 `engineSwitch`）；`native_01`/`native_09` 删除、`native_03` 并入 `native_04`；
  - 小合并：`chrome_sidebar`→`chrome_close_tab`、`deep_01`→`native_02`（补顶栏 5 入口 + `browser.closeAll`）、`deep_02`→`settings appearance`（补后台打开/加载/关闭前台断言）、`deep_03`→`conversation_dropdown_switches`（⌘⇧↑/↓ 用种子会话替代真实 LLM）、`input_mode`→`ephemeral`、`input_send_disabled`→`attachments_tray`、`bills_owner`+`panel_bill_filter`→`bills_filters`、`book_opens`→`bookshelf`、`page_tiles`→`tile_navigates`、`downloads_empty`→`history_panel_clear`、`topbar_color_scheme`→`settings appearance`；`panel_states` error_retry 4→2（账单/图片）、loading 2→1（账单）、账单/文档搜索空态并入各自搜索用例。
  Tier A 时套件 324（298 函数）：safe 261（55 App + 206 api）/ fast 287（70 App + 215 api + 2 meta）/ ship 276（55 App + 15 exclusive + 206 api）/ intrusive 25 / deep 37 / regress 324（82 App + 25 exclusive + 215 api + 2 meta）。
  影响文件：`tests/xhan_helper/{test_home,test_surfaces,test_scale,test_layout,test_browser_bridge,test_ui_contracts,test_native_ui,test_window_chrome,test_deep_probe,test_input_bar,test_bills,test_panels,test_books,test_browser_surfaces,test_settings,test_panel_states,test_documents,test_conversations}.py`、`targets/xhan_helper/baseline/{ax,layout-bugs,suite}.json`、`coverage.md`、`CASES.md`、`README.md`。验证与 reviewer 记录见交付（只跑受影响 targeted）。

- 2026-12-22（UI 用例精简 Tier B）：第二刀精简残留真 App/UI 用例与侵入档：
  - `test_visual.py` 整文件删除（2 条：浅/深色三页截图留证 + 窄窗长标题大字号不溢出；外观切换/持久化已由 `test_settings.py` 覆盖，字号/几何底线由 `test_a11y.py` / `test_layout.py` 覆盖）。
  - `test_images.py`：`test_image_lightbox_opens_and_closes` + `test_image_delete_unreferenced` 合并为 `test_image_lightbox_and_unreferenced_delete`（6 → 5）。
  - `test_journeys.py`：删除旧文档创建打开、图生图、灵阅卡 3 条；push-card 旧 5 条（08–12）合并为 3 条——`test_journey_08_push_all_card_types_and_reload`（四类卡字段/只读/点击 + 重载保留）、`test_journey_09_push_worker_and_plan_mode`、`test_journey_10_push_card_guardrails`（12 → 7，L5 push-card 覆盖不降）。
  - 侵入降级：`test_deep_04_browser_history_and_reload` 移 safe（去掉 intrusive 与物理剪贴板/键盘 `_navigate`，改 `browser_tool` + `select_tab` + `agent_browser_click` 点 `#next`/`#reload`，`conftest.py` 的 `page2.html` 补 `#reload` 链接）；`test_native_05_open_file_panel` 保留 intrusive 但加 `@pytest.mark.regress`：不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）。
  - Tier B + 合入基准 app 缓存/定向 retry 后当前套件 **320**（294 函数）：safe 263（53 App + 210 api）/ fast 287（66 App + 219 api + 2 meta）/ ship 276（53 App + 13 exclusive + 210 api）/ intrusive 24 / deep 33（24 侵入 + 9 slow）/ regress 320（75 App + 24 exclusive + 219 api + 2 meta）。
  影响文件：`tests/xhan_helper/{test_visual.py（删除）,test_images.py,test_journeys.py,test_deep_probe.py,test_native_ui.py,conftest.py}`、`targets/xhan_helper/baseline/{suite.json,coverage.md}`、`CASES.md`、`README.md`、`docs/design/mac-apps/browser-uitest-harness/{uitest-explained.md,intrusive-tier.md,design.md,ui-coverage-roadmap.md}`、`docs/design/image-generation/design.md`、`docs/design/push-card/test-plan.md`。仅做静态/collect 校验（`py_compile` / `pytest --collect-only` / `catalog --check` / `inventory check --regress` / `git diff --check`），未跑 App/UI 作业。
