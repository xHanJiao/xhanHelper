# 侵入档（intrusive）：准入、复审与收益账

- 日期：2026-12-15
- 状态：**批次 A/B/C/D 已执行**（29 条用例 / 28 个测试函数）；**Tier A 后 25 条、Tier B 后保留 24 条侵入**（见 §7/§8）
- 关联：[`design.md`](design.md)、[`state-map.md`](state-map.md)、
  [`README.md`](../../../../client/xHelper/scripts/uitest/README.md)、
  [`docs/bugs/094`](../../../bugs/094-macos-sidebar-resize-handle-stale-position.md)

## 1. 定位

侵入档只收 **safe 档测不了** 的路径：真实鼠标/键盘、系统菜单、文件面板、全屏 Space、
窗口 chrome、hover。它不追求“全面”，追求**独特收益**（unique yield）——同样的问题
能不能在 safe 档更早、更便宜地发现。

**准入三问**（新增侵入用例必须回答，写进 docstring 或本文件）：

1. safe 档具体为什么测不了？（AX/bridge 驱动不了哪一层？）
2. 如果加一条桥命令，能不能把它变 safe？能 → 先加桥，不占侵入档。
3. 这条用例抓到过 safe 抓不到的真 bug 吗？没有 → 先放 nightly，不放进 `--ship` 的必过集。

**硬校验**（2026-12-13 起）：理由写在标记参数里——
`@pytest.mark.intrusive("safe 为什么测不了")`，模块级 `pytestmark` 同写法；
`catalog --check`（`run_uitest.sh` 启动前必跑）会拒绝任何缺理由的侵入用例。
`CASES.md` 的「侵入理由」列直接取自标记参数，`test_catalog.py` 覆盖缺理由与模块级两种写法。

## 2. 复审结论（2026-12-13）

| 结论 | 数量 | 动作 |
|---|---|---|
| **A. 直接移 safe**（无物理调用、自证后台） | 3 | **已执行**：去掉 `intrusive` 标记，safe 档验证通过 |
| **B. 先试 `set_value_native` 再移 safe**（搜索框） | 7 | **已执行**：`set_value_native` 不更新 SwiftUI 绑定，改加桥命令 `set_panel_search`，7 条移 safe |
| **C. 加桥命令后移 safe** | 3 | **已执行**：加 `set_font_scale`（2 条）/ `set_draft_text`（1 条），3 条移 safe |
| **D. 观察** | 1 | **已执行**：设置页外观去掉 `focus+activate`，纯 AX 点击通过，移 safe |
| **保留 intrusive** | 29 | 物理拖拽 / 菜单 / 文件面板 / 全屏 / 键盘 / hover |

批次 A–D 执行后侵入档 43 → 29 条（其中 9 条只属于 regress、2 条属于 ship）：`--regress` 独占 40 → 29 条，`--ship` 独占 20 → 18 条（独占耗时变化不大，收益主要在完整回归和夜间档）。

## 3. 逐条复审

> “safe 替代”列只写可行路径；标 ✅ 的表示当前无物理调用，可直接试。
> 所有“移 safe”都要先在 safe 档跑过，不能只看代码。

### A. 直接移 safe（3）

| 用例 | 现在为什么 intrusive | safe 替代 | 结论 |
|---|---|---|---|
| `test_native_02_close_tab_in_background` | 名称保守；实际纯 AX 点击，且断言“不抢前台/不动鼠标” | 原生 `click_native` + bridge 状态 | **移 safe** ✅ |
| `test_deep_02_settings_window` | 打开第二个窗口，标记保守；docstring 明确“全程不抢前台” | AX `click_button` + `find --window-id` | **移 safe** ✅ |
| `test_conversation_new_chat` | 只会点顶栏 `+`，无键盘/指针 | `click_button_retry("conversation.new")` + bridge tab 数 | **移 safe** ✅ |

### B. 试 `set_value_native` 后移 safe（7）

这些用例的“物理”部分只是 **在面板搜索框里打字**；`NativeDriver.set_value_native`
已经存在（直接写 AX value）。先拿 `test_artifact_search_filters_and_clears` 做实验：
把 `_search()` 里的 `focus/activate/type_native(headed=True)` 换成 `set_value_native`，
在 safe 档跑；如果 SwiftUI 绑定更新、过滤生效，批量改。

