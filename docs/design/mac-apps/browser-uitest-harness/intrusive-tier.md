# 侵入档（intrusive）：准入、复审与收益账

- 日期：2026-12-13
- 状态：**批次 A 已执行**（40 个函数 / 40 条用例）；批次 B/C/D 待执行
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
| **B. 先试 `set_value_native` 再移 safe**（搜索框） | 7 | 先用 1 条做实验；绑定能更新就批量移 |
| **C. 加桥命令后移 safe** | 3 | `set_font_scale`（2 条）/ `set_draft_text`（1 条），放进 Phase C |
| **D. 观察** | 1 | 设置页外观：试 safe，失败则保留 |
| **保留 intrusive** | 26 | 物理拖拽 / 菜单 / 文件面板 / 全屏 / 键盘 / hover |

批次 A 后侵入档 43 → 40 条；移完 A+B 后降到 33 条，`--ship` 的独占段大约从 15 分钟降到 10–12 分钟。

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
| `test_artifact_search_filters_and_clears` | `_search()` 物理键盘 | 实验基准 |
| `test_artifact_pagination_loads_more` | 同上 + 语义滚动（已 safe） | 跟随 |
| `test_bills_search_filters_and_clears` | 物理键盘 | 跟随 |
| `test_document_search_filters_and_clears` | 物理键盘 | 跟随 |
| `test_document_pagination_loads_more` | 同上 + 语义滚动（已 safe） | 跟随 |
| `test_bills_search_empty_and_clear` | 物理键盘 | 跟随 |
| `test_documents_search_empty_and_clear` | 物理键盘 | 跟随 |

> 如果 `set_value_native` 对搜索框不触发绑定，退路是给桥加 `set_panel_search`
> （按键名/面板），仍然比物理键盘便宜。

### C. 加桥命令后移 safe（3，Phase C）

| 用例 | 物理部分 | 需要的桥命令 |
|---|---|---|
| `test_font_scale_extremes_do_not_clip` | `cmd+= / cmd+-` 调字号 | `set_font_scale` |
| `test_narrow_long_title_large_font_no_overflow` | 同上 | `set_font_scale` |
| `test_panel_error_keeps_draft_and_retry` | 物理键盘写聊天草稿 | `set_draft_text` |

### D. 观察（1）

| 用例 | 现状 | 结论 |
|---|---|---|
| `test_settings_appearance_persists` | `focus + activate + click_radio("深色")`；设置窗可能需要 key window | 先试去掉 focus 跑 safe；失败保留 |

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
| 其余 33 条 | 待记账 | 每轮在 run 报告里手工补一次 |

## 5. 排期策略（3–4 个 worktree 并行）

- **每个 worktree / agent**：只跑 `--fast`（safe，2 slot，约 5–6 分钟）。
- **合并前**：`--fast` + 受影响分片；不跑 `--regress`。
- **`--ship`**：候选版本，一次；safe 并行 + 侵入 drain。
- **`--regress`**：**nightly / 发布前 / 设备队列**，不作为每个 worktree 的门。
- **一台 Mac 同时只跑一个 UI job**：3–4 个 worktree 各自起 2 个 App slot 会打爆 8GB 内存
  和物理输入。建议由一个 coordinator 收 job、串行消费；在队列落地前，人工保证
  “同一时间只有一个 `run_parallel.sh` 在跑”。
- 人在场：跑中检测到硬件输入就把当前用例作废、等空闲后重跑同一条（不判红）；
  `--deep` / `--regress` 开跑前最多等 30 分钟，被打断后最多等 2 小时（job 硬超时 4 小时）。
  只读 `HIDIdleTime`（`drivers/user_idle.py`），测试自己的物理注入在注入窗口内被忽略，
  不会把自己拖拽误判成用户。

## 6. 待执行

1. ~~批次 A：去掉 3 条标记，safe 档验证；更新 `suite.json` / `CASES.md`~~（已完成：
   `native_02`、`deep_02`、`conversation_new_chat` 移 safe，3 条单跑通过；套件 275，侵入 40）。
2. 批次 B：`set_value_native` 实验；成功则批量移 7 条。
3. 批次 C：`set_font_scale` / `set_draft_text` 桥命令（Phase C），再移 3 条。
4. 批次 D：设置页外观试 safe。
5. 每次移动后同步更新本文件的计数与 §4 收益账。
