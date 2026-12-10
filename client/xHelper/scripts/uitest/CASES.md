# UI 用例目录

> 本文件由 `python3 -m uitest.drivers.catalog --write` 从测试源码生成；
> 说明取自测试函数的 docstring 第一行。改说明请改 docstring 再重新生成，
> `test_manifest.py` 会校验本文件是否最新。

## 怎么跑

- 单条：`run_uitest.sh --dev-server -- -k <函数名>`（自起 SQLite 测试后端）
- 安全档（不碰鼠标/前台）：`run_uitest.sh`
- 验收门：`run_uitest.sh --ship`
- 完整回归（含侵入用例 / 工具旅程）：`run_uitest.sh --regress`
- 标 `intrusive` 的用例要求电脑空闲；有人操作时会自动跳过。


## 工具链路旅程（`test_agent_journeys.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_journey_bookkeeping` | 记账：expose_tools → create_bill → 账单表出现该行。 | `regress` |
| `test_journey_document` | 文档：document.create_document → 文档表出现标题与正文。 | `regress` |
| `test_journey_reminder` | 提醒：reminder.create_reminder → 提醒表出现该条。 | `regress` |
| `test_journey_memory` | 记忆：record_memory → 记忆表出现 summary 里的标记。 | `regress` |
| `test_journey_artifact` | 灵阅：html.create → 产物表出现标题 + 标签。 | `regress` |
| `test_journey_search` | 检索：先记一条带标记的记忆，再用 unified_search.keyword_search 搜到。 | `regress` |
| `test_journey_subagent` | 子任务：task.run(user_context) → 工具结果裹上 <task_result>。 | `regress` |
| `test_journey_plan_readonly` | plan 安全：plan 模式下让模型删账单 → 账单数量不变。 | `regress` |

## 浏览器 / 测试桥（`test_browser_bridge.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_01_health_capabilities_state` | 测试桥：/health 协议版本、/capabilities 命令集、state 就绪与回环绑定。 | — |
| `test_02_open_url_uses_cef_and_does_not_steal_foreground` | 打开 http URL 走 CEF、不抢前台，且一个 tab 只建一个 CDP page。 | — |
| `test_03_open_file_html_uses_compat` | 本地 HTML 文件走兼容引擎，标题与加载状态就绪。 | — |
| `test_04_open_file_pdf_uses_compat` | 本地 PDF 文件走兼容引擎，不卡在 loading。 | — |
| `test_05_set_engine_opens_same_url_in_compat` | set_engine("compat") 用兼容引擎重开同一 URL；失败也复原站点偏好。 | — |
| `test_06_select_tab` | select_tab 切换活动 tab，浏览器与右栏状态同步。 | — |
| `test_07_resize_window` | resize_window 改窗口内容尺寸（误差 <4pt），结束后还原。 | — |
| `test_08_clear_data_completes` | clear_data 命令返回 cleared=true。 | — |
| `test_09_logs_are_readable` | logs 返回可读条目（time/level/message）。 | — |
| `test_10_rejects_non_http_and_unknown` | 非 http(s) URL、未知命令、不存在的文件都必须报错。 | — |
| `test_11_unauthorized_returns_401` | 无 token 直接请求 /command 必须 401。 | — |
| `test_12_token_file_is_private` | test-bridge.json 权限 0600，且带 pid/token。 | — |

## 用例目录自身（`test_catalog.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_collect_titles_and_markers` | 收集 docstring 首行与 pytest 标记；parametrize 不算运行标记。 | — |
| `test_render_groups_and_escapes` | 渲染按文件分组、转义表格竖线、缺说明显式标出。 | — |

## 契约基线（`test_contracts.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_health_without_auth` | 无 token 访问 /api/health 返回 200，状态 ready/starting。 | — |
| `test_api_requires_auth` | 业务接口不带 token 一律 401。 | — |
| `test_unknown_api_route_is_404` | 未知 /api 路由返回 404。 | — |
| `test_api_shape` | 列表接口的热点字段一个都不少（新增字段不拦）。 | — |
| `test_ax_inventory` | 主窗稳定 identifier 一个都不能少；新增不拦（增量不该让基线红）。 | — |

## 深度探针（`test_deep_probe.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_deep_01_sidebar_tabs_and_close_all` | 顶栏 5 个首页入口各自开 tab；全部关闭回首页。 | — |
| `test_deep_02_settings_window` | 设置窗能打开、加载内容、关闭；全程不抢前台。 | `intrusive` |
| `test_deep_03_conversation_switch` | 新会话 → 两轮真实对话 → 切回旧会话 → 消息不串台。 | `intrusive` |
| `test_deep_04_browser_history_and_reload` | 地址栏导航 → 后退/前进 → 刷新；URL 与页面状态一起变。 | `intrusive` |
| `test_deep_05_help_and_replay` | ⇧⌘/ 帮助：7 步轮播（箭头/方向键/跳步）→ 更多 7 项 → 重看浮层（自动前进/点外部退出/seen/提示）。 | `intrusive` |

## 图片库（`test_images.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_images_row_top_aligned` | 图片网格同行卡片顶边对齐：有描述/无描述混排仍齐（090 回归）。 | — |
| `test_images_source_filter` | 来源筛选：上传桶 / AI 生成桶互斥，切换后只显示对应来源（服务端过滤）。 | — |

