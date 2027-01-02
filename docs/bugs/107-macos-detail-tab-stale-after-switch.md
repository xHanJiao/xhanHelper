# 107 右栏文档 / 灵阅详情 tab 切走再切回正文不刷新

- 状态：**已修**（2027-01-02）；3 条新增 UI 用例已真机通过（job `job-20270102-215234-2356`）
- 发现：2027-01-02（统一 tab 重构后）
- 关联：`docs/design/right-sidebar-detail-refresh/design.md`；`docs/design/right-sidebar-unified-tabs/design.md`、`docs/design/document-highlight-annotation/design.md`、`docs/design/html-artifact/design.md`

## 问题表现

macOS 右栏打开一篇文档（tab A）→ 切到别的 tab → 期间聊天里 agent 或另一端改了这篇文档 → 再切回文档 tab A，正文仍是打开时的旧内容，必须关掉 tab 重开。灵阅详情同类：切走期间页面被改（SSE 漏事件 / App 后台 / 跨端改动 / 从列表或首页点回旧 tab）后，切回仍是旧页面。

## 根因

统一 tab 重构 `5bae4d26` 留下的缺口：

1. `DocumentTabView` 把打开时的 `Document` 快照存在自己的 `@State document`。
2. 切走时 `syncActivation(false)` 把共享的 `viewModel.openDocument` 清成 nil。
3. 轮末刷新挂在 `DocumentFullView` 上，调 `DocumentViewModel.reloadOpenDocument()`；后者只看 `openDocument?.id`，为 nil 直接 return。
4. 切回来时 `syncActivation(true)` 只是把本地旧快照写回 `openDocument`，没有任何网络请求；`.onChange(of: viewModel.openDocument)` 只做同 id 覆盖。

面板级治理只管列表（30s TTL + stale pill），不管详情正文；详情刷新（划线批注 D19）绑在旧单 `openDocument` 模型上，非激活时 `openDocument == nil` 通知空转，再激活又只写回旧快照。

灵阅侧：`ChatViewModel` 在 `html` 工具 `create/patch` 的 `tool_result` 时调 `reloadIfOpen`，但 `ArtifactOpenCoordinator.open()` 对已存在 tab 直接切过去、不拉取，切回没有其他回源入口。

## 最终方案

- **共享触发**：新增 `RightSidebarTabActivation.swift`（`onTabActivated(manager:tabID:perform:)`，基于 `RightSidebarManager.isTabDisplayed`，`onChange(..., initial: true)` 覆盖切换回 / 重挂载 / 分屏任一侧可见）；可见性判定抽纯逻辑 `RightSidebarDisplay`。
- **文档**：`DocumentViewModel` 新增 `refreshDocument(id:)`（按 id 拉取，`DocumentRefreshGate` 同 id 后发起者胜出）、`DocumentNoticeGate` 同 id 失败提示只一次；删除全局单飞 `isDetailLoading`；404 统一清 `openDocument` + deselect + 不自动关 tab，且不再 `load()` 列表。`DocumentTabView` 接 `onTabActivated` 调 `revalidate()`；`DocumentFullView` 三条 macOS 触发加 `openDocument?.id == document.id` 守卫、左侧换篇走 `onSelectDocument` 回调。
- **灵阅**：`ArtifactOpenCoordinator` 改为 per-id `ReloadCoalescer` + `ReloadTitleStore` + `lastSpecIdentityByID`；`open` / `reloadIfOpen` / `revalidateIfOpen` 统一入口（首轮 mode 规则：`open` `.initial`，激活/事件 `.reload`；激活在飞吸收不续跑、不改标题）；`fetch` 只做网络 + 只读缓存，副作用全部在 post-await 双守卫之后；`.failed` 非终止走 `finish`，deleted / 首次无缓存失败 / tab 消失走 `cancel`；`ArtifactDetailView` 挂 `onTabActivated` 调 `revalidateIfOpen(id:)`。
- **范围外**：服务端 / API / ETag 零改动；书阅读 / 网页 tab 不接；列表面板 TTL 不动；tab 标题滞后不处理；iOS 灵阅 sheet 行为不变。

## 回归

- 纯逻辑 `RightSidebarRefreshCore` 27 条单测（`swift test --filter RightSidebarRefreshCoreTests`）。
- 新增 UI 用例（`pytest.mark.regress`）`client/xHelper/scripts/uitest/tests/xhan_helper/test_tab_refresh.py`：
  - `test_document_tab_refreshes_after_inactive_edit`
  - `test_document_tab_refreshes_after_remount`
  - `test_artifact_tab_refreshes_after_inactive_edit`
- 测试桥新增只读探针 `artifact_identity`（`XHTestBridge.commandNames` + `test_browser_bridge.py` 精确集合同步）；`suite.json` / `CASES.md` 已同步。
- 验证口径：本地 `swift test`、macOS / iOS `swiftc -typecheck`、`make ci`、`make ci-frontend`、uitest collect 自检均通过；3 条 UI 用例 2027-01-02 经 `uitestd submit --worktree . --only ... --wait --json` 真机执行，3 passed / 0 failed（job `job-20270102-215234-2356`，targeted 147s）。未跑 `--regress` 全量。
