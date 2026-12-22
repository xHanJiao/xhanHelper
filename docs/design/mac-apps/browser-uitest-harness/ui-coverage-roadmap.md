# xhanHelper UI 测试覆盖路线图（P0 / P1 / P2）

- 日期：2026-12-11
- 状态：**B10 已收口**（2026-12-12 起分层门：`--fast` 日常、`--deep` 夜间、`--regress` 发布前）；
  2026-12-14 在 worker 改版合入后的最终代码上：fast 225 全绿、deep 53 全绿、
  完整 `--regress` 278 全绿（0 重跑 / 0 flaky）
- 分支：`feat/uitest-coverage-p0`
- 范围：**仅 macOS 客户端**；iOS 已弃用，不进本轮任何批次
- 当前基线（2026-12-15，侵入档批次 B/C/D 执行后）：278 条用例 / 240 个测试函数；
  `--fast` 234（224 app + 10 API/meta）、`--deep` 44（29 侵入 + 15 slow）、
  `--regress` 278；安全档 207、`--ship` 225（207 安全 + 18 侵入）、`--intrusive` 29；
  B10 出口证据：`--fast` 225 全绿（`20261214-174310`）；`--deep` 53 全绿
  （`20261214-182033`；前一晚首轮 52/53，唯一 flaky 是 `journey_05` 测试兜底 bug，已修）；
  完整 `--regress` 278 全绿（`20261214-225507`，0 重跑 / 0 flaky）

## 0. 结论

现有套件是**关键路径守门员**：真实聊天、工具落库、CEF/桥、布局、多实例隔离做得强；
但企业级 UI 测试占大头的**状态矩阵、数据密集列表、交互完整性、可访问性、视觉/性能**
覆盖很薄。本轮不追求“每个按钮都点”，而是按风险补齐四类能力：

1. **可造数据**：不再靠真实 LLM 现造文档/灵阅，测试数据可重复、可清理。
2. **可控故障**：能稳定制造 loading / 500 / 超时，验证错误态与重试。
3. **可点可断言**：补稳定 identifier，覆盖截图里的真实数据态与二次交互。
4. **非功能底线**：键盘可达、主题/字号、长列表、会话过期，不再完全空白。

## 1. 调研发现

### 1.1 已有能力（保留，不重做）

| 面 | 现状 |
|---|---|
| 真实旅程 | 聊天 SSE、文档、生图/图生图、账单/记忆卡、灵阅卡、工具链路 |
| 原生/浏览器 | 桥协议、CEF 开页/切 tab、菜单/确认框/文件面板、全屏、Dock 唤回 |
| 布局 | 宽度矩阵、PiP、分隔线上下限、拖拽、topbar 不压卡片 |
| 隔离 | 独立 bundle id / SQLite / 数据根 / 端口 / 测试用户；多实例 doctor |
| 报告 | 失败截图、AX 树、桥状态、App/后端日志；HTML 报告 |

### 1.2 缺口（按截图对应的产品面）

| 产品面 | 现在测了什么 | 缺口 |
|---|---|---|
| 首页/右栏总览 | 5 个入口能开 tab、全关回首页 | 问候统计、卡片计数、最近条目、点条目直达、空态/超长 |
| 书架 | **只有空态** | 有书网格、封面/作者/进度、打开阅读、导入失败 |
| 账单列表 | 种子行、筛选按钮开/关 | 搜索、筛选真正生效、统计、分页、长备注、空结果 |
| 文档列表 | 有数据断行、空态、点行开阅读器 | 列表/词云/回收站、成品筛选、搜索、标签、恢复 |
| 灵阅列表 | 有数据断行、空态、点行开阅读器 | 列表/词云、搜索、标签、分页、删除 |
| 图片库 | 同行对齐、来源筛选、空态 | 灯箱、删除、多选、上传/拖拽、懒加载、坏图 |
| 输入栏 | 计划模式、全屏草稿、停止 | 完全信任、无痕、附件、发送禁用、Enter/Shift+Enter、语音入口 |
| 会话 | Cmd+Shift+↑/↓ 切换 | 顶栏下拉、新建、重命名/归档/删除、列表加载更多 |
| 浏览器 | 桥开页/切 tab/历史前进后退/清数据 | 起始页快捷站、地址栏建议、书签栏/收藏夹、历史/下载面板、tab 溢出 |
| 设置 | 打开/关闭/加载 | 主题、字号、持久化、设置项实际生效 |
| 状态 | 只有部分空态 | loading / error / retry / 离线 / 超时 |
| 非功能 | 布局关系 | 键盘焦点、a11y 标签、主题/字号、长列表性能、会话过期 |

