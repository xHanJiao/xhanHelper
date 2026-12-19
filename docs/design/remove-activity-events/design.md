# 活动埋点（events.db）整体下线 · Phase 2

- 日期：2026-12-19
- 状态：已实现并部署（2026-12-19，提交 `39cedfa2`）
- 分支：`feat/remove-activity-events`
- 相关：`docs/design/activity-events/`（被下线功能的历史设计，保留作考古）

## 估算

估算（开工）：6 面 / 3 缝（0 条需先建探针）/ 1 次真机往返 / 0 个待拍决定 · ~2–4h
估算（定稿）：6 面 / 2 缝（1 需探针）/ 1 次真机往返 / 0 个待拍决定 · ~2–3h

## 定锚

- **做什么**：把活动埋点（events.db）整体下线——服务端、Swift 客户端、前端管理页、配置、测试、文档一次删到 Phase 2（不留兼容 stub、`/api/health` 不再返回 `activity_enabled`、删除 yaml `activity:` 段），现有服务器 events.db 不自动删。
- **不做什么**：不动 LLM 成本/审计（`LlmCostDetail` / `LLMCallIO`）、`monitor`、`event-threads`（`model.Event` / event_worker / event 工具）；不自动删除任何现有 `events.db` 或本地旧数据；不部署、不提交、不改 `AGENTS.md`。
- **怎么算做完**：旧客户端停采兼容性明确（health 缺字段→false、批量上传 404 被 4xx 隔离）；新客户端删净 Activity 代码并首启清理旧本地队列目录；旧会话持久化 `logs` 工具组不报错；新增/保留测试钉住兼容行为；`make ci`（覆盖率 ≥80）、`make ci-frontend`、`swift test`、Swift 类型检查通过；方案文档落盘；reviewer 收敛（PASS 或仅剩 P2/P3）。

## 背景

活动埋点是跨 server / macOS 客户端 / 文档的独立子系统：`server/internal/activity/` 31 个文件约 7.6k 行，客户端 `Activity*` 约 1.1k 行，还横切 agent 轮次、工具调用、GORM 写回调、cron 重算清理、worker 的 `user_action_log` 工具与 `logs` 工具组、`/api/events/batch`、`admin` 的「活动重算」状态。

实际收益很低：没有管理端界面消费，主要消费者只有 worker 的只读工具 `user_action_log`；同时有成本与风险：占磁盘、额外 CPU/IO（历史上有重建事故），events.db 无 `user_id` 列、`attrs/error_msg` 不强制脱敏。决定整体下线，一次做到 Phase 2（原计划的兼容 stub 与 `activity_enabled` 字段也不保留）。

## 方案

### 旧客户端兼容（Phase 2 无 stub）

| 旧客户端行为 | 新服务端行为 | 结果 |
|---|---|---|
| `GET /api/health` 读 `activity_enabled`（`Bool?` 可选字段） | 字段不再下发 | 解码为 `nil` → `?? false` → `DeviceManager.updateActivityRecorder(token: nil)` → 停掉 recorder 与在场/输入监控 |
| `POST /api/events/batch` 上传段 | 路由已删 → 404 | 客户端把 4xx（除 401）归为 `ActivityUploadError.client` → 隔离该段，不重试、不死循环 |
| 新客户端连旧服务端 | 新客户端不再探测/上传 | 其他接口不变，正常工作 |

- CJ 的电脑：打开旧 app 后自动停采；安装新 app 后首启清理本地残留 `LocalPaths.dataRoot/activity` 目录。
- 新客户端首启清理：一次性删除旧本地队列目录（仅该子目录），之后不再创建。

### 删除范围

**服务端**
- 删除整个 `server/internal/activity/`（含 15 个测试文件）。
- `cmd/xhan-helper/main.go`：删除 activity setup / close / maintenance、`-activity-status` / `-activity-recompute` flags、`activity.WrapLLMClient`、`RegisterChangeCallbacks`、`repos.Mem.SetActivity` 等接线。
- `server/scripts/activate-release.sh` 的 `activity_gate` 与 `test-activate-release.sh` 对应 case 删除。
- `agent/`：`turn.go`、`orchestrator.go`、`orchestrator_react.go`、`orchestrator_context.go`、`subagent.go`、`client_tools.go`、`mini_react.go`、`compaction.go`、`cron_runner.go` 去掉埋点 store/emit/outcome 传递与重算/清理/状态字段；取消/失败语义保持不变。
- `tool/`：删除 `user_action_log.go`、`tool/activity.go`、registry 的 activity 注入；去掉 worker `logs` 工具组（`worker.go`、`task.go` 的 schema/playbook/description）。
- **旧会话兼容**：`workerGroupsFromExtra` / union 对持久化的已退役组 `logs` 过滤掉而不是报「未知工具组」，补测试。
- `service/`：`document_repo.go` / `user_memory_repo.go` 去掉 `WithNoEvent` 包装、`SetActivity`、批量删除显式 emit；`middleware/auth.go` 去掉 `markUserActor` / `WithUserActor`。
- `controller/`：删除 `events.go` 与 `/api/events/batch` 路由；`router.go` 去掉 `Activity` 字段；`/api/health` 去掉 `activity_enabled`。`/api/event-threads`、`model.Event`、event_worker 不动。
- `config/`：删除 `ActivityConfig` 及校验；`conf/config*.yaml` 的 `activity:` 段删除。
- `appinit/` 去掉 activity 参数；CronRunner 状态去掉 `activity_recompute_remaining`。
- 清理/改写受影响的测试（agent / controller / tool / config 等）。

