# 后端陈旧功能清理 · 代码评审记录

- 日期：2026-12-05
- 分支：`feat/backend-stale-cleanup`（基于 `main@98cb5a74`，未提交）
- 范围：删除 eval、动态工具、ScheduledTask、Message Trace 列表、post_chat 记忆抽取、笔记写路径遗留、notes/summaries 孤儿页、replay 对比、event-bootstrap；保留 prompts、Web 图片库占位页、chunk 向量。

## 第 1 轮（reviewer 子代理）

结论：**VERDICT: MINOR**（无 P0/P1，1 条 P2 + 5 条 P3）。

| 级别 | 位置 | 问题 | 处理 |
|---|---|---|---|
| P2 | `docs/design/event-threads/design.md` | 恢复 event-bootstrap 时会因 `UpdateSummaryUncapped` 已删除而编译失败，原文只写「依赖可能变动」 | 已补充：恢复工具时需同时恢复该方法，或把调用改为 `UpdateSummary`（按 1000 字截断） |
| P3 | `docs/design/mac-apps/browser-uitest-harness/design.md` | 条数仍写 53/62 | 已同步为 52/61 |
| P3 | `server/internal/agent/dialog.go` | 注释残留「不要为了记忆口径改常量」 | 已删除悬空从句 |
| P3 | `server/internal/agent/post_chat_group.go` | `GetUserMessages` 注释仍列已删除的 worker | 已改为只列画像 worker |
| P3 | `server/internal/config/config.go` | 删除 `MemoryExtractTemperature` 后残留「!= nil」注释 | 已删除 |
| P3 | `server/internal/llmcost/types.go` | `SubReplay` 无引用 | 已删除 |

评审另指出 `UserMemoryRepo.ListBySourcesAfter` / `CountBySources` 可能成为死代码；已确认仅 event-bootstrap 与测试使用，连同测试一并删除。

## 评审未覆盖、由实现侧补验

- `cd server && make ci` 全绿（覆盖率 81.96% ≥ 80%）。
- `cd front-end && npm run build` 通过。
- 全仓 `rg` 确认 front-end / client 无 `/api/notes`、`/api/summaries`、`/api/tools`、`message-traces` 残留。
- `server/scripts/api-test.sh` 已无 `api-test-tools.sh` 引用；`bash -n` 通过。
- UITest `suite.json` 与 `pytest --collect-only` 完全一致（61 条）。

## UI 验收门

- 首轮 `run_uitest.sh --regress`：60 passed / 1 failed，失败为 `native_05_open_file_panel` 的 AXOpen `effect=indeterminate`（环境/交互 flake；同用例单跑通过）。
- 复跑 `run_uitest.sh --regress`：**61 passed**，验收门后端/前端/Swift/dev/UI 全部 rc=0。
- 报告：`.opencode/html/uitest-p0b/20261205-113041/report.html`
