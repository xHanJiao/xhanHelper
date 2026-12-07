# 设置页收敛（云模式）· 本地版退出设置

> 2026-12-06 定稿。用户拍板：本地版完全删除（设置里不再出现；代码清理另开一轮）、WK 兜底不动、浏览器默认 CEF、服务地址完全删除（含环境变量覆盖）。
>
> 估算（开工）：5 面 / 2 缝 / 2 次真机往返 / 3 个待拍 → 6–10h

## 1. 目标

| # | 目标 |
|---|---|
| G1 | macOS 设置页只留真设置：外观 / 语音 / 提醒（含日历）/ 文件与权限 / 维护 |
| G2 | 原「内容与工具 / 关于我 / 浏览 / 帮助」里的功能入口不消失：全部进右栏首页右下角「更多」菜单 |
| G3 | 服务地址完全删除；正常构建不再读 `xhan_server_url`（iOS Debug 与 UI 测试实例保留逃生口） |
| G4 | 正常构建禁用本地后端模式（仅 DEBUG UI 测试实例保留本地 SQLite 后端）；本地版代码清理另开一轮 |
| G5 | 浏览器默认 CEF，删除设置页内核开关与地址栏「换内核」；一次迁移清掉旧默认内核与站点偏好；WK 自动兜底（非 http/PDF/CEF 起不来）不动 |

## 2. 非目标

- 不删除 `LocalBackendManager` / onboarding / Touch ID / 本地备份 / `APP_ENV=local` / 打包脚本的代码（另开一轮清理）。
- 不清理 WK 自动兜底路径（PDF、非 http(s)、CEF 初始化失败）。
- 不改 iOS 设置页（`client/xHelper/xHelper/Shared/Views/SettingsView.swift`）。
- 不改后端 / DB。
- 不做设置页 Tab 化或侧栏化。

## 3. 设置页最终结构

```
外观
语音（voiceReady 时显示）
提醒
  提示音 / 久等回复完成提示音 / 久等阈值
  提醒与日历：同步开关 / 权限 / 已写入条数与清理
文件与权限
  授权目录 / 添加
  高级（可展开）：敏感文件豁免、Agent 工作区、工具输出溢出目录
维护
  清除本地缓存 / 退出登录
```

删除：连接（本地后端开关 / 服务地址 / 浏览器内核 / 清除站点偏好）、本地服务（模型密钥 / 状态 / 备份恢复 / 开发者数据）、内容与工具、关于我、浏览、帮助、独立缓存段、DEBUG 账号段。

## 4. 右栏「更多」菜单

`SidebarHomeView` 右下角悬浮 `Menu`（60×60pt 白霜圆角方钮、连续圆角 16pt、三颗 6.5pt `appAccent` 点；2026-12-07 从 30pt material 圆 + `ellipsis` 改来）：

| 组 | 项 | 动作 |
|---|---|---|
| 内容 | 记忆 / 事件 / 智能体 / 监控看板 | `RightSidebarManager.openPanel(...)` |
| 查看 | 备忘 / 已归档会话 | 面板 / `ArchivedConversationListView` sheet |
| 工具 | 我的画像 / 诊断日志 / 快捷键 | 对应 sheet |

- 只出现在首页；不挂到网页/文档 tab，避免遮挡正文。
- 首页内容底部预留 96pt（60pt 按钮 + 16pt 底距 + 20pt 缓冲），最后一张卡可滚到按钮上方。
- 画廊/设置里的「我的画像」归属：从设置移到「更多」菜单（sheet），沿用 `SettingsCard` 风格。
- 「账单记录」设置里那条是首页卡/账单面板的重复入口，直接删。

## 5. 服务地址与本地模式

- `DeviceManager.baseURL`（macOS）：`LocalBackendManager.isActive` 时走本地；否则正常构建只连 `defaultBaseURL`（Debug=localhost:8080 / Release=云端）。
- 正常构建（含 Debug 非测试实例）**不再读** `xhan_server_url`。仅 `LocalPaths.instanceSlug != nil` 的 UI 测试实例保留 override，供 `XHAN_UITEST_DEV_SERVER` / `--allow-foreign-server` 使用；iOS Debug 保留。
- `LocalBackendManager.isActive`：DEBUG UI 测试实例保留原逻辑（本地后端或 remote server）；其余一律 `false`。本地后端不再被启动，onboarding / Touch ID / 锁屏在正常构建不可达。
- `LocalBackendPreference`（`xhan_use_local_backend`）不再有消费方，删除；旧 UserDefaults key 留着无效果。

