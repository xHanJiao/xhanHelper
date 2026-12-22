# UI 基线覆盖表

目标：每次合入后回答「这次改动有没有碰坏别处」。判定只看**稳定的效果**（DB 行、接口字段、
控件 identifier、面板加载结果），不看模型措辞、像素和耗时。

| 产品面 | 用例 | 断言 |
|---|---|---|
| 浏览器机制 / 引擎 / tab / 焦点 | `test_browser_bridge.py`（12）、`test_native_ui.py`（11，含 2 条 regress 全屏） | 桥协议、CEF/WK、关闭/切换、菜单/确认框/文件面板、全屏进/退、发送历史召回、红/黄/绿窗控（关窗/最小化/原生全屏后 Dock 唤回） |
| 浏览器真实界面 | `test_browser_surfaces.py`（6，1 条 intrusive） | 起始页标题 + ≥4 快捷站（CDP 读 DOM）；访问过的 host 出现在起始页、点 tile 发起到该 host 的导航；地址栏输历史 host 出现建议、↓ 选中 + Enter 打开历史 URL（真实键盘）；星标收藏 → 收藏栏与收藏夹面板行出现、面板删除后行与 store 都消失；历史面板清空 → 空态且 store 为空；下载面板空态/记录行 |
| 窗口 chrome / 全局快捷键 | `test_window_chrome.py`（2，`--regress` + `intrusive`） | ⌘⇧B 开合右栏、⌘W 关当前 tab；双击标题栏缩放未自动化（`hiddenTitleBar` 下 topbar 覆盖标题区，2026-12-10 实测不触发系统缩放） |
| 顶栏 5 入口 / 设置 / 会话切换 / 浏览器历史 / 帮助与引导 | `test_deep_probe.py`（5） | tab 开合、设置窗、Cmd+Shift+↑/↓、后退/前进/刷新、帮助四区（含小贴士卡静态/居中/Esc 关闭、模拟启动互斥与目录条目耗尽）与重看引导；卡片几何不压输入栏 |
| 主窗 AX / 桥字段契约 | `test_ui_contracts.py::test_ax_inventory`、`test_state_bridge_fields` | `targets/xhan_helper/baseline/ax.json` 里的 identifier 一个都不少；桥状态基线字段齐全（需 App，留 UI 分片） |
| 后端热点接口字段 / 鉴权 | `test_contracts.py`（21，`no_app` 非 App worker） | 列表 key 仍在；无 token 401；未知路由 404 |
| 原生 5 面板内容 | `test_surfaces.py`（5） | 账单有种子行；书架/灵阅/文档/图片有数据断言行、无数据断言空态 |
| 首页 | `test_home.py`（9） | 问候/六张入口卡、最近条目上限 3 条、点卡开面板、点行开阅读器/灵阅/灯箱 |
| 书架 | `test_books.py`（2） | 有书网格（书名/作者/未读/进度百分比）、点书卡开阅读器并渲染正文；空态由 `test_surfaces.py` 覆盖 |
| 账单列表 | `test_bills.py`（5，1 条 intrusive） | 搜索匹配/清空、分类与 owner 筛选、统计笔数/合计=接口全集、滚动加载更多（追加不替换） |
| 聊天 SSE + 客户端渲染 | `test_journeys.py`（12，1 条 intrusive） | 真实 LLM、消息落库、文档建好并能从列表/聊天卡两处打开阅读器、灵阅卡渲染并打开、生图/图生图卡片与私有原图鉴权、账单/记忆卡片、卡片尺寸一致；push-card 四类主动推卡、worker/plan、防误推与错误、重载后仍在 |
| 生图（聊天卡片） | `test_journeys.py::test_journey_03_image_gen_card`（`--ship`） | 假方舟出图；卡片 identifier/标题、消息 `image_cards`、私有原图 200/401 |
| 图生图（聊天卡片） | `test_journeys.py::test_journey_04_image_edit_card`（`--ship`） | 生成→`edit_image` 两张卡、`tool_calls_json` 带参考图 id、假方舟日志第二次请求带 `image` |
| 账单/记忆卡片 | `test_journeys.py::test_journey_05_bill_and_memory_cards`（`--regress`） | 真实写库；两张卡文案、点账单开列表、点记忆开详情 |
| 卡片尺寸一致 / 叠卡层数 / 展开 | `test_journeys.py::test_journey_06_card_size_uniform`（`--regress`） | 同一会话里「单张一轮」与「同轮三张」的卡片 AX 宽高完全一致；窄窗 + 右栏开时，同轮 2 张收起态卡背热区宽 14pt（只垫 1 层，不看着像 3 张）、同轮 3 张 28pt（2 层），点卡背分别展开到 2/3 张；物理点最后一张可见卡的卡面（右缘内 4pt）→ 右栏切账单且叠卡不展开 |
| 8 类工具链路 | `test_agent_journeys.py`（8，`--regress`） | `tool_calls_json` 含目标工具 + 对应 DB 行/效果 |
| 输入栏 | `test_input_bar.py`（8） | 计划模式胶囊状态切换、全屏输入草稿同步、停止（`--regress`）；完全信任确认（取消/开启/再点关闭）、无痕待生效开关、附件托盘清空后发送禁用、空输入发送禁用、Enter 发送 / Shift+Enter 换行（`intrusive`） |
| 会话切换 | `test_conversations.py`（5） | 顶栏下拉切换会话 id 与消息内容、`+` 新建空白 tab（再点复用）、API 改名后下拉刷新标题、悬停归档后行与 API 列表都消失（`intrusive`）、⌘N 新建（`intrusive`） |
| 右栏面板第二次点击 | `test_panels.py`（3，`--regress`） | 文档行→阅读器、灵阅行→产物 tab、记忆卡→详情、账单表头筛选开/关；文档/灵阅由数据工厂直写测试 SQLite，不再调 LLM |
| 数据工厂 / 故障注入 | `test_fault_proxy.py`（2）、`test_fixtures.py`（2） | 代理透传 / 500 / 延迟 / SSE 不整包缓冲 / 规则清除；数据工厂拒绝非 `uitest` 库与数据根 |
| 面板状态矩阵 | `test_panel_states.py`（8，`--regress`） | 账单一/文档/灵阅/图片：500 → `page.error` + 重试恢复；延迟 → `page.loading`；账单/文档搜索无结果与清空恢复 |
| 文档面板 | `test_documents.py`（5，`--regress`） | 列表/词云/回收站切换、成品/底稿/全部读者层级、标题搜索与清空、回收站恢复、24/页分页追加 |
| 灵阅面板 | `test_artifacts.py`（3，`--regress`） | 列表/词云切换、标题搜索与清空、30/页分页追加 |
| 图片库 | `test_images.py`（6） | 同行顶边对齐、来源筛选与空态、灯箱开关、单删、多选批删、50/页分页追加；灯箱/多选用 `image.open.<id>`，删除用 `image.delete.<id>` |
| 破坏性操作（B7） | `test_destructive.py`（4，3 条 intrusive） | 文档/灵阅/书架卡片菜单删除：取消保留、确认后消失/进回收站/目录删除；被引用图删除确认。菜单按行最近位置认领（SwiftUI Menu 不透传 identifier），失败时兜底关闭菜单。 |
| 设置（B7） | `test_settings.py`（3，2 条 intrusive） | 顶栏深浅色切换、设置页外观持久化（关闭重开仍是深色）、Cmd+=/Cmd+- 字号与输入栏高度；设置窗关闭按 `visible=false` 判定（关闭只是隐藏）。 |
| 可访问性（B8） | `test_a11y.py`（4，2 条 intrusive） | 顶栏/图片删除/卡片更多/书架卡有 role+label；灯箱与删除确认框 Esc 可关；70%/150% 字号输入栏在窗内且不裁切。 |
| 视觉/主题（B8） | `test_visual.py`（2，1 条 intrusive） | 浅/深色首页、聊天、文档列表截图留证（不存像素 golden）；窄窗+超长标题+150% 字号下标题/卡片/顶栏/输入栏不横向溢出。 |
| 大数据量（B9） | `test_scale.py`（3，regress） | 100 文档 / 100 账单 / 100 图片：首屏渲染、语义滚动加载更多、已加载 id 不重复。 |
| 会话/安全（B9） | `test_session.py`（2：UI 1 + `no_app` API 1） | 列表 500 时面板错误态、聊天草稿保留、清规则后重试恢复；私有图片公开 URL 404、私有接口无 token 401、带 token 200（API 用例走非 App worker）。 |
| 布局几何（窗口底线 / 顶栏 / 右栏 / 分隔线） | `test_layout.py`（22，含 4 条 `regress`+`intrusive` 拖拽） | 卡片/右栏/右簇 rect 关系；033/014/034/025/032/085；宽度矩阵 5 档、PiP 进出、分隔线 424–1200 上下限；拖拽 Δcard ≈ −Δsidebar；拖窗口右边缘断言停在 `min_width`（侧栏开/关）；分隔线拖到 424 下限/有效上限，继续拖不再增长 |
| 布局 bug 样例清单 | `test_layout_manifest.py`（`--regress`） | `targets/xhan_helper/baseline/layout-bugs.json` 的 automated 样例都被收集；带 `<!-- layout -->` 的 bug 文档必须登记 |
| 用例清单完整性 | `test_manifest.py`（4，`no_app`）、`drivers/inventory.py` | 收集到的 nodeid 集合与 `targets/xhan_helper/baseline/suite.json` 一致；协调器开跑前用同一实现预检（diff ≤40 条），分片时标记 skip；`no_app` 用例 fixture 闭包不含 bridge/native/open_panel/open_home |
| 并行门自身 | `test_coordinator.py`（48）、`test_build_settings.py`（3） | 按文件切片不拆模块、历史耗时配平、档位覆盖不重不漏、失败重跑只替换失败项并先清同 slug 实例、合并 JUnit 往返、配置覆盖顺序、`_env` 保留 base env、清单 diff 上限；基准 app slug 按 worktree 固定；构建设置缓存命中 / 产物消失自动失效；构建输入指纹命中跳过 xcodebuild / 源码·构建脚本·CEF 变、清单/plist/产物缺失、缓存损坏、强制重建、ship/regress 不跳过；定向 retry 默认 0 与 local/env/CLI 覆盖顺序 |
| 假 LLM（API worker） | `test_fake_llm.py`（7） | 意图识别、`expose_tools → 目标工具 → 收尾` 回放、marker 取 `<user_query>` 末尾、topic namer 只看本条 `<memory>`、Ark embedding 响应形状 |
| 多实例归属 / 构建残留 | `test_doctor.py`（6）、`test_override_state.py`（5）、`test_ownership.py`（11） | `uitest doctor` 的进程/bundle 归属判定；override 被 SIGKILL 后仍还原用户文件；桥/主窗 pid、bundle、slug 与实例清单一致；窗口永远全量清单 + pid 收窄，`agent()` 拒绝 `--app`，全仓扫描防回潮 |