### 1.3 可测试性调研

**已有稳定 id（可直接用）**

- 顶栏：`topbar.open-*`、`topbar.sidebar`、`topbar.settings`、`topbar.color-scheme`、
  `topbar.history`、`topbar.downloads`、`topbar.bookmark-panel`、`topbar.overflow`
- 聊天：`chat.input`、`chat.send`、`chat.stop`、`chat.mode`、`chat.trust`、
  `chat.ephemeral`、`chat.expand`、`chat.attach`、`chat.fullscreen`
- 列表：`document.row.<id>`、`artifact.row.<id>`、`image.tile.<id>`、`image.filter.*`、
  `bill.filter.*`
- 浏览器：`browser.addressBar`、`browser.back/forward/reload`、`browser.bookmark`、
  `browser.tab.<id>`、`browser.tab.close.<id>`

**缺 id（P0 地基先补）**

- 首页：`home.card.<panel>`、`home.row.<panel>.<id>`、`home.stats.*`、`home.more`
- 书架：`book.row.<id>`、`book.progress.<id>`
- 账单：`bill.row.<id>`、搜索输入/提交、筛选应用/清除
- 文档/灵阅：`panel.mode.list/cloud/trash`、`document.audience`、
  `panel.search.toggle/input/submit`
- 图片：`image.lightbox`、`image.lightbox.close`、`image.delete.<id>`、
  `selection.cancel/delete`
- 会话：`conversation.switcher`、`conversation.new`、`conversation.row.<id>`
- 浏览器起始页：快捷站 tile 的 `data-testid`（静态 HTML 里加）
- 页面状态：`page.loading`、`page.error`、`page.retry`、`page.empty`
- 设置：外观 Picker、字号/快捷键入口

**数据现状**

- `seed.py` 只写一条账单；文档/灵阅没有创建 API，只能靠真实 LLM 现造。
- 图片有上传 API；现有测试已对测试 SQLite 直接改 `description/source` 两列。
- 书架完全是本地 `Books/<id>/meta.json`，没有 API。
- 结论：需要**测试数据工厂**。推荐直接写自起测试 SQLite + 测试实例数据根，
  只在 `--ship/--regress` 的自起后端下执行，绝不碰 prod/dev。

**故障注入现状**

- 没有 loading/error/retry 的可控手段；停后端会连带 SSE/登录一起坏。
- 推荐在 App 与自起后端之间加一个**测试用 HTTP 故障代理**：
  默认透传（含 SSE/上传），控制口按路径注入 500/延迟/断连；测试结束清掉。
- 这样不用在产品代码里埋故障开关，也不影响 dev/prod。

## 2. 覆盖范围与原则

### 2.1 企业级维度 → 本轮目标

| 维度 | 企业一般做什么 | 本轮目标 |
|---|---|---|
| 功能主路径 | 主流程 + 分支 + CRUD + 持久化 | 保持；补列表 CRUD 与恢复 |
| 状态与边界 | loading/empty/error/offline/retry、长文本、大数据 | **P0 重点**：状态矩阵 + 长列表 |
| 输入与交互 | 表单校验、键盘、焦点、拖拽、右键、多选、撤销 | P1：输入栏、会话、破坏性操作 |
| 数据与契约 | API schema、鉴权、会话、并发、幂等 | 已有契约；补 UI 会话过期 |
| 权限与安全 | 角色、token 过期、PII、分享 | P2：仅会话过期/私有资源 |
| 可访问性 | label/role、焦点顺序、纯键盘、对比度、动态字号 | P2：标签/焦点/字号，不做完整 VoiceOver |
| 视觉与响应式 | 截图 diff、主题、字号、断点 | P2：主题/字号/暗色结构性断言；**不引入像素基线** |
| 兼容与本地化 | OS/设备/内核/语言/RTL | 只 macOS + CEF；iOS/多语言不做 |
| 性能与稳定性 | 首屏、长列表、内存、flake | P2：大字数量分页/滚动 smoke，不做硬性能门 |
| 可维护性 | 数据工厂、确定性、分片、报告 | P0：数据工厂 + 故障代理 + 文档 |