## 6. CEF only

- `BrowserEngineRouter.defaultEngine` 恒为 `.cef`；`defaultEngineKey` 只作为迁移时要清的旧 key。
- 新增一次性迁移 `migrateToCEFOnlyIfNeeded()`：清 `EnginePreferenceStore`、`EngineHintGate`、旧 `defaultEngineKey`，写迁移标记（按 env 后缀）。在 `ContentView.onAppear`（macOS）调用。
- 删除设置页内核 Picker / 清除站点偏好按钮。
- 删除地址栏 `engineSwitchButton`（`browser.engineSwitch`）；`engineNoticeBar` 的自动兜底提示保留（主引擎不可用 / 编解码提示）。
- 测试桥 `set_engine` / `reset_engine_preferences` 保留（测试用）；`BrowserToolProvider` 的 `engine` 参数保留为兜底/测试能力，默认 CEF。
- WK 兜底路径不删：非 http(s)/PDF → compat；CEF 初始化失败 → compat。

## 7. 代码改动

| 文件 | 改动 |
|---|---|
| `client/xHelper/xHelperMac/App.swift` | `MacSettingsView` 重写：删连接/本地服务/内容与工具/关于我/浏览/帮助/内核/缓存独立段；合并提醒与日历、文件权限高级、维护；删 `BrowseRow`、`panelButton`、`openRightPanel`、`serverURL`/`useLocalBackend`/`browserEngine` |
| `client/xHelper/xHelper/Shared/Views/SidebarHomeView.swift` | 首页底部留白 + 右下角 `HomeMoreMenu`（macOS-only，含 panel + sheet） |
| `client/xHelper/xHelper/Shared/Services/LocalBackendManager.swift` | `isActive` 正常构建恒 false；测试实例保留；删 `LocalBackendPreference` 读取 |
| `client/xHelper/xHelper/Shared/Services/LocalPaths.swift` | 更新服务地址注释；删 `LocalBackendPreference` |
| `client/xHelper/xHelper/Shared/Services/DeviceManager.swift` | macOS 正常构建忽略 `xhan_server_url`；测试实例/iOS Debug 保留 |
| `client/xHelper/xHelper/Shared/Services/BrowserEngineRouter.swift` | 默认 CEF；新增迁移；更新注释 |
| `client/xHelper/xHelper/Shared/Views/BrowserTabView.swift` | 删地址栏换内核按钮 |
| `client/xHelper/xHelper/Shared/Views/ContentView.swift` | macOS `onAppear` 调迁移 |
| `client/xHelper/scripts/uitest/tests/test_native_ui.py` | 删 `browser.engineSwitch` 标识断言；引擎用例改为「默认 CEF + 按钮不存在」 |
| `client/xHelper/scripts/uitest/baseline/ax.json`、`suite.json` | 同步删/改名 |
| `docs/design/right-sidebar-home/design.md` | 追加「2026-12-06 入口反向迁移」 |
| `docs/design/right-sidebar-unified-tabs/design.md` | 入口映射「设置内容与工具」→「首页更多」 |
| `docs/design/user-profile-v2/design.md` | 画像入口改为右栏首页「更多」sheet |
| `docs/design/mac-apps/browser-chromium-migration.md` | 追加「CEF only + 迁移 + 地址栏开关删除」 |
| `docs/design/mac-apps/settings-sheet-style.md` | `BrowseRow` 容器改为首页「更多」菜单 sheet |
| `AGENTS.md` | 本地模式仅测试实例、浏览器无手动兼容开关、HTML 默认批注规则 |

## 8. 测试与验收

纯逻辑 / 单测：

- `BrowserEngineRouter.defaultEngine == .cef`；非 http(s)/nil 的兜底仍为 `.compat`；迁移只清一次（`testCEFOnlyMigrationRunsOnce`，含 UserDefaults 还原）。
- `HomeMoreMenu` 的 9 项是 UI 接线，不设纯逻辑单测；手工点一遍（UI 门不覆盖设置/菜单，作为交付风险记录）。
- Swift 纯逻辑测试：`cd client/xHelper && swift test`。
- `swiftc -typecheck` macOS + iOS（真实参数，见 AGENTS）。

UI 验收：