会碰物理鼠标/键盘/前台的 29 条标了 `intrusive`（详见 `intrusive-tier.md`；批次 A–D 已把 14 条移 safe）：
默认门不选；`--ship`/`--regress` 才跑；不再检测用户活动/自动跳过，中止用 `uitestd stop`（见 README）。

子任务旅程用纯服务端的 `user_context`；`file_explore` / `web_explore` 需要客户端工具回传
（API 层请求没有 `client_tools`），仍走手工联调。
生图旅程用本地假方舟（`fake_ark.py`，测试实例 env 只改非 prod），不调用真实 Ark；
`--dev-server` 复用 `make dev` 时自动 skip。

## 布局基线（不存 golden）

`tests/xhan_helper/test_layout.py` 只断几何关系，不存坐标快照：

- 期望常量来自 `bridge.state()["layout_constants"]`（与 `LayoutConstants.swift` 同源），
  不在 Python 里抄 380 / 424 / 822。
- rect 来自 `bridge.state()["layout"]`（`LayoutProbe` 在根坐标空间量，见
  `Shared/Services/LayoutProbe.swift`）。中栏卡片是 `.background` 画的，硬塞 AX 元素会改
  VoiceOver 结构，所以这里走探针；分隔线手柄另有 `layout.seam.right` 供 AX 调试。