| 用例 | 物理部分 | 结论 |
|---|---|---|
| `test_artifact_search_filters_and_clears` | `_search()` 物理键盘 | 移 safe（桥 `set_panel_search`）✅ |
| `test_artifact_pagination_loads_more` | 同上 + 语义滚动（已 safe） | 移 safe（桥 `set_panel_search`）✅ |
| `test_bills_search_filters_and_clears` | 物理键盘 | 移 safe（桥 `set_panel_search`）✅ |
| `test_document_search_filters_and_clears` | 物理键盘 | 移 safe（桥 `set_panel_search`）✅ |
| `test_document_pagination_loads_more` | 同上 + 语义滚动（已 safe） | 移 safe（桥 `set_panel_search`）✅ |
| `test_bills_search_empty_and_clear` | 物理键盘 | 移 safe（桥 `set_panel_search`）✅ |
| `test_documents_search_empty_and_clear` | 物理键盘 | 移 safe（桥 `set_panel_search`）✅ |

> 实验结论：`set_value_native` 写 AX value 后 SwiftUI `TextField` 绑定不更新（「搜索」按钮仍禁用），
> 按预案启用退路 `set_panel_search`（面板名 + 关键词，直接调面板 VM 的 `search`）；7 条全部移 safe，
> 搜索框的打开/清空按钮仍走 AX 点击，搜索过滤与分页断言不变。

### C. 加桥命令后移 safe（3，Phase C）

| 用例 | 物理部分 | 需要的桥命令 |
|---|---|---|
| `test_font_scale_extremes_do_not_clip` | `cmd+= / cmd+-` 调字号 | 移 safe（桥 `set_font_scale`）✅ |
| `test_narrow_long_title_large_font_no_overflow` | 同上 | 移 safe（桥 `set_font_scale`）✅ |
| `test_panel_error_keeps_draft_and_retry` | 物理键盘写聊天草稿 | 移 safe（桥 `set_draft_text`）✅ |

### D. 观察（1）

| 用例 | 现状 | 结论 |
|---|---|---|
| `test_settings_appearance_persists` | `focus + activate + click_radio("深色")`；设置窗可能需要 key window | 移 safe（去掉 focus/activate，纯 AX 点击通过）✅ |

### E. 保留 intrusive（26）

| 用例 | 不可替代的层 |
|---|---|
| `test_image_lightbox_escape_closes` / `test_confirm_sheet_buttons_and_escape` | 真实 Esc（浮层/确认框） |
| `test_address_bar_suggestion` | 地址栏键入 + ↓/Enter |
| `test_conversation_dropdown_switches` | popover 行点击要 `headed`（否则关弹层/抢焦点） |
| `test_conversation_archive_on_hover` | 真实 hover 才出归档键 |
| `test_conversation_new_chat_shortcut` | ⌘N |
| `test_deep_03_conversation_switch` | ⌘⇧↑/↓ 切换会话 |
| `test_deep_04_browser_history_and_reload` | 地址栏剪贴板 + ⌘A/⌘V/Enter |
| `test_deep_05_help_and_replay` | ⇧⌘/ + 方向键 |
| `test_document_delete_confirm` / `test_artifact_delete_confirm` / `test_book_delete_confirm` | 右键菜单 + 确认框 |
| `test_input_enter_send_and_newline` | Enter vs Shift+Enter |
| `test_journey_06_card_size_uniform` | 卡片边缘/卡背的物理命中区（`mouse-click --headed`） |
| `test_bug_033_window_min_width_by_drag` | 窗口边框拖拽（windowWillResize） |
| `test_bug_resize_seam_drag` / `_limits` | SwiftUI `DragGesture` 分隔线 |
| `test_native_03_overflow_menu` | NSMenu（Peekaboo 菜单） |
| `test_native_04_clear_data_alert` | 菜单 + 确认框 |
| `test_native_05_open_file_panel` | NSOpenPanel |
| `test_native_06_page_fullscreen` | 原生全屏 Space + CEF 消费 Esc |
| `test_native_07_prompt_history` | ↑/↓ 召回 |
| `test_native_08_close_reopen` | 关窗 + Dock 唤回 |
| `test_native_09_minimize_reopen` | 黄灯 + Dock |
| `test_native_10_native_fullscreen_roundtrip` | 绿钮 + 全屏 Space |
| `test_settings_font_scale_shortcuts` | ⌘= / ⌘- |