- `client/xHelper/scripts/uitest/run_uitest.sh --ship`；exit 0 = PASS；exit 3 = UI 未验（记录原因）。
- 原生引擎开关用例改为「不传 engine 也默认 CEF + 地址栏无换内核按钮」；测试桥 `set_engine` 兼容兜底仍通过。
- 手工：设置页只出现 5 段、无被删入口；首页「更多」能打开 9 项；地址栏无换内核；旧 `defaults` 偏好被清；PDF/非 http 仍走 WK。

## 9. 风险

- **本地模式禁用**影响双击 app 的离线用户：正常构建会回到登录/云端。用户已拍板删除本地版；代码清理另开一轮。
- **服务地址**正常构建不再可改；仅 UI 测试实例/iOS Debug 保留。旧 key 无效果。
- **旧站点偏好**迁移清空后不可恢复；用户已接受「全部 CEF」。
- **WK 兜底保留**与「WK 弃用」并不矛盾：兜底是自动路径，不是用户切换。
- `run_uitest` 可能因引擎开关用例/baseline 改动需要重新生成；原生测试数保持 53。

## 10. 后续变更

### 2026-12-06 · 实现落地

- `MacSettingsView` 已收敛为 5 段（外观 / 语音 / 提醒含日历 / 文件与权限 / 维护）；连接、本地服务、服务地址、浏览器内核、内容与工具、关于我、浏览、帮助、独立缓存段、DEBUG 账号段全部删除；`BrowseRow` 删除。
- 右栏首页右下角新增 `HomeMoreMenu`（macOS-only）：记忆 / 事件 / 智能体 / 监控看板 / 备忘 / 已归档会话 / 我的画像 / 诊断日志 / 快捷键（面板走 `openPanel`，其余主窗 sheet）。
- `LocalBackendManager.isActive` 正常构建恒 `false`；仅 DEBUG `instanceSlug` 测试实例保留本地 SQLite 后端。`LocalBackendPreference` 删除；正常 macOS 不再读 `xhan_server_url`（iOS Debug / 测试实例保留）。
- `BrowserEngineRouter.defaultEngine` 恒 `.cef`；`migrateToCEFOnlyIfNeeded()` 一次性清旧 key / 站点偏好 / 提示计数；设置页内核 Picker、清除站点偏好、地址栏 `browser.engineSwitch` 删除；WK 自动兜底保留。
- 评审：第 1 轮 MINOR（2 P2 + 3 P3，已修 P2/P3）；第 2 轮 PASS（剩 3 个 P3 记录）。详见 `../../code-review/settings-cloud-only/2026-12-06.md`。
- 验证：`swift test` 全绿；macOS typecheck 无 error；`run_uitest.sh --ship` **53 passed**（`.opencode/html/uitest-p0b/20261206-185234/report.html`）。iOS typecheck 未跑（无 DerivedData）。

### 2026-12-07 · 首页「更多」按钮放大

- **决定**（用户拍板）：右下角「更多」从 30pt material 圆 + SF `ellipsis`（远景下几乎看不见）改为 60×60pt 白霜圆角方钮（连续圆角 16pt、0.5pt 描边、外阴影）+ 三颗 6.5pt `appAccent` 圆点；浅色白提亮 42%→10%，深色 12%→4%，深色阴影用白 7% 浮起。
- **位置**：悬浮 `trailing 16→18`、`bottom 14→16`；首页滚动内容底部留白 `64→96`。
- **实现坑**：macOS 的 `Menu` 只把 label 当图标渲染，会剥掉材质/容器（自定义 label 直接不显示）。外观层因此放在 Menu 下的 `ZStack`，Menu 用透明 label + 60pt 外框只承担点击与弹出。
- **热区坑**：Menu 的点击热区跟着 label 实际渲染出的像素走 —— label 若是 `Color.clear`（或只画了圆点），热区就只有那一小块。修复：label 用 1‰ 透明度的实心矩形占满 60×60（肉眼看不出，但有像素），配 `.menuStyle(.button)` + `.buttonStyle(.plain)`。
- **影响文件**：`client/xHelper/xHelper/Shared/Views/SidebarHomeView.swift`（`HomeMoreMenu` + `HomeMoreButtonLabel`）。
- **验证**：macOS / iOS `swiftc -typecheck` 0 error；`build_instance.sh` 测试实例确认按钮渲染、AX 命中区 60×60、菜单能弹出（浅色）；深色观感待真机。热区修复用同结构独立靶（`hitprobe`）以真实鼠标点击验证：四角均可弹出菜单；测试实例因用户 App 全屏占前台，无法做真实点击复验，最终以真机为准。