- 分隔线拖拽用 `native.drag_xy`；窗口边框拖拽用 Peekaboo drag（agent-desktop 的 drag 不触发窗口 chrome 缩放）。两者都会移动真实鼠标，标 `@pytest.mark.intrusive` +
  `@pytest.mark.regress`；默认门只跑 `set_sidebar_width` / `set_pip` 的状态注入。
- `targets/xhan_helper/baseline/layout-bugs.json` 是布局 bug 的样例账本，`test_layout_manifest.py` 在 `--regress`
  对账；新增布局 bug 时给文档打 `<!-- layout -->`，登记后补 `回归样例：` 行。

## 未覆盖（有意）

| 面 | 原因 |
|---|---|
| 后台流水线（摘要 / 记忆抽取 / 事件拼装 / 画像整合） | 测试环境 `XHAN_DISABLE_BACKGROUND_TASKS=1`；逻辑由 Go 单测覆盖，异步 e2e 另立 |
| Web 前端（云端 Vue）、admin、分享页 | 本 harness 只测 macOS 客户端；Web 端另起 headless 路由冒烟 |
| 语音 / MCP / `client_tool_call` | 需要系统权限或客户端工具，当前只做手工联调 |
| 截图 / 像素 / 动效 / 性能 | 噪声大于收益；失败现场仍会落截图与 AX |
| 模型回答质量 | 属于 eval，不属于回归门；这里只断言工具调用与落库效果 |

## 基线怎么更新

`targets/xhan_helper/baseline/ax.json`、`targets/xhan_helper/baseline/api-shapes.json`、`server/internal/controller/testdata/routes.golden`
都是进 git 的文本快照。预期变更时手动更新，让 diff 出现在评审里：

```bash
# 后端路由
cd server && go test ./internal/controller -run TestRouteInventory -update-routes
# AX / 接口字段：按实际值改 JSON，再跑 --ship 验证
# 用例清单：新增 / 改名测试后重生成
# 注意先写临时文件再 mv：直接 `> targets/xhan_helper/baseline/suite.json` 会在 pytest
# 收集前把基线截空，test_manifest 导入失败，失败行会被写进新基线（踩过）。
cd client/xHelper/scripts/uitest
python3 -m pytest tests/xhan_helper --collect-only -q 2>/dev/null \
  | grep '^tests/' \
  | python3 -c 'import sys,json; print(json.dumps([l.strip() for l in sys.stdin if l.strip()], indent=2, ensure_ascii=False))' \
  > /tmp/suite.json.new
mv /tmp/suite.json.new targets/xhan_helper/baseline/suite.json
# 用例目录（docstring 改了也要重生成）
PYTHONPATH=.. python3 -m uitest.drivers.catalog --write
```

不要从一次失败的运行里直接抄新值：先确认失败是「预期变更」还是「真回归」。