### 2.2 原则

- 断言只钉**稳定效果**：DB 行、接口字段、identifier、AX 文本、几何关系；
  不钉模型措辞、像素、耗时（P2 的耗时只记录不硬卡）。
- 新增 UI 用例能安全档跑就安全档；碰物理键鼠/菜单的标 `intrusive`；
  依赖种子/故障/大数据的标 `regress`。
- 每条新用例先补 identifier，再写断言；禁止坐标点击。
- 数据工厂只写自起测试库/测试实例数据根，不写 prod/dev。
- iOS、云端 Vue/admin/分享页、语音实际识别、MCP、模型质量不进本轮。

### 2.3 真实 LLM 的取舍（不整体替换）

**替换的是“用 LLM 造测试数据”，不是真实 LLM 本身。**

- **保留真实 LLM**：聊天 SSE、工具选择/落库、plan 只读安全等端到端旅程，
  作为独立的“真实模型 smoke”组；继续标 `regress`，不扩张到每个列表用例。
- **移除 LLM 造数据**：文档/灵阅/面板/首页/书架的数据改由数据工厂直接种，
  不再为了测一个列表去调一次模型。
- **生图继续用假方舟**：已有 `fake_ark.py`，不是本轮新增。
- 结果：LLM 调用次数明显下降、列表用例可重复；真实模型仍有少量守点。
- 如果后续真实 smoke 仍频繁假红，再评估“代理层返回固定 SSE”的假模型；
  默认不做，避免把真实集成问题洗绿。

## 3. P0：先把地基和真实数据态补齐

目标：让套件能稳定回答“有数据时对不对、加载/失败时会不会崩”，
并且不再依赖真实 LLM 现造测试数据。

### P0-0 地基（3 项，必须先做）

**F1 测试数据工厂**

- 扩展 `targets/xhan_helper/seed.py` 或新增 `fixtures.py`，提供可重复、可清理的种子：
  - 账单：6 条，覆盖不同日期/一级二级分类/owner/长备注/金额。
  - 文档：3 篇（成品 1、底稿 1、回收站 1），带标签与长正文。
  - 灵阅：2 页，带标签与简单 HTML。
  - 图片：4 张（有描述/无描述、chat/generated 来源）。
  - 书架：2 本本地 fixture（`Books/<id>/meta.json` + 最小 `content/*.xhtml` + 封面），
    其中一本有阅读进度。
  - 备忘：2 条 pending（含 1 条过期）。
  - 会话：2 个已命名会话，供顶栏下拉。
- 守卫：只允许 `XHAN_UITEST_OUT` 下的 `backend-data/xhan_helper.db` 和
  `xhanHelper-dev-<slug>` 数据根；路径不含 uitest 直接拒绝。
- 幂等：按 `UITEST-` / `uitest-` 前缀先删后插，不碰其他数据。
- 文档/灵阅直接 SQLite 插入（自起测试库）；书架直接写本地目录。

**F2 稳定 identifier**

按 1.3 的“缺 id”清单补齐；优先补首页卡/行、书架卡、账单行/搜索、面板模式、
页面状态、图片灯箱/删除、会话下拉。补完重新构建测试实例。

**F3 故障代理**

- 新增 `targets/xhan_helper/fault_proxy.py`：
  - 默认透传 GET/POST/PATCH/DELETE、multipart、SSE；
  - 控制口 `POST /__fault`：path 正则、status、delay、次数；
  - `DELETE /__fault` 清空；`GET /__fault` 查当前规则。