**客户端（Swift）**
- 删除 `Activity*.swift`、`BookActivity.swift`、`BrowserActivityCenter.swift`、`Package.swift` 的 `ActivityCore` target 与 `Tests/ActivityCoreTests`。
- 去掉生产者里的 emit（`BrowserToolProvider`、`BookViewModel`、`BookReaderController`、`ChatViewModel+ClientTools`、`BrowserAgentBar`、`BookmarkStore` 等），只删埋点、不改原功能。
- `DeviceManager` 去掉 `refreshActivityCapability` / `updateActivityRecorder` / activity 相关状态；`APIClient` 删除 `uploadActivityEvents`。
- 新 app 首启清理旧 `dataRoot/activity` 目录。

**前端**
- `front-end/src/views/AdminView.vue`：去掉「活动重算」行与「客户端工具见 activity 埋点」脚注。

**文档**
- `docs/design/activity-events/` 顶部标注已下线（保留考古）。
- `.opencode/html/professional-gap-map/summary.html` 同步移除/更新活动埋点相关条目。
- `AGENTS.md` 不直接改，按 release 收口。

### 保留不动

- `LlmCostDetail` / `LLMCallIO` / 成本中心 / `llmcost` 装饰器链。
- `monitor` 与 `/api/admin/health`。
- `event-threads`（`model.Event`、`event_worker`、`event_assembler`、`event` 工具）。
- 现有服务器/本地 `events.db` 文件：代码不自动删，部署稳定后单独确认再处理。

## 验收标准

1. 服务端：`POST /api/events/batch` 不再存在（404）；`GET /api/health` 不返回 `activity_enabled`；`server/internal/activity` 与全部引用 `git grep` 清零。
2. 旧会话兼容：持久化 `extra.worker_tools: ["logs"]` 的会话续跑/合并工具组不报错（测试钉住）。
3. 客户端：Swift 源码无 `ActivityCore` / `ActivityRecorder` / `ActivityClient` 引用；新 app 首启删除旧 `dataRoot/activity` 目录（测试或纯逻辑可验）。
4. 前端：`AdminView.vue` 无活动重算/activity 脚注；`make ci-frontend` 通过。
5. 自动化：`make ci` 通过且覆盖率 ≥80；`swift test` 通过；Swift macOS 源集 `swiftc -typecheck` 通过（iOS 目标能验则验）。
6. 手工兼容：`curl GET /api/health` 无 `activity_enabled`；`curl POST /api/events/batch` 返回 404；新客户端登录后无 `/api/events/*` 请求、不创建 activity 目录；现有 `events.db` 文件 mtime 不再变化。

## 回滚

- 代码回滚到本改动前的提交即可恢复旧服务端与旧客户端。
- 注意：Phase 2 删掉 yaml 的 `activity:` 段后，若单独回滚服务端二进制到旧版本，MySQL 环境会因缺 `activity.db_path` 启动失败；回滚时需一并恢复旧 yaml 的 `activity:` 段（或先备份配置）。
- 现有 `events.db` 未删除，回滚后旧服务端可继续读旧数据。

## 待拍决定

- 现有服务器 / 开发机 `events.db` 文件的归档或删除：部署稳定后另行确认，不在本次自动处理。

## AGENTS.md 影响

- 目录结构：删除 `server/internal/activity/` 包与 `client/xHelper/Shared/Services/Activity*` 文件，`AGENTS.md` 目录树与工具表需去掉 `user_action_log` 与 `logs` 工具组。
- 配置：删除顶层 `activity` 配置段（`enabled` / `db_path` / `day_timezone` / `watermark_mode`），`AGENTS.md` 顶层 key 列表同步去掉。
- 常读文档 / 已知过时：把 `activity-events` 从常读移到「已知过时/废弃」，注明活动埋点已下线；events.db 纪律段落可标废除。
- 后台任务 / 数据模型 / 命令：`CronRunner` 不再跑埋点重算/清理；`-activity-status` / `-activity-recompute` flag 删除；客户端 `ActivityRecorder` 与 `/api/events/batch` 删除。
