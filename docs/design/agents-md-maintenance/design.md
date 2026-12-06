# AGENTS.md 维护机制（release 收口）

## 问题

AGENTS.md 不在「文档要跟着改」的强制链里（那条只覆盖 `docs/design/`、`docs/bugs/`、`docs/code-review/`）。功能在独立 worktree 里并行开发，agent 看不到全局文档，也没有触发点，导致 AGENTS.md 长期靠事后打补丁（2026-12-06 审计发现 6 处事实漂移 + 6 项新能力未写入）。

## 决定

- 功能 worktree **不直接改** AGENTS.md，只在设计文档尾部记 `## AGENTS.md 影响`。
- **release 分支是唯一写入口**：合 main 前一次性对账，单独提交。
- 结构事实用脚本硬校验；行为/语义描述由 release 时按 diff 人工判断。
- 推 main 时 pre-push 再跑一次脚本，作为最后硬门。

## 机制

1. 触发清单写进 AGENTS.md「AGENTS.md 的维护」一节（常驻上下文）。
2. `scripts/check-agents-md.py` 双向校验：源码有文档没有（MISSING）、文档有源码没有（STALE）。
3. `.githooks/pre-push` 只在推 `main` 时跑脚本；功能分支不拦，避免 worktree 被迫改 AGENTS 产生冲突。
4. `/release` 命令固化流程：merge → 静态门 → 对账 → UI 回归 → 证据 → 等用户合 main。
5. fullship/ship 收尾在设计文档尾部写影响票据。

## 脚本契约

| 检查 | 数据源 |
|---|---|
| `internal/` 目录 ↔ 目录树 | `server/internal/*/` |
| `Shared/` 目录 ↔ 目录树 | `client/xHelper/xHelper/Shared/*/` |
| 顶层配置 key ↔ 配置段 | `server/conf/config*.yaml` |
| `${VAR}` ↔ 敏感变量 | `server/conf/config*.yaml`（跳过注释、`HOME`/`VAR`） |
| 工具名 ↔ Tool 表 | `server/internal/tool/*.go` 的 `Name()` 字面量 |
| `make X` ↔ Makefile | 常用命令代码块 |
| 引用的 `docs/...` 路径存在 | AGENTS.md（跳过「已知过时/废弃」与含 `<`/`*` 的模板） |

退出码：0 = 通过；1 = 有未对齐项。`--selftest` 校验解析器。

## 非目标

- 不自动改写行为/语义描述（机器判断不了「参数有意不传」这类契约）。
- 不把检查放进 `make ci`：多 worktree 并行时会逼着每个功能分支改 AGENTS.md，回到冲突。
- 不校验脚本管不到的计数（条数、体积、项数）——写法上要求「约」或删除。

## 首次对账清理项

- 目录树：删 `eval/`，补 `imagegen/`；`Shared/` 补 `LocalArtifacts/`。
- 配置：补顶层 key `image_gen`、`IMAGE_GEN_API_KEY`。
- SSE：补 `image_card`、`meta`。
- 工具行：`html` 写明细粒度 patch、`image_gen` 注明注册条件。
- 其他：`make ci`/`cover` 描述、CEF 回归项数、`DynamicToolLoader`、intro 的后处理记忆、`ImageRef`/`image_cards_json`、`llmcost` 的 `Recorder`。

## 验收

- `python3 scripts/check-agents-md.py` → 0。
- `python3 scripts/check-agents-md.py --selftest` → ok。
- 模拟推 `main`：hook 先跑脚本；功能分支不跑。
- `make hooks` 安装更新后的钩子。