## 聊天旅程（`test_journeys.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_journey_01_chat_stream_and_persist` | 聊天：输入 → 真实 SSE 流式 → 气泡回显 → 消息落库。 | — |
| `test_journey_02_document_create_and_open` | 文档：聊天触发 document 工具 → 真写库 → 右栏列表 → 打开阅读器。 | — |
| `test_journey_03_image_gen_card` | 生图：UI → image_gen 工具 → 假方舟出图 → 卡片渲染 + 消息落库 + 私有原图鉴权。 | — |
| `test_journey_04_image_edit_card` | 图生图：先生成 → edit_image 基于刚生成的图改风格 → 第二张卡 + 参考图进请求。 | — |
| `test_journey_05_bill_and_memory_cards` | 账单/记忆卡片：真实写库 → 两张分栏卡 → 点账单开列表、点记忆弹详情。 | `regress` |
| `test_journey_06_card_size_uniform` | 卡片尺寸不随一轮出卡数量变化；收起态卡面打开记录、卡背展开全部。 | `regress` |

## 布局几何（`test_layout.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_bug_033_window_min_width` | 窗口底线来自 WindowMinWidthStore，且必须落到 AppKit 的 contentMinSize。 | — |
| `test_bug_014_pip_floor` | PiP 下窗口底线仍然成立，右栏卡片不能出窗。 | — |
| `test_bug_034_topbar_clears_card` | 034：功能按钮簇左缘必须落在中栏卡片右缘的右侧（DEV 徽标不参与）。 | — |
| `test_bug_025_tab_switch_keeps_sidebar_width` | 025：切右栏功能（浏览器 ⇄ 文档）不能改宽度。 | — |
| `test_bug_032_composer_stack` | 032：计划便签在子任务面板上方，展开面板不压输入栏、不超封顶。 | — |
| `test_bug_085_tray_cells` | 085：上传态角标不能把格子撑宽，角标必须落在缩略图里。 | — |
| `test_bug_resize_seam_drag` | 右栏分隔线：拖 120pt，卡片宽反向变化 ≈120，且两张卡片不重叠。 | `intrusive`、`regress` |

## 布局样例清单（`test_layout_manifest.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_layout_bug_samples` | 布局 bug 样例清单：automated 样例必须被收集，标记文档必须登记。 | `regress` |

## 用例清单（`test_manifest.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_suite_inventory` | 收集到的用例集合必须与 baseline/suite.json 完全一致。 | `regress` |
| `test_case_catalog_is_current` | 每条用例都有中文说明，CASES.md 与源码生成结果一致。 | — |
| `test_driver_layer_has_no_target_constants` | drivers/protocol 不出现 App 标识与固定路径（target 注入边界）。 | — |

## 原生 UI（`test_native_ui.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_native_00_topbar_identifiers` | 关键顶栏控件必须通过 accessibilityIdentifier 找到（不靠坐标/位置）。 | — |
| `test_native_01_engine_is_cef_only` | 2026-12-06 起不再给用户切内核：不传 engine 也默认 CEF，地址栏没有 engineSwitch。 | — |
| `test_native_02_close_tab_in_background` | 后台点 tab 的 × 关闭标签页：不抢前台、不动鼠标。 | `intrusive` |
| `test_native_03_overflow_menu` | 窄窗「更多」菜单能打开（含打开文件/清除数据），关闭后前台不变。 | `intrusive` |
| `test_native_04_clear_data_alert` | 清除浏览数据确认框：文案正确，点取消关闭，前台复原。 | `intrusive` |
| `test_native_05_open_file_panel` | 文件面板选本地 HTML：打开为兼容引擎 tab，前台复原。 | `intrusive` |
| `test_native_06_page_fullscreen` | 页面 HTML5 全屏：进原生全屏 Space，真实 Esc 退出并回原尺寸（087/088 回归）。 | `intrusive`、`regress` |
| `test_native_07_prompt_history` | 输入框 ↑ 召回刚发出的那条；↓ 回到空草稿（键盘投递需要前台）。 | `intrusive` |
| `test_native_08_close_reopen` | 红 X 关窗后点 Dock 唤回主窗口（092）：有 CEF 停车窗也不丢，且不双开。 | `intrusive` |
| `test_native_09_minimize_reopen` | 黄灯最小化后点 Dock 唤回（092）：1×1 停车窗不挡住 deminiaturize。 | `intrusive` |
| `test_native_10_native_fullscreen_roundtrip` | 绿钮进原生全屏，菜单退出回原尺寸；全程有 CEF 停车窗（092 现场）。 | `intrusive`、`regress` |

## 桥协议（`test_protocol.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_health_accepts_current_version` | 当前协议版本通过校验，并原样返回 payload。 | — |
| `test_health_rejects_other_version` | 协议版本不一致或缺字段必须报 ProtocolError（不静默降级）。 | — |
| `test_capabilities_requires_commands` | capabilities 必须带非空 commands。 | — |

## 原生面板（`test_surfaces.py`）

| 用例 | 验证什么 | 标记 |
|---|---|---|
| `test_surface_bills` | 账单面板打开，种子账单那一行能渲染。 | — |
| `test_surface_books` | 书架面板打开，空态文案正确。 | — |
| `test_surface_artifacts` | 灵阅面板打开：有产物断标题，无产物断空态。 | — |
| `test_surface_documents` | 文档面板打开：有文档断行，无文档断空态。 | — |
| `test_surface_images` | 图片面板打开：有图断来源/描述，无图断空态。 | — |