- `run_uitest.sh --regress` 启动代理，测试实例的 `xhan_server_url_dev` 指向代理；
  Python `api` fixture 仍直连真实自起后端（种子/断言不被故障影响）。
- `--ship` 默认不启代理，保持现有运行时间；故障用例统一标 `regress`。
- 加纯逻辑测试：透传、500、延迟、SSE 不被缓冲、规则清除。

### P0-1 状态矩阵（6–8 条）

新增 `test_panel_states.py`：

| 用例 | 做法 | 断言 |
|---|---|---|
| `test_panel_error_retry`（参数化 bills/documents/artifacts/images） | 代理对该列表接口返回 500，打开面板 | `page.error` + `page.retry`；清规则后点重试，行恢复 |
| `test_panel_loading`（参数化 3 个面板） | 代理延迟 1.5s | 延迟期间 `page.loading` 可见，结束后行可见 |
| `test_bills_filtered_empty` | 搜索不存在的关键词 | 空结果提示 + “清除筛选”恢复 |
| `test_documents_empty_search` | 搜索不存在的关键词 | “未找到匹配的文档” + 清空恢复 |

### P0-2 首页与书架（5–8 条）

新增 `test_home.py`：

- `test_home_greeting_and_cards`：种子后打开首页，断言问候行与六张卡的计数；
  断言每张卡最多 3 条最近条目。
- `test_home_card_opens_panel`（参数化 5 个面板）：点卡片主体 → 对应 tab 打开。
- `test_home_recent_row_opens_detail`（参数化文档/灵阅/图片）：点最近条目 →
  阅读器/产物 tab/灯箱。

新增 `test_books.py`：

- `test_bookshelf_renders_books`：两本书、书名/作者/进度文本与进度条。
- `test_book_opens_reader`：点书卡 → 书 tab → 正文文本可见。

保留现有 `test_surface_books` 空态。

### P0-3 账单列表（5 条）

新增 `test_bills.py`：

- `test_bills_search_filters_and_clears`：搜项目/备注 → 只剩匹配行 → 清空恢复。
- `test_bills_category_filter_applies`：打开分类筛选，勾选一级分类，应用 → 行数/内容变化。
- `test_bills_owner_filter_applies`：同上，按 owner。
- `test_bills_stats_total`：金额统计面板显示的总和 = 种子金额之和。
- `test_bills_pagination_loads_more`：25 条种子，滚动到底 → 行数增加且无重复。

日期筛选需要操作原生 DatePicker，P1 再做；长备注 tooltip 需要真实 hover，也放 P1。

### P0-4 文档 / 灵阅 / 图片（10–12 条）

新增 `test_documents.py`：

- `test_document_modes_switch`：列表/词云/回收站切换，标题与内容切换。
- `test_document_audience_filter`：成品/底稿/全部三档计数与行变化。
- `test_document_search`：搜标题/正文 → 匹配行 → 清空恢复。
- `test_document_trash_restore`：种子/API 删一篇 → 回收站可见 → 点恢复 → 回列表。
- `test_document_pagination`：25 篇，滚动加载更多，无重复。

新增 `test_artifacts.py`：

- `test_artifact_modes_switch`：列表/词云切换。
- `test_artifact_search`：搜标题/摘要 → 匹配 → 清空恢复。
- `test_artifact_pagination`：25 页，滚动加载更多，无重复。

扩展 `test_images.py`：

- `test_image_lightbox_opens_and_closes`：点图 → 灯箱 → Esc/关闭 → 回网格。
- `test_image_delete_unreferenced`：点删除 → 卡片消失。
- （2026-12-22 Tier B：以上两条已合并为 `test_image_lightbox_and_unreferenced_delete`，见 §11。）
- `test_image_multi_select_delete`：多选 2 张 → 批量删除 → 消失。
- `test_image_pagination`：25 张，滚动加载更多，无重复。

## 4. P1：交互、浏览器与破坏性操作

目标：把截图里“看起来能用”的入口变成“点得动、状态对、可恢复”。

### P1-1 聊天输入栏（4–6 条）

扩展 `test_input_bar.py`：

