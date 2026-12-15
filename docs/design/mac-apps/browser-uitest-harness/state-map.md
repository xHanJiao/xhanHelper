# UI 测试状态基线（StateMap v0）

- 日期：2026-12-12
- 状态：Phase B 已完成（自动归位 + 残留闸，2026-12-13 两轮 `--fast` 全绿）
- 关联：`docs/design/mac-apps/browser-uitest-harness/design.md`、`README.md`、`ui-coverage-roadmap.md`
- 目标：把“谁改谁还原”的口头约定，变成每条用例前后可 diff、可归属、可报告的数据

## 1. 它解决什么问题

用例之间的隐式状态传递：上一条留下的搜索词、面板 tab、窗口尺寸、主题、草稿，让下一条在错误世界里开始。
失败通常由下一条用例发现，重跑又会把证据擦掉；状态基线把失败从“下一条受害者”归到“上一条肇事者”。

它**不解决**：

- 动作太快 / 没等到布局稳定（L6，动作时间线）；
- 断言证据不足（L7，证据链）；
- 环境 / 基础设施分类（L0 / L2）；
- DB 数据本身（数据用唯一 marker + 一次性测试库隔离，另见 §7）。

## 2. 做在哪一层

级别 = 隔离单位 + 观测单位 + 失败归属单位。状态基线放在 **L5 用例级**。

| 层 | 本步动不动 | 理由 |
|---|---|---|
| L1 run | 不动 | 每次 run 有独立 App / 后端 / SQLite / 测试用户 / 端口 |
| L2 job | 不动 | 泄漏按用例归属；协调器只聚合报告 |
| L3 instance | 只加只读字段 | `bridge.state()` 是现成观测口 |
| L4 module | 可选 | canonical baseline 可以按模块起点，第一版不做 |
| **L5 test** | **主战场** | setup 后 / teardown 后快照、diff、归属 |
| L6 step | 不做 | 时序问题用 `_wait_layout_stable` 这类判据 |
| L7 assertion | 不做 | 唯一 marker / 证据链是后续步骤 |

## 3. 定义语义的四条规则

1. 一条用例能改它吗？不能 → 不进 StateMap。
2. 后面的用例会依赖它吗？不会 → 只做失败现场，不做基线。
3. 静止后它还稳定吗？不稳定 → 归到 L6 quiescence，不进 hash。
4. 它有 reset 路径吗？没有 → 先标 `no-reset`，Phase C 再补；不能直接门禁。

另外两条排除：

- **派生态不存**：顶栏降级、layout 探针、卡片宽度；
- **数据内容不混进 UI 状态**：消息列表、文档/账单行、历史记录，属于 data footprint。

## 4. StateMap v0

### A. 窗口与布局

| key | 说明 | 默认政策 | 现有 reset / 缺口 |
|---|---|---|---|
| `window.content_width/height` | 测试会 resize | must_restore | `resize_window` |
| `window.min_width/content_min_width` | 窗口底线 | must_restore | 重置窗口后回落 |
| `sidebar.open` | 右栏开合 | must_restore | `set_sidebar_open` |
| `sidebar.pip` | 画中画 | must_restore | `set_pip(false)` |
| `sidebar.width` | 分隔线宽度（持久化） | must_restore | `set_sidebar_width` |
| `window.x/y` | 窗口位置 | ignore | — |
| `layout.*` | 派生几何 | ignore | 布局断言继续用现有探针 |

### B. 导航与侧栏

| key | 说明 | 默认政策 | 现有 reset / 缺口 |
|---|---|---|---|
| `sidebar.active_tab_id` | 当前右栏 tab | must_restore | 激活 home；缺 bridge 命令 |
| `sidebar.tabs` | panel/document/book/web/tool tab 集合 | must_restore | 桥的 `close_all_tabs` 只走 provider，关不到 panel/document/book；`RightSidebarManager.closeAllTabs()` 才全关 |
| `sidebar.split.*` | 分屏 tab 分区、左右 active、分隔宽 | must_restore | 已补只读字段；缺 reset |
| `sidebar.keptAlive/recentTabs` | 内部保活 | ignore | 用户不可感知 |

### C. 聊天会话

