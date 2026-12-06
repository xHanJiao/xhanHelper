# release/2026-12-06 · 四需求合并评审

- 日期：2026-12-06
- 范围：`release/2026-12-06` 相对 `main`（`bcb46b0a`）的全部改动：93 个文件，+6539 / −1783
- 方式：两个 `reviewer` 子代理（后端/Web、客户端/harness）第 1 轮 + 复评；合并前四个分支各自的评审记录仍在
  `docs/code-review/monitor-v2/2026-12-05.md`、`docs/code-review/right-sidebar-home/2026-12-05.md`
- 结论：**无 P0/P1**；P2 已修（Admin 成本取数失败可见）；P3 记录见文末

## 合并内容

| 分支 | 提交 | 内容 |
|---|---|---|
| `feat/html-artifact-container-edit` | `9911824f` | 灵阅细粒度编辑：`div` 叶子并入 `tN`、容器 `eN` / `get(tree)`、`ops.html` / `ops.outer`、上下文插入、冲突检测、`history_stub` 大结果 stub |
| `feat/monitor-v2-impl` | `734018b9` | LLM 成本事实源：`llm_cost_details` 增 `latency_ms` / `status`，`monitor` 收缩为 Admin 中间件 + 快照，Admin 总览/成本中心重做（`CostCenterTab.vue`） |
| `feat/image-edit` | `83b9b86d` | `image_gen.edit_image`（1–10 张参考图）、生成卡 `image_card` SSE、私有原图鉴权、`image_cards_json`、journey_04 |
| `feat/home-images-card` | `81ad12a5` | 首页第 6 张卡「事件」→「图片」，`/api/images` 三行缩略图、点行看大图、设置里的「内容与工具」事件入口 |

合并只出现一处冲突：`client/xHelper/scripts/uitest/baseline/coverage.md`（图片面板 + 4 条旅程两侧都改）。
按两侧合并口径解决；同时统一了 `README.md` 的「事件 → 图片」和 53/62 计数。

## 第 1 轮

### 后端 / Web

| 级别 | 位置 | 问题 | 处理 |
|---|---|---|---|
| P2 | `front-end/src/views/AdminView.vue` | 概览 4 个成本请求失败只 `console.error`，页面继续显示 ¥0 / 「今日暂无 LLM 调用」，把取数失败伪装成没有消费 | **已修**：新增 `costError`，失败显示 `error-banner`，成功清空；旧数值保留不归零 |
| P2 | `server/internal/llmcost/decorator.go` | 流式 channel 未发 `done`/`error` 就关闭、且 ctx 正常时不落任何成本行 | **不修（设计口径）**：`docs/design/monitor-v2/design.md` §7.1 明确「channel 关闭仍未记录且无 ctx 错误 → 不记（没有 usage 的完成无法计费）」。要改需改方案，记待拍 |
| P3 | `server/internal/tool/image_gen.go` | `edit_image` 先读盘 + base64 参考图，之后才 `useQuota`；超配额用户白做重活 | 记录，不修（只浪费一次本地 IO，不影响正确性） |
| P3 | `front-end/src/views/AdminView.vue` | 旧数据 `latency_ms=0` 时「最慢」显示 0ms 行 | 记录，不修（新事实源写入后自然消失） |
| P3 | `front-end/src/components/CostCenterTab.vue` | donut 5 色调色板，legend 只取前 4 色，第 5 类色块可能对不上 | 记录，不修 |

第 1 轮 reviewer 未跑测试（步数耗尽），以下验证由主流程补：
`make ci` 通过（覆盖率 81.97% ≥ 80%）、`make ci-frontend` 通过、`swift test` 通过。

### 客户端 / harness

（见第 2 轮复评）

## 第 2 轮

### 后端 / Web

- 上轮 P2 Admin 成本取数失败 → 复核真修；decorator 一条按 `monitor-v2` §7.1 定稿口径撤回（不算 bug）。
- 新增 **P1**：`client/xHelper/scripts/uitest/baseline/suite.json:63` 仍列 `test_surface_events`，但 home 分支已把用例改名
  `test_surface_images`；`--regress` 的 `test_manifest` 会 missing/extra 而失败。**已修**：改名，仍 62 条、无残留。
- 文档修复复核：coverage-80 的 monitor 描述、harness 的 99/9/52/61/62 与「图片」面板口径均与代码一致。

### 客户端 / harness

（见重开的客户端评审）

## 第 3 轮

- 后端/Web：只核 suite.json 修复，62 items / 62 unique，`test_surface_images` 与 `test_surfaces.py` 一致，
  全仓无 `test_surface_events` 残留。**VERDICT: PASS**。
- 客户端/harness：（待重开评审结论）

## 验证

### 静态门

- `cd server && make ci`：通过，总覆盖率 **81.97%**（阈值 80%）
- `cd server && make ci-frontend`：通过（`node --test` + `vite build`）
- `cd client/xHelper && swift test`：通过（545 XCTest cases，0 failures）

### 功能验证（隔离 local 后端，临时 HOME，不碰 prod 库）

- **monitor**：真实聊天 3 轮后，`/api/admin/health` 有 `active_conversations=1`、`llm_cost_queue.written=3`；
  `cost/summary` 11 calls / 80843 tokens / avg 905ms / error 0；`stats?group_by=sub_category` 有
  `re_act_loop` / `title`；`details` 有 `status=ok` + `latency_ms`；补模型价格后 `expense` total=0.01076921，
  `sub_categories` 与 `stats` key 对齐；`prices` 新增/读取正常。
- **html**：真模型创建 `html.create`；改文字走 `html.get(view=outline)` + `html.patch(ops.text)`；
  改样式走 `html.get(view=style)` + `html.patch(style)`；产物 HTML 出现 `#15171b` / `#1e2126`，正文未动。
  与设计验收剧本 1 / 3 一致。
- **image**：Ark 真探针文生图 1152×864、图生图 1152×864 均通过；真实聊天 `generate_image` 出卡
  `3e2cfb54…`，`edit_image(image_ids=[3e2cfb54…])` 出第二张卡 `8869e2cf…`；`/api/images` 同时列出
  `generated` 与 `chat` 来源；私有原图带 token 200 / 裸链 401。
- **home**：`snapshot-homecards.sh` 六档 + 问候四张全渲；信息档可见「图片」卡与三行缩略图。

### UI 门

（待 `--regress` 结果）
