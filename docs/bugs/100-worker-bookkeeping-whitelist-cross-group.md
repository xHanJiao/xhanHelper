# Worker 工具组白名单跨组误杀其他服务端工具

> 2026-12-24 · 线上数据复盘（2026-12-23 dump）发现 · 状态：待修复

## 问题表现

同一个 worker 任务同时选择 `bookkeeping` 和其他工具组时，其他组的服务端工具会在请求体里消失，但 system prompt 仍包含对应组 playbook；模型看得见指引、调不到工具。

线上数据（2026-12-23）：

| 子会话 | 角色 / 工具参数 | 请求体实际工具 | 影响 |
|---|---|---|---|
| `a97f0aa6`、`5051c4ff` | 角色 `bookkeeping_review`（groups=`retrieval,bookkeeping`） | 仅 7 个 bookkeeping 只读函数 + 4 个常驻工具，**retrieval 5 个工具全缺** | 角色 playbook 要求“必要时用 retrieval 查历史约定”，实际不可用 |
| `badca4ac`、`5ecebaa3` | 通用 worker（`tools=["content","bookkeeping"]`） | 仅 bookkeeping 只读 + 常驻工具 + `expose_tools`，**content 的 `document/html/web/image` 全缺** | 模型反复 `expose_tools.enable` 得到“已启用”提示，最后只能绕过工具组用 `shell`/`fs` 改本地文件 |
| `badca4ac` 续跑 | `content,retrieval,files,bookkeeping` | content/retrieval 服务端工具仍缺（客户端 fs/shell 正常） | 续跑仍无法恢复 content 工具 |

共 5 次实际运行受影响（2 次 `bookkeeping_review`、2 次通用新建、1 次通用续跑）。

## 根因

- `server/internal/tool/worker_groups.go` 的 `WorkerGroupServerFuncWhitelist(groups, toolName)` 遍历所选组：
  - 某组声明了 `ServerFuncWhitelist`（当前只有 `bookkeeping`）且 map 中没有 `toolName` 时，直接返回 `[]string{}` 表示 fail-closed 拒绝。
  - 但 `toolName` 可能属于另一个**未声明白名单**的组（如 `unified_search` 属于 `retrieval`、`document` 属于 `content`）。函数不知道工具归属，把“不属于该白名单组”误判为“该组拒绝此工具”。
- `server/internal/agent/worker.go` 的 `buildWorkerToolset` 把返回值 `[]` 当作“有效函数白名单为空”，过滤后工具定义变成 0 个函数；`server/internal/tool/worker_role_validate.go` 的角色白名单校验同样会被误拒（角色给 retrieval 工具写 whitelist 时被判“不在组级只读白名单内”）。
- 现有测试只覆盖“两个白名单组限制同一个 tool 时取交集 / 缺 key fail-closed”，没有覆盖“白名单组 + 无白名单组”的组合。

## 修复方案

`WorkerGroupServerFuncWhitelist` 改为接收 `*Registry`，按工具真实归属组应用白名单：

- 对每个选中组：
  - 没有 `ServerFuncWhitelist` → 跳过；
  - 声明了白名单但该组的 server 工具不包含 `toolName` → 跳过（此工具由其他组负责）；
  - 声明了白名单且该组包含 `toolName` → 应用白名单；map 缺 key 仍返回空切片 fail-closed。
- 更新 `agent/worker.go`、`tool/worker_role_validate.go`、`tool/worker_role.go` 的调用点与测试。
- 回归测试覆盖：
  1. `WorkerGroupServerFuncWhitelist(reg, ["bookkeeping","retrieval"], "unified_search") == nil`；`(..., "bookkeeping")` 仍返回 7 个只读函数；组包含工具但缺 key 仍 fail-closed。
  2. `buildWorkerToolset(["bookkeeping","retrieval"])`：bookkeeping 仍 7 个只读函数，retrieval 工具完整存在且 `allowed` 正确。
  3. `buildWorkerToolset(["content","bookkeeping"])`：document/html/web/image 完整存在，bookkeeping 仍只读。
  4. `ValidateRoleTooling(reg, ["retrieval","bookkeeping"], {"unified_search":["keyword_search"]})` 通过且保留交集；`buildWorkerToolset` 同时保留 retrieval 白名单与 bookkeeping 只读。