## 4. 收益账（seed）

只记 **safe 抓不到**、由侵入档先抓到的真 bug；连续 N 轮零收益的用例考虑合并/退役。

| 用例 | unique catch | 备注 |
|---|---|---|
| `test_bug_resize_seam_drag` / `_limits` | 094（手柄位置滞后）、right-sidebar-resize-broken | 094 仍在跟进 |
| `test_bug_033_window_min_width_by_drag` | 033（窗口最小宽守卫） | — |
| `test_native_06_page_fullscreen` | 087 / 088（CEF 全屏） | — |
| `test_native_08/09/10_*` | 092（CEF 停车窗挡 Dock reopen） | — |
| 其余 22 条 | 待记账 | 每轮在 run 报告里手工补一次 |

## 5. 排期策略（3–4 个 worktree 并行）

- **每个 worktree / agent**：只跑 `--fast`（safe，2 slot，约 5–6 分钟）。
- **合并前**：`--fast` + 受影响分片；不跑 `--regress`。
- **`--ship`**：候选版本，一次；safe 并行 + 侵入 drain。
- **`--regress`**：**nightly / 发布前 / 设备队列**，不作为每个 worktree 的门。
- **一台 Mac 同时只跑一个 UI job**：3–4 个 worktree 各自起 2 个 App slot 会打爆 8GB 内存
  和物理输入。设备队列设计见 [`uitestd.md`](uitestd.md)；在落地前，人工保证
  “同一时间只有一个 `run_parallel.sh` 在跑”。
- **显式中止（2026-12-22 起）**：测试不再读取 `HIDIdleTime`，不检测用户活动，也不自动暂停/跳过/重跑；
  侵入用例直接跑。要中止当前运行中的作业执行
  `client/xHelper/scripts/uitest/uitestd stop`（不用查 id；SIGTERM 整个进程组并清理实例/后端，
  状态 `canceled` rc=143）。侵入用例期间显示提示蒙版（副标题「中止：终端运行 uitestd stop」）。
- 超时：默认单测超时 `regress`/`deep`/`targeted`/`ship`/`intrusive` = 300s，`safe`/`fast` = 180s
  （`XHAN_UITEST_TEST_TIMEOUT` 可覆盖）；无用户活动重跑循环。
- 非 UI 分层：标 `no_app` 的纯逻辑 / API 契约用例走现有 `api` worker
  （`--no-app --fake-llm --own-server`），不占 App slot、不启动 App；`test_session.py` 的
  API 用例是函数级 `no_app`，`test_ui_contracts.py` 的 1 条 AX 契约为真 UI 留 App 分片。
  Tier B + 合入基准 app 缓存/定向 retry 后 `--fast` 只占 66 App（+ api 219 + meta 2），`--regress` App 分片 75 + exclusive 24
  （+ api 219 + meta 2）；见 `docs/design/uitest-watchdog-tiering/design.md` 与 `design.md` 的后续变更。

## 6. 执行记录

1. ~~批次 A：去掉 3 条标记，safe 档验证；更新 `suite.json` / `CASES.md`~~（已完成：
   `native_02`、`deep_02`、`conversation_new_chat` 移 safe，3 条单跑通过；套件 278，侵入 40）。
2. ~~批次 B：`set_value_native` 实验；失败则加 `set_panel_search` 桥命令并移 7 条搜索用例~~（已完成：
   实验确认 AX set-value 不更新 SwiftUI 绑定；加桥命令 `set_panel_search`，7 条移 safe）。
3. ~~批次 C：加 `set_font_scale` / `set_draft_text` 桥命令，移 3 条~~（已完成：0.7–1.5 校验 +
   当前聊天 tab 草稿写入；3 条移 safe）。
4. ~~批次 D：设置页外观试 safe~~（已完成：去掉 focus/activate，纯 AX 点击通过）。
5. ~~每次移动后同步本文件的计数与 §4 收益账~~（已完成：29 条侵入 / 28 个测试函数；fast 234 /
   ship 225（207 safe + 18 独占）/ safe 207 / deep 44 / regress 278）。
6. 验证：移档的 11 条 + 桥能力 1 条单跑 **12 passed / 132.8s**
   （`.opencode/html/uitest-p0b/20261215-b11-moved/pytest.log`）；`catalog --check`、
   `inventory check --regress`、`build-only` 通过。
