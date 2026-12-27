# UI 基线覆盖表

目标：每次合入后回答「这次改动有没有碰坏别处」。判定只看**稳定的效果**（DB 行、接口字段、
控件 identifier、面板加载结果），不看模型措辞、像素和耗时。

| 产品面 | 用例 | 断言 |
|---|---|---|
| 浏览器机制 / 引擎 / tab / 焦点 | `test_browser_bridge.py`（8）、`test_native_ui.py`（7，含 3 条 regress：文件面板 + 2 条全屏） | 桥协议/状态字段/logs/拒绝/401/clear_data、HTML+PDF open_file、CEF/WK、tab 全关/后台关闭/切换、溢出菜单+确认框、文件面板、全屏进/退、发送历史召回、红/黄/绿窗控（关窗/最小化/原生全屏后 Dock 唤回） |
| 浏览器真实界面 | `test_browser_surfaces.py`（4，1 条 intrusive） | 无 tab 起始页标题 + ≥4 快捷站；访问过的 host 出现在起始页、点 tile 发起到该 host 的导航（两者同条）；地址栏输历史 host 出现建议、↓ 选中 + Enter 打开历史 URL（真实键盘）；星标收藏 → 收藏栏与收藏夹面板行出现、面板删除后行与 store 都消失；历史面板清空 → 空态且 store 为空 + 下载面板空态/记录行 |
| 浏览器无痕模式 | `test_browser_incognito.py`（8，3 条 intrusive：清数据确认框 / tab 右键菜单） | 顶栏无痕按钮建无痕 tab（地址栏眼镜、说明页文案、面板 tab 隐藏）、`+`/收藏面板继承无痕且关完归普通；普通/无痕 cookie+localStorage 双向隔离、多张无痕共享、清数据只清无痕、关完最后一个重开即清；无痕不写历史/不进恢复栈；agent 看不见/读不了/切不了/关不了/不能借用无痕下载，agent close 不清无痕；用户退出浏览器/分屏右窗格 `+` 会话收尾；CEF 探针（`cef-regression.sh`）覆盖 window.open 继承与 `cookiesForURLString` |
| 窗口 chrome / 全局快捷键 | `test_window_chrome.py`（1，`--regress` + `intrusive`） | ⌘⇧B 开合右栏往返 + ⌘W 关当前 tab（同条）；双击标题栏缩放未自动化（`hiddenTitleBar` 下 topbar 覆盖标题区，2026-12-10 实测不触发系统缩放） |
| 浏览器历史 / 帮助与引导 | `test_deep_probe.py`（2） | 桥/CDP 点链接导航（`browser_tool` + `select_tab`）→ 顶栏后退/前进/刷新（sessionStorage 计数证明重载，safe）、帮助四区（含小贴士卡静态/居中/Esc 关闭、模拟启动互斥与目录条目耗尽）与重看引导；卡片几何不压输入栏 |
| 主窗 AX / 桥字段契约 | `test_ui_contracts.py::test_ax_inventory`（桥状态字段并入 `test_browser_bridge.py::test_01`） | `targets/xhan_helper/baseline/ax.json` 里的 identifier（含 chat.mode/chat.fullscreen）一个都不少、无 engineSwitch；桥状态基线字段 `panels/chat.draft_text/plan/sidebar.split` 齐全（需 App，留 UI 分片） |
| 后端热点接口字段 / 鉴权 | `test_contracts.py`（21，`no_app` 非 App worker） | 列表 key 仍在；无 token 401；未知路由 404 |
| 原生面板薄片 | `test_surfaces.py`（1） | 书架有书断卡片/无书断空态；账单/文档/灵阅/图片的行渲染由各自域用例覆盖，全空态不再单独占 UI 槽 |
| 首页 | `test_home.py`（3） | 问候/六张入口卡、最近条目上限 3 条；五个入口循环点卡开面板；最近条目三类循环点行开阅读器/灵阅/灯箱 |
| 书架 | `test_books.py`（1） | 有书网格（书名/作者/未读/进度百分比）并在同条点书卡开阅读器渲染正文；空态由 `test_surfaces.py` 覆盖 |
| 账单列表 | `test_bills.py`（4） | 搜索匹配/清空 + 无结果空态与清除恢复、分类与 owner 筛选及表头筛选层开合、统计笔数/合计=接口全集、滚动加载更多（追加不替换） |
| 聊天 SSE + 客户端渲染 | `test_journeys.py`（7，1 条 intrusive） | 真实 LLM、消息落库、生图卡片与私有原图鉴权、账单/记忆卡片、卡片尺寸一致/叠卡层数；push-card 四类主动推卡+重载、worker/plan、防误推与错误 |
| 生图（聊天卡片） | `test_journeys.py::test_journey_03_image_gen_card`（`--ship`） | 假方舟出图；卡片 identifier/标题、消息 `image_cards`、私有原图 200/401 |
| 账单/记忆卡片 | `test_journeys.py::test_journey_05_bill_and_memory_cards`（`--regress`） | 真实写库；两张卡文案、点账单开列表、点记忆开详情 |
| 卡片尺寸一致 / 叠卡层数 / 展开 | `test_journeys.py::test_journey_06_card_size_uniform`（`--regress`） | 同一会话里「单张一轮」与「同轮三张」的卡片 AX 宽高完全一致；窄窗 + 右栏开时，同轮 2 张收起态卡背热区宽 14pt（只垫 1 层，不看着像 3 张）、同轮 3 张 28pt（2 层），点卡背分别展开到 2/3 张；物理点最后一张可见卡的卡面（右缘内 4pt）→ 右栏切账单且叠卡不展开 |
| 8 类工具链路 | `test_agent_journeys.py`（8，`--regress`） | `tool_calls_json` 含目标工具 + 对应 DB 行/效果 |
| 输入栏 | `test_input_bar.py`（6） | 计划模式胶囊/无痕待生效开关（合并同条）、全屏输入草稿同步、停止（`--regress`）；完全信任确认（取消/开启/再点关闭）、附件托盘+发送键门控（空输入/输入/清空合并）、Enter 发送 / Shift+Enter 换行（`intrusive`） |
| 会话切换 | `test_conversations.py`（5） | 顶栏下拉切换会话 id 与消息内容 + ⌘⇧↑/↓ 切换且消息不串台、`+` 新建空白 tab（再点复用）、API 改名后下拉刷新标题、悬停归档后行与 API 列表都消失（`intrusive`）、⌘N 新建（`intrusive`） |
| 右栏面板第二次点击 | `test_panels.py`（2，`--regress`） | 文档行→阅读器、灵阅行→产物 tab；账单表头筛选开合合并进 `test_bills.py`；文档/灵阅由数据工厂直写测试 SQLite，不再调 LLM |
| 数据工厂 / 故障注入 | `test_fault_proxy.py`（2）、`test_fixtures.py`（2） | 代理透传 / 500 / 延迟 / SSE 不整包缓冲 / 规则清除；数据工厂拒绝非 `uitest` 库与数据根 |
| 面板状态矩阵 | `test_panel_states.py`（3，`--regress`） | 账单/图片 500 → `page.error` + 重试恢复；账单延迟 → `page.loading`；账单/文档搜索无结果与清空恢复并入各自搜索用例 |
| 文档面板 | `test_documents.py`（5，`--regress`） | 列表/词云/回收站切换、成品/底稿/全部读者层级、标题搜索（含无结果空态）与清空、回收站恢复、24/页分页追加 |
| 灵阅面板 | `test_artifacts.py`（3，`--regress`） | 列表/词云切换、标题搜索与清空、30/页分页追加 |
| 图片库 | `test_images.py`（5） | 同行顶边对齐、来源筛选与空态、灯箱开关→关闭回网格 + 未引用单删（同条，接口不再返回）、多选批删、50/页分页追加；灯箱/多选用 `image.open.<id>`，删除用 `image.delete.<id>` |
| 破坏性操作（B7） | `test_destructive.py`（4，3 条 intrusive） | 文档/灵阅/书架卡片菜单删除：取消保留、确认后消失/进回收站/目录删除；被引用图删除确认。菜单按行最近位置认领（SwiftUI Menu 不透传 identifier），失败时兜底关闭菜单。 |
| 设置（B7） | `test_settings.py`（2，1 条 intrusive） | 设置窗后台打开/加载/关闭不抢前台 + 外观持久化（关闭重开仍是深色）+ 顶栏深浅色切换往返、Cmd+=/Cmd+- 字号与输入栏高度；设置窗关闭按 `visible=false` 判定（关闭只是隐藏）。 |
| 可访问性（B8） | `test_a11y.py`（4，2 条 intrusive） | 顶栏/图片删除/卡片更多/书架卡有 role+label；灯箱与删除确认框 Esc 可关；70%/150% 字号输入栏在窗内且不裁切。 |
| 会话/安全（B9） | `test_session.py`（2：UI 1 + `no_app` API 1） | 列表 500 时面板错误态、聊天草稿保留、清规则后重试恢复；私有图片公开 URL 404、私有接口无 token 401、带 token 200（API 用例走非 App worker）。 |
| 布局几何（窗口底线 / 顶栏 / 右栏 / 分隔线） | `test_layout.py`（17，含 4 条 `regress`+`intrusive` 拖拽） | 卡片/右栏/右簇 rect 关系；033/014/034/025/032/085；034 合并宽度矩阵（5 档×424 + 2 档×600 的卡片/右栏几何与顶栏不压卡）、PiP 进出；分隔线拖拽 Δcard ≈ −Δsidebar、拖到 424 下限/有效上限、拖窗口右边缘停在 `min_width`（侧栏开/关） |
| 布局 bug 样例清单 | `test_layout_manifest.py`（`--regress`） | `targets/xhan_helper/baseline/layout-bugs.json` 的 automated 样例都被收集；带 `<!-- layout -->` 的 bug 文档必须登记 |
| 用例清单完整性 | `test_manifest.py`（4，`no_app`）、`drivers/inventory.py` | 收集到的 nodeid 集合与 `targets/xhan_helper/baseline/suite.json` 一致；协调器开跑前用同一实现预检（diff ≤40 条），分片时标记 skip；`no_app` 用例 fixture 闭包不含 bridge/native/open_panel/open_home |
| 并行门自身 | `test_coordinator.py`（48）、`test_build_settings.py`（3） | 按文件切片不拆模块、历史耗时配平、档位覆盖不重不漏、失败重跑只替换失败项并先清同 slug 实例、合并 JUnit 往返、配置覆盖顺序、`_env` 保留 base env、清单 diff 上限；基准 app slug 按 worktree 固定；构建设置缓存命中 / 产物消失自动失效；构建输入指纹命中跳过 xcodebuild / 源码·构建脚本·CEF 变、清单/plist/产物缺失、缓存损坏、强制重建、ship/regress 不跳过；定向 retry 默认 0 与 local/env/CLI 覆盖顺序 |
| 假 LLM（API worker） | `test_fake_llm.py`（7） | 意图识别、`expose_tools → 目标工具 → 收尾` 回放、marker 取 `<user_query>` 末尾、topic namer 只看本条 `<memory>`、Ark embedding 响应形状 |
| 多实例归属 / 构建残留 | `test_doctor.py`（6）、`test_override_state.py`（5）、`test_ownership.py`（11） | `uitest doctor` 的进程/bundle 归属判定；override 被 SIGKILL 后仍还原用户文件；桥/主窗 pid、bundle、slug 与实例清单一致；窗口永远全量清单 + pid 收窄，`agent()` 拒绝 `--app`，全仓扫描防回潮 |