- `test_input_trust_confirm`：点完全信任 → 确认框 → 取消不改状态；再开 → 确认后按钮态变化。
- `test_input_ephemeral_toggle`：空白会话开无痕 → 待生效 → 再点取消；状态以桥 `chat.ephemeral` 为准。
- `test_input_attachments_tray`：桥注入两张草稿图 → 托盘显示两张 → 清空后发送键禁用。
- `test_input_send_disabled`：空输入发送禁用、输入后启用、清空再禁用（不发消息）。
- `test_input_enter_send_and_newline`：Enter 发送 / Shift+Enter 换行（真实键盘，`intrusive`）。
- `test_input_voice_mode_entry`（可选，未做）：点语音入口进入语音条，退出后恢复输入框；
  不实际录音。

前置：桥 `state.chat` 的 `ephemeral`、`full_trust`、`draft_attachments` 已具备。

### P1-2 会话切换（5 条）

新增 `test_conversations.py`：

- `test_conversation_dropdown_switches`：点顶栏会话胶囊 → 选另一个会话 → 消息切换
  （点 popover 行会被 agent-desktop 交互策略拒绝 headless，标 `intrusive`）。
- `test_conversation_new_chat`：点 `+` → 空聊天、tab 数增加；空白态再点不叠加。
- `test_conversation_new_chat_shortcut`：Cmd+N 新建（真实键盘，`intrusive`）。
- `test_conversation_rename_refreshes`：API 改名 + 桥刷新后下拉显示新标题。
- `test_conversation_archive_on_hover`：hover 行 → 归档 → 会话从列表消失（`intrusive`）。

### P1-3 浏览器真实界面（5–6 条）

新增 `test_browser_surfaces.py`：

- `test_new_tab_page_tiles`：新标签页标题“打开网址开始浏览”+ 至少 4 个快捷站。
- `test_new_tab_tile_navigates`：先用测试 HTTP 服务写入历史 → 新标签页推荐该 host →
  点 tile → tab URL 变成该 host（避免访问真实外网）。
- `test_address_bar_suggestion`：地址栏输入历史 host → 建议列表出现 → Enter 导航。
- `test_bookmark_bar_and_panel`：点星标收藏当前页 → 收藏夹面板出现；删除后消失。
- `test_history_panel_clear`：历史面板有刚访问的页 → 清空 → 空态。
- `test_downloads_panel_empty`：下载面板空态；有下载记录时（可选）显示状态。

### P1-4 破坏性操作与设置（5–6 条）

新增 `test_destructive.py`：

- 文档删除确认：取消保留、确认进回收站（与 P0 trash restore 互补）。
- 灵阅删除确认：取消保留、确认消失。
- 图片引用删除确认：被消息引用的图删除前必须确认。
- 书架删除确认：取消保留、确认目录删除（本地 fixture）。
  这些优先用卡片菜单/确认框，标 `intrusive`；能走 AX 按钮的不标。

新增 `test_settings.py`：

- `test_topbar_color_scheme_toggle`：点 `topbar.color-scheme` → 桥 `appearance` 变化 →
  再点恢复。
- `test_settings_appearance_persists`：设置页切外观 → 关闭重开 → 值仍在。
- `test_font_scale_shortcuts`：Cmd+= / Cmd+- → 桥 `font_scale` 变化，
  输入栏高度随之变化且不裁切。

前置：桥 `state` 增加 `appearance`、`font_scale`、`chat.ephemeral/full_trust`。

## 5. P2：非功能底线

目标：不追求企业级全量矩阵，只补最容易出事故的四类底线。

### P2-1 可访问性（4 条）

新增 `test_a11y.py`：

- 关键图标按钮必须有 label/role（首页卡、书架卡、图片删除、卡片“更多”）。
- 纯键盘走一遍：Tab 聚焦输入框 → Tab 切模式 → Enter 发送 → Esc 关浮层。
- 打开面板/灯箱/确认框后，焦点落在可操作控件上，Esc 能关闭。
- 字号 70% / 100% / 150% 下，输入栏/卡片标题不裁切、不重叠（几何断言）。

不做：完整 VoiceOver 朗读、对比度自动测量（截图人工抽查）。