| key | 说明 | 默认政策 | 现有 reset / 缺口 |
|---|---|---|---|
| `chat.conversation_id` | 当前会话 | allowed（首轮报告后再定） | 新建会话；缺 bridge 命令 |
| `chat.mode` | work / plan | must_restore | UI 切换；缺 bridge 命令 |
| `chat.ephemeral` | 无痕 | must_restore | UI 切换 |
| `chat.full_trust` | 完全信任 | must_restore | UI 切换 |
| `chat.draft_text` | 输入框草稿 | must_restore | 已补只读字段；缺 reset |
| `chat.draft_attachments` | 待发附件 | must_restore | `set_draft_attachments(false)` |
| `chat.tab_ids/current_tab_id` | 聊天 tab 集合 / 当前 tab | must_restore | 缺 bridge 命令 |
| `chat.plan.*` | plan 目标/步骤/弹层状态 | must_restore | 已补只读字段；缺 reset |
| `chat.streaming/turn_active` | 忙态 | ignore / quiescence | 等它静下来再拍 after |

### D. 面板查询状态

| key | 说明 | 默认政策 | 现有 reset / 缺口 |
|---|---|---|---|
| `panels.documents.keyword` | 文档搜索词，关 tab 也不清 | must_restore | 已补只读字段；缺 bridge 清理命令 |
| `panels.documents.mode/audience/search_fields/active_tags` | 列表/词云/回收站、读者层级、标签 | must_restore | 同上 |
| `panels.bills.keyword/filter_*` | 关键词、分类、日期、owner | must_restore | 同上 |
| `panels.artifacts.keyword/mode/tags` | 灵阅搜索/模式/标签 | must_restore | 同上 |
| `panels.images.filter/selection` | 图源筛选、多选 | must_restore | 同上 |
| `panels.memories.mode/topic/selection` | 记忆云模式、主题、多选 | must_restore | 同上 |
| `panels.*.isLoading/errorMessage/列表数据` | 瞬时/数据 | ignore | 不进 UI 状态 |

这一域是最近 flake 的根：面板查询状态是 App 级共享的，不是 tab 级。关 tab 只是关视图，`DocumentViewModel.keyword` 还在。

### E. 浏览器

| key | 说明 | 默认政策 | 现有 reset / 缺口 |
|---|---|---|---|
| `browser.active_tab_id` | 当前网页 tab | must_restore | `close_all_tabs` |
| `browser.tabs` | tab 集合（id/engine/agent/owner） | must_restore | `close_all_tabs` |
| `browser.default_engine` | 默认内核 | must_restore | `reset_engine_preferences` |
| `browser.tabs.*.url/title/loading` | 导航/加载中间态 | ignore | 不进 hash |
| history / bookmarks / downloads | 数据，不是 UI 状态 | data footprint | `clear_data` / 数据工厂 |

### F. 外观、偏好、引导

| key | 说明 | 默认政策 | 现有 reset / 缺口 |
|---|---|---|---|
| `appearance` | system/light/dark | must_restore | 缺 bridge 命令 |
| `font_scale` | 字号 | must_restore | 缺 bridge 命令 |
| `launch_tips.*` | 首次启动贴士 | allowed（一次性） | `show_launch_tip` |
| `coach_seen` / onboarding | 引导已看 | allowed（持久化） | — |
| 设置/帮助 sheet | 打开态 | 归到模态域 | 关闭 sheet |

注意：`appearance`、`font_scale`、`sidebar.width`、PIP 位置/大小写 `UserDefaults`，可能跨 run 存活；session 开始时要有一次干净基线重置。

### G. 模态与浮层

| key | 说明 | 默认政策 | 现有 reset / 缺口 |
|---|---|---|---|
| `modal` | NSApp.modalWindow | must_restore（结束时必须为空） | 缺统一 dismiss |
| settings/help/share/confirm sheet | SwiftUI sheet | must_restore | `state.modal` 不一定包含 sheet |
| lightbox / file panel / popover | 阻塞输入的浮层 | must_restore | 缺统一探针 |
| toast | 瞬时提示 | ignore | — |

## 5. 执行模型

- 快照点：**所有 setup 完成 → 测试体 + teardown 全部结束**。
- 实现：`pytest_runtest_setup` / `pytest_runtest_teardown` 的 hookwrapper，不用普通 autouse fixture 的 `yield` 当拍点（fixture 顺序不稳定）。
- 每条 UI 用例前后各一次 `bridge.state()`；只读、不阻塞、不改变测试结果。
- 只对使用 `bridge` / `native` 等 UI fixture 的用例拍；API / meta 用例跳过。
- 探针自身失败只记 `probe_error`，不掩盖原失败，也不把绿色用例判红。
- 多个 App slot 并行时按 worker 分开记录，不跨 slot 归属。

流程：

```
pytest worker
  setup 完成 ──► before = normalize(bridge.state())
  测试体 + teardown ──► after = normalize(bridge.state())
       │
       ├─ drop_ignored(policy.ignore)
       ├─ diff(before, after) -> [{path, before, after}]
       └─ 非空/异常 -> <run>/state/leaks.jsonl
  session 结束 ──► <run>/state/meta.json（probed / leaks / errors）
```