7. 全量 `--fast`（`20261215-083444`）：首次 233/234 通过，1 条 flaky
   （`test_panel_artifact_row_opens_reader`）。根因是 `test_artifact_pagination_loads_more`
   移入 fast 后暴露共享 `ArtifactViewModel.keyword` 泄漏到同实例后续用例（原先它在侵入独占档，
   隔离不同）；已在该用例结尾恢复清空搜索，并把测试桥 `panels.artifacts.keyword` 改报真实
   `vm.keyword` 以便断言收敛。配对回归（分页 → 面板行）**2 passed / 26.7s**
   （`.opencode/html/uitest-p0b/20261215-b11-pair3/pytest.log`）；完整 fast 复跑留夜间/下次门。

8. 实现记录（2026-12-21，bug 099）：看门狗抑制生命周期 + `osascript`/物理入口统一包裹、
   每 attempt 重 arm 超时、按档位默认超时、`no_app` 标记与 `api` worker 路由已落代码；
   真机 targeted（`job-20261222-102908-7bee`）：`deep_05` 257.6s / `confirm_sheet` 20.4s /
   `document_delete` 41.3s 均 passed；一条 `no_app` 用例走 `api` worker passed（0.08s）。
9. **后续变更（2026-12-22）**：看门狗被整体移除（见 bug 099「后续变更」）；`user_idle.py` /
   `test_activity_guard.py` 删除，`conftest` 只保留侵入提示蒙版，新增 `uitestd stop`。

## 7. 后续变更（2026-12-22 Tier A 精简）

- 侵入用例 29 → **25**：`native_03_overflow_menu` 并入 `native_04_clear_data_alert`；
  `native_09_minimize_reopen` 删除（`native_08` 已覆盖黄灯最小化→Dock 恢复）；
  `deep_03_conversation_switch` 并入 `test_conversation_dropdown_switches`（种子会话 + ⌘⇧↑/↓）；
  `test_chrome_sidebar_shortcut` 并入 `test_chrome_close_tab_shortcut`（⌘⇧B + ⌘W）。
- 非侵入合并/降级：账单/文档搜索空态并入各自搜索用例；`test_panels` 账单筛选开合并入
  `test_bills`；`test_home` 参数化收口；其余见 `design.md` 2026-12-22（Tier A）。
  Tier A 时 `--regress` 324（82 App + 25 exclusive + 215 api + 2 meta），`--fast` 287，
  `--ship` 276，安全档 261，`--deep` 37；套件共 298 个测试函数（Tier B 后见 §8）。

## 8. 后续变更（2026-12-22 Tier B）

- 侵入用例 25 → **24**：`test_deep_04_browser_history_and_reload` 移 safe——去掉
  `@pytest.mark.intrusive(...)` 标记和物理剪贴板/键盘的 `_navigate` helper，改用 Debug 测试桥
  `browser_tool`（`agent_browser_open(background=false)` 拿 `tabId`）+ `select_tab` 翻成用户 tab，
  由 `agent_browser_click` 点 `#next` / `#reload` 链接驱动导航；后续后退/前进/刷新仍点顶栏按钮；
  `conftest.py` 的 `page2` fixture 补 `#reload` 链接。docstring 同步改为桥/CDP 导航。
- `test_native_05_open_file_panel`（NSOpenPanel，仍侵入）加 `@pytest.mark.regress`：不进
  `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）；`--ship` 侵入独占 13 条、`--regress` 独占 24 条。
- 非侵入侧同步精简（这些不计入侵入数）：`test_visual.py` 2 条删除（外观切换/持久化由
  `test_settings.py` 覆盖，截图无 pixel golden）；`test_images.py` 灯箱 + 未引用单删合并为一条；
  `test_journeys.py` 删 3 条旧文档/灵阅/图生图旅程，push-card 5 条合并为 3 条。
- Tier B + 合入基准 app 缓存/定向 retry 后当前套件 **320**（294 个测试函数）：`--safe` 263（53 App + 210 api）、`--fast` 287
  （66 App + 219 api + 2 meta）、`--ship` 276（53 App + 13 exclusive + 210 api）、
  `--intrusive` 24、`--deep` 33（24 侵入 + 9 slow）、`--regress` 320
  （75 App + 24 exclusive + 219 api + 2 meta）。