> 100 条大数据量用例（`test_scale.py`）已删除（2026-12-22 Tier A）：分页追加由 `test_documents` / `test_bills` / `test_images` 的分页用例覆盖。
>
> 2026-12-22 Tier B：删除 `test_visual.py` 2 条——浅/深色截图只留证、无像素 golden，外观切换/持久化由 `test_settings.py` 覆盖；窄窗+长标题+大字号场景与 `test_a11y.py` 的 70%/150% 字号输入栏几何及 `test_layout.py` 的几何断言重叠。`test_images.py` 灯箱开关 + 未引用单删合并为 `test_image_lightbox_and_unreferenced_delete`；`test_journeys.py` 删除旧文档创建打开/灵阅卡/图生图 3 条旅程（文档/灵阅面板渲染由 `test_documents.py` / `test_artifacts.py` / `test_panels.py` 与 Go 单测覆盖，创建由 `test_agent_journeys.py::test_journey_document` / `test_journey_artifact` 与 Go 单测覆盖，`edit_image` 工具契约由 `server/internal/tool/image_gen_test.go` 覆盖，卡片渲染与生图旅程共用），push-card 旧 5 条合并为 3 条（08 四类卡+重载、09 worker/plan、10 防误推）。当前收集 320 条（294 个函数）：safe 263 / fast 287 / ship 276 / intrusive 24 / deep 33 / regress 320。

会碰物理鼠标/键盘/前台的 24 条标了 `intrusive`（详见 `intrusive-tier.md`；批次 A–D 已把 14 条移 safe，Tier A 精简 4 条，Tier B 将 `deep_04` 移 safe）：
默认门不选；`--ship`/`--regress` 才跑；`native_05` 保留 intrusive 但标 `--regress`，不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）。不再检测用户活动/自动跳过，中止用 `uitestd stop`（见 README）。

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
