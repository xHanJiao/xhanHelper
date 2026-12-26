# Worker 联网调研后顺手自动建文档/灵阅页

> 2026-12-26 · 线上数据复盘（2026-11-10 ~ 12-26 只读查询 prod）发现 · 状态：已修复

## 问题表现

用户只让联网查资料（原话没提文档/页面/总结/记录），回复之后文档库/灵阅里多出一篇没要的文档或页面。

线上实测（`xhan_helper_cloud`，2026-11-10 ~ 12-26）：

- 有联网检索的轮次 218 轮，其中 22 轮在同一轮也建了文档/灵阅页（10%）；「联网 → 建」调用共 35 次，20 次用户原话完全没提文档/页面。
- 案例：
  - 「给我查西安最新的落户政策。」→ 2 个 html 页 + 1 篇 internal 文档
  - 「小米手环 11 / 10 / 10 Pro 区别是什么呢？」→《小米手环 11 / 10 / 10 Pro 对比与选购建议》，`audience=finished`（直接进用户文档列表）
  - 「给我介绍一下 Atami，热海吧」→《热海（あたみ）读音词源 + 冬春旅行速览》，`finished`
  - 「移动的收费大概怎么收费呢？」→《陕西移动（西安）移动高清/IPTV 收费口径核查》，internal
- 35 次里 34 次发生在 worker 子会话，全部是主循环派出的通用 worker `tools=["content"]`（这段时间 `researcher` 角色一次没用过）。
- 12-13 之前为 0，之后 9 天内集中出现。

## 根因

- `content` 工具组把 `web` 和写工具（`document.create_document` / `html.create`）捆在一起，主循环要查资料只能派 `tools=["content"]`，worker 手上同时有联网与写文档的能力。
- `agent/worker.go` 的 `contentPlaybook` 开篇就是「改文档…改 HTML…」，结尾是「返回 doc_id / artifact_id + changes」，没有任何「纯调研只读」的约束；worker 输出契约又有 `<artifacts>`，写完检索结果正好填 artifacts。
- `tool/task.go` 拆分范式第 3 步写「汇总/写文档或 HTML：新开 task」，`promptbuilder/static.go` 的 `subagentPriorityRule` 同样写「汇总/写文档另起 task」，把写文档描述成调研的标准第三步。
- `tool/document.go` 的 `audience` 示例把「调研底稿」列为合法 internal 文档，线上这批文档标题/用途全带「调研底稿」。

## 最终方案（提示词层，不动逻辑）

- `server/internal/agent/worker.go` `contentPlaybook`：新增「纯联网/检索调研只读：只返回结论，不要把查到的内容写成文档或 HTML/灵阅页；只有 brief 明确要求时才 create」；结尾改为「建/改了文档或页面才返回 doc_id / artifact_id + changes；调研返回 key_facts」。
- `server/internal/tool/task.go` 拆分范式第 3 步、`server/internal/agent/promptbuilder/static.go` `subagentPriorityRule`：改为「汇总（供主循环回复用户）」，写明写文档/生成 HTML 仅当用户明确要求时做、调研结论不要顺手落文档。
- `server/internal/tool/document.go`：`audience` 示例去掉「调研底稿」。
- 测试：`agent/worker_writes_test.go` 固定 contentPlaybook 新文案。
- 同步设计文档：`docs/design/worker-subagent/design.md`、`docs/design/context-governance/worker-cost.md`、`docs/design/document-audience/design.md`。

## 风险

- 纯提示词约束，用户 brief 里明确写「整理成文档/页面」时仍会正常创建（预期行为）；极端情况下模型仍可能自行创建，需线上观察。