## 6. 文件与开关

| 内容 | 位置 |
|---|---|
| 通用快照 / diff / 分类 | `client/xHelper/scripts/uitest/drivers/state.py` |
| xhanHelper 归一化 | `client/xHelper/scripts/uitest/targets/xhan_helper/state_adapter.py` |
| 字段政策 | `client/xHelper/scripts/uitest/targets/xhan_helper/state_policy.json` |
| 探针挂载 | `client/xHelper/scripts/uitest/tests/xhan_helper/conftest.py` |
| 报告卡片 | `client/xHelper/scripts/uitest/drivers/report.py` |
| 桥只读字段 | `client/xHelper/xHelper/Shared/Services/XHTestBridge.swift` |

控制面：

- 一个命令：`client/xHelper/scripts/uitest/run_parallel.sh --fast`
- 一张报告：`report.html` 的“状态基线（Phase B）”卡片
- 一个政策文件：`state_policy.json`
- 两个开关：`XHAN_UITEST_STATE_GATE=0` 只归位不拦；`XHAN_UITEST_STATE_PROBE=0` 整体关闭

## 7. 数据（DB）不在这层

状态基线只管 UI / 偏好状态，不 fingerprint 数据库内容。DB 侧现有策略：

- 自起测试后端：每次 run 一个带时间戳的 `OUT/backend-data/xhan_helper.db`，跑完随 run 作废；
- 外部 dev 后端：唯一 `UITEST` marker + 测试用户；断言只找自己的行；
- 计数敏感用例：按 marker 过滤、`finally` 显式删除，或单独模块/数据根；
- `fixtures.cleanup()` 是手动 CLI，不自动逐条跑。

## 8. 三阶段

### Phase A（本步）

只读探针 + 报告，不改门禁、不改用例、不做 reset。
产出：首轮泄漏清单（top 字段、top 肇事用例、probe_error）。

验收：

- `--fast` 仍全绿，运行时间增加 ≤5%；
- 注入一个泄漏能在报告里按肇事用例列出；
- 纯逻辑单测覆盖归一化 / diff / 分类 / 记录；
- 桥不可用 / App 崩溃只记 `probe_error`。

### 首跑结果（2026-12-12）

- 3 轮 `--fast --slots 3` 全绿：**208 条/轮，189–207s，0 重跑 / 0 flaky**；
- 探针：147 条用例快照，**0 probe_error**；
- 每轮有状态变化的用例 47–52 条、字段变化 133–139 个；
- 3 轮累计 top 字段（全部 `must_restore`）：
  - `sidebar.active_tab_id` 104 次
  - `sidebar.width` 33
  - `window.content_min_width` 32 / `window.min_width` 27
  - `browser.active_tab_id` 18
  - `window.content_width/height` 各 13
  - 面板 tab：`书架` 12、`账单` 9、`图片` 9、`文档` 8
- 注入泄漏验证：`test_document_audience_filter` 的
  `sidebar.active_tab_id` / `sidebar.tabs.panel:文档` 能在报告里按肇事用例列出。

结论：Phase A 的“先看清谁改了状态”已达成；Phase B 优先补
`sidebar.active_tab_id` / 面板 tab / 窗口尺寸的 teardown 清理。

### Phase B

字段政策定稿；`must_restore` 泄漏按失败算（套用 Step 1 的 flaky 口径）；补 top 泄漏的 teardown 清理。

实现（2026-12-13）：

- **归位目标是会话基线**，不是「本条用例前的状态」：Phase A 数据显示
  `sidebar.active_tab_id` 的 104 次变化里只有 21 次的 before 是 `home`，其余已被上一条用例弄脏；还原到 before 只会把脏状态传下去。基线在 `bridge` fixture 启动时（`reset_engine_preferences` + `close_all_tabs` 之后）拍。
- **只发差异命令**，分组固定：
  1. 退 PiP（`set_pip(false)`）；
  2. `close_all_tabs` 收掉标签集合 / active tab / split ids；
  3. 窗口尺寸（先关栏再量：开栏底线 822 会把窄窗口夹大）；
  4. 侧栏宽度（关着时临时开 → 设 → 关回去，再补一次窗口尺寸）；
  5. 开合回到基线；
  6. 引擎偏好（`reset_engine_preferences`）。
- **派生字段不硬卡基线**：`window.min_width` / `window.content_min_width` 没有 setter，
  是 `updateWindowMinWidth()` 的后果。归位后轮询「store == AppKit（±1）」+ 两次采样稳定
  （50ms 间隔、上限 2s），只验一致与稳定，避免长标题会话 / 顶栏安全网造成假红。