### P2-2 视觉/主题（3 条）

新增 `test_visual.py`（2026-12-22 Tier B 已整文件删除：外观切换/持久化归 `test_settings.py`，字号与几何底线归 `test_a11y.py` / `test_layout.py`；以下为当时计划）：

- 浅色/深色模式下首页、聊天、一个列表页各截一张图，失败时作为证据；
  **不引入像素基线**（保持现有“不存 golden”的决策）。
- 主题切换后背景/文字 token 生效（通过桥 `appearance` + AX 文本/截图抽检）。
- 窄窗 + 长标题 + 大字号下，顶部/卡片不横向溢出（可复用布局探针）。

### P2-3 大数据量与性能 smoke（3 条）

新增 `test_scale.py`（2026-12-22 Tier A 已删除：分页追加并入了 `test_documents`、`test_bills`、`test_images` 三条用例）：

- 100 篇文档：首屏 20 条，滚动加载更多，无重复、无空窗。
- 100 张图片：首屏加载，滚动加载更多，缩略图占位不塌。
- 100 条账单：筛选/搜索在 2s 内返回（只记录耗时，不硬卡；超过阈值写报告）。

### P2-4 会话/安全（2 条）

新增 `test_session.py`：

- 代理让 `/api/...` 返回 401 → 打开面板/发送消息 → 出现重新登录/错误提示，
  草稿不丢；恢复后重试成功。
- 私有图片/分享链接未授权访问的 UI 表现（无 token 打开图片 → 错误占位，
  不泄露文件内容）。

## 6. 执行顺序与批次

| 批次 | 内容 | 依赖 | 出口 |
|---|---|---|---|
| B0 | P0-0 数据工厂 + identifier + 故障代理 | 无 | 单测 + 一次 `--regress` |
| B1 | P0-1 状态矩阵 | B0 | `--regress` 全绿 |
| B2 | P0-2 首页 + 书架 | B0 | `--ship` 全绿 |
| B3 | P0-3 账单列表 | B0 | `--ship` 全绿 |
| B4 | P0-4 文档/灵阅/图片 | B0 | `--regress` 全绿 |
| B5 | P1-1 输入栏 + P1-2 会话 | B0 | `--ship` 全绿 |
| B6 | P1-3 浏览器界面 | B0 | `--ship` 全绿 |
| B7 | P1-4 破坏性操作 + 设置 | B0 | `--regress` 全绿 |
| B8 | P2-1 可访问性 + P2-2 视觉 | B0 | `--regress` 全绿 |
| B9 | P2-3 大数据 + P2-4 会话/安全 | B0 | `--regress` 全绿（大数据可单独跑） |
| B10 | 收口：suite/CASES/coverage/design/AGENTS | B1–B9 | `--fast` 连续两次 + `--deep` 连续两次；发布前再跑一次完整 `--regress` |

每批收口动作固定：

1. 补 id / 数据工厂 / 桥字段；
2. 写用例并本地单跑；
3. 更新 `baseline/suite.json`、`CASES.md`、`coverage.md`；
4. 在对应 `docs/design/` 文档追加“后续变更”；
5. 跑该批档位；通过后提交（提交前征得同意）。

2026-12-11 拍板的节奏（B5 起生效）：每批新用例先单跑 + 并行 `--safe`；收口跑 `--ship`；
完整 `--regress` 只放在 B7、B10（B8/B9 可合并），不再每批跑。API 旅程默认接
`--fake-llm`（本地脚本化 LLM），只保留 1 条真实 LLM smoke 走 `--real-llm` / 夜间。

## 7. 验收标准

- 新增用例全部有稳定断言，不靠坐标/模型措辞/像素。
- 新用例的数据只来自种子或测试实例本地文件；不写 prod/dev。
- 故障用例在无故障时必须透传，不能影响其他用例。
- `--regress` 连续两次全绿；无新增 skip（intrusive 因用户在场跳过除外）。
- 分层预算：`--fast` ≤5 分钟（3 个 App slot，不含侵入/slow）；`--deep` 实测约 16–17 分钟；
  完整 `--regress` 约 25 分钟，只在夜间/发布前跑，不再要求压到 15 分钟内。