- **记录**：`leaks.jsonl` 的 `changes` 仍是「测完即测」（call 阶段快照）的真实泄漏；
  新增 `restore{ok,steps,error,detail}`、`residual`、`gate` 三个字段。
- **桥补齐**：`close_all_tabs` 改走 `RightSidebarManager.closeAllTabs(completion:)` 的全量语义
  （网页 + 面板/文档/书 + 回首页），并补 completion 供桥等待落定；原「语义不一致」缺口关闭。
- **闸**：`must_restore` 残留（派生字段除外）或归位失败 → teardown 记失败，走现有重跑 / flaky
  管线；`XHAN_UITEST_STATE_GATE=0` 关闭，`XHAN_UITEST_STATE_PROBE=0` 整体关闭。
- **报告**：卡片改为「状态残留用例（归位后，按失败算）」，摘要拆成「自动归位 N 条 / 残留 0 条」。
- `test_layout.py` 的本地 `_restore` 已删除：归位只有 `state_adapter.restore()` 一处实现。

验收：`--fast` 全绿、残留 0、`probe_error` 0；归位本身约 0.3s/条（21–24s/轮）。

验证（2026-12-13，274 条 / 2 slot）：

- 2 轮 `--fast --slots 2` 全绿：311/316s、302/320s；0 重跑 / 0 flaky；
- 每轮 76 条用例自动归位，残留 0、`probe_error` 0；归位总耗时 21–24s（约 0.3s/条）；
- 唯一「不可归位」字段：`appearance`（主题切换用例留下 light，只报告，不进闸）；
- 过程中修掉两个真问题：桥 `close_all_tabs` 原来只关网页 tab（面板 tab 残留）；退出 PiP 的迟到补宽会覆盖刚还原的窗口尺寸，归位改为「窗口不一致时补一次 resize 再收敛」；
- `DiagnosticReports` 无新增 `xhanHelper-*.ips`。

完整门（2026-12-13，274 条；safe 221 + exclusive 43 + api 10）：

- safe 221 全绿、API 10 全绿；独占档 41/43；
- `test_bug_resize_seam_drag` / `_limits` 首跑落空、重跑通过（known-flaky，
  见 [`docs/bugs/094`](../../../bugs/094-macos-sidebar-resize-handle-stale-position.md)），
  不计作 093 回归；
- 状态侧：127 条自动归位、残留 0、`probe_error` 0、归位 39s；
- 归位收敛容差从 2.0 / 1.0 收到 **0.5**，与残留闸的 diff 容差同口径
  （修 1377→1379 的 2pt 漂移被当噪声放过）；`test_state.py` 对应 +1 条。

### Phase C

`reset_ui_state`（或组合现有桥命令）+ canonical baseline；reset 后重新拍快照，验证真的干净；reset 失败按 infra 失败算。

## 9. 明确不做

- 不做动作时间线（L6）、唯一 marker / 证据链（L7）、失败分类 / flake 账本 / quarantine（L0/L2）；
- 不做像素基线；
- 不改产品业务逻辑；
- 不新增协调器作业；
- 不把 DB 数据混进 UI 状态；
- 不在 Phase A 让任何泄漏变红。

## 10. 已知缺口（Phase C 前）

- 桥还缺 reset 命令：`set_appearance`、清面板搜索/模式/筛选、切会话/模式/无痕/信任（`set_font_scale` / `set_draft_text` 已补，但尚未接入自动归位计划）；
- `sidebar.split.width`（分屏宽度）没有命令、`goHome()` 也不重置它；3 轮实测未出现，暂按报告处理；
- SwiftUI sheet / popover / lightbox 没有统一的 `state` 字段，`modal` 只覆盖 NSApp.modalWindow；
- 测试实例的 `UserDefaults` 可能跨 run 存活，session 起点需要一次干净重置；
- 面板 view model 在 `ContentView` 私有持有，桥通过 test-only weak registry 读取；如果视图重建，registry 需要重新 attach。

## AGENTS.md 影响

- 新增环境变量 `XHAN_UITEST_STATE_PROBE`（默认开，`0` 关闭）、`XHAN_UITEST_STATE_GATE`（默认开，`0` 只归位不拦）；
- 报告区块“状态基线（Phase B：归位 + 残留）”，残留按失败算；
- 新增 `state_policy.json` 的 `derived` / `unresettable` 名单与 `state_adapter.restore()` 维护点；
- 桥 `close_all_tabs` 改为全量语义（网页 + 面板/文档/书 + 回首页）；
- suite / CASES 计数会随新增测试变化，release 时统一对账。