- 节奏：白天 `--fast`；睡前 `run_nightly.sh` 按 fast 结果补 `--deep`；发布前完整 `--regress`。
- 文档同步：`suite.json`、`CASES.md`、`coverage.md`、design.md 后续变更、
  release 时 AGENTS.md 条数。

## 8. 估算（粗）

| 阶段 | 面 | 缝 / 探针 | 待拍决定 | 粗估 |
|---|---|---|---|---|
| P0-0 地基 | 数据工厂 / id / 故障代理 | 1 条探针（代理 SSE 透传） | 2 | 2–3 天 |
| P0-1~P0-4 | 状态矩阵 / 首页书架 / 账单 / 文档灵阅图片 | 2 条探针（DatePicker、菜单） | 1 | 4–5 天 |
| P1 | 输入栏 / 会话 / 浏览器 / 破坏性 / 设置 | 2 条探针（地址栏、菜单） | 1 | 4–5 天 |
| P2 | a11y / 视觉 / 大数据 / 会话安全 | 2 条探针（焦点、401） | 1 | 3–4 天 |
| 合计 | | | | **13–17 天**（AI 协作约 10–14 个时段） |

新增用例预估：P0 +28~32、P1 +15~18、P2 +10~12；最终约 **175–185 条**。

## 9. 已拍板（2026-12-11）

全部按推荐值执行：

1. **数据工厂走直接 SQLite**：只写自起测试库 / 测试实例数据根，加路径守卫。
2. **故障注入走本地代理**：默认透传，测试控制口注入 500/延迟/断连。
3. **P2 视觉只做结构/截图留证**：不引入像素 golden，保持现有决策。
4. **运行预算**：`--regress` ≤15 分钟；超出的 P2 大数据/性能 smoke 另开命令。
5. **分支**：从当前 `feat/uitest-extraction-ready` 切 `feat/uitest-coverage-p0`。

## 10. 明确不做

- iOS / iPadOS（已弃用）
- 云端 Vue、admin、分享页
- 真实语音识别/TTS、MCP、`client_tool_call`
- 模型回答质量、LLM 文本快照
- 像素级视觉基线（除非第 9 节改成“要”）
- 8GB 机器上的硬性能门、跨 OS/设备矩阵、多语言/RTL
- SwiftUI 组件快照体系（建议另立，不混进本轮 E2E）

## 11. 后续变更（2026-12-12 分层门）

- 第 9 节第 4 条（`--regress` ≤15 分钟）由分层预算取代：`--fast` ≤5 分钟、
  `--deep` 实测约 16–17 分钟、完整 `--regress` 约 25 分钟且只在夜间/发布前跑。
- B10 出口改为 `--fast` 连续两次 + `--deep` 连续两次；发布前再跑一次完整 `--regress`。
- 2026-12-12 实测：`--fast` 三轮全绿（4m08s / 4m02s / 4m13s，192 条）；`--deep` 两轮
  全绿（16m45s / 15m45s，9 条故障代理用例 skip）；第二轮前修掉分页用例遗留搜索词
  （导致后续 3 条种子文档用例首跑必挂），修后只剩关后台 tab 1 条重跑；该条也已修
  （面板 tab 未清 + 新 tab 不自动滚进视野）。
- 2026-12-12 最后一次提交后：套件 246，fast 191（旧 192 的子集，证据仍成立）、
  deep 55（新增拖拽 3 条已定向绿，`journey_06` 转 intrusive 后未跑）；发布前补 fresh
  `--deep` + 完整 `--regress`。
- 2026-12-22（Tier B 精简）：本路线图的 `test_visual.py` 已删除（外观/几何底线由同套件
  `test_settings.py` / `test_a11y.py` / `test_layout.py` 覆盖）；`test_images.py` 的灯箱与
  未引用单删合并为 `test_image_lightbox_and_unreferenced_delete`；当前套件与档位计数以
  `targets/xhan_helper/baseline/suite.json`、`coverage.md` 与 `design.md` 尾部后续变更为准。
