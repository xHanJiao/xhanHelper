# 服务端日志统一迁移到 zap（含分享 token 脱敏）

- 日期：2026-12-25
- 状态：实现完成，待实现评审
- 分支：`feat/server-logging`（待开）
- 相关：`server/internal/controller/document_share.go`、`server/internal/service/document_share_repo.go`、`server/internal/middleware/logging.go`、`server/internal/tool/logging.go`、`server/internal/service/db.go`

## 估算

- 估算（开工，方案阶段补记）：5 面 / 1 缝（1 需探针）/ 0 次真机往返 / 0 个待拍决定 · ~4–8h
- 估算（定稿）：5 面 / 1 缝（1 需探针）/ 0 次真机往返 / 0 个待拍决定 · ~4–8h
  - 面：`internal/logging` 地基（含 GORM 适配）、分享 token / 凭据日志脱敏、全量调用点迁移、测试捕获迁移、文档/门禁
  - 缝/探针：生产 journald 下 zap console 的实际显示与仓库外日志采集/告警脚本兼容，只能上线后确认（不在本次部署范围）

## 定锚

- **做什么**
  1. 把服务端（`server/internal` + `server/cmd`）全部标准库 `log.*` 迁移到 `uber-go/zap`，**本次一个专题迁完**，不保留 `log.Printf` 存量，不做 `slog` 桥接。
  2. 新增 `internal/logging` 统一初始化、格式、级别、测试捕获；GORM 日志也收口到同一出口并只输出参数占位符。
  3. 修掉公开分享接口错误日志明文打印完整 token 的缺口（两处），同时收口同类的 token / API Key / 用户正文日志泄漏与请求日志里的 `/s/<token>` 路径泄漏。
- **不做什么**
  - 不改接口、数据库 schema、`config.yaml` 顶层结构；不引入 `LOG_FORMAT` / 采样 / 异步日志 / 应用内日志轮转（仍由 journald 或文件重定向负责）。
  - 不做全量日志文案大改：保留 `[模块]` 前缀和既有消息语义；不把每条低价值生命周期日志都强行拆成字段。
  - 不迁移前端与 Swift 客户端（它们没有 Go `log.Printf`）；不改现有鉴权/工具结果/请求体脱敏的总体策略（只按下面清单补漏）。
  - 不部署、不提交、不改既有历史日志文件；历史已落盘的泄漏 token 不在代码层自动清理。
- **怎么算做完**
  - `internal` / `cmd` 所有 `.go`（含测试）不再 import 标准库 `log`，不再有 `log.*` 调用（静态守卫测试钉住）。
  - `internal/logging` 初始化/默认 logger、级别解析、console 格式、并发安全测试捕获有单测；分享/访问计数失败日志不含 token；`/s/<token>` 路径日志不吃 token；GORM SQL 日志不含参数值。
  - `RequestLogger` / `NewLoggingWrapper` 签名改为 `*zap.Logger`，所有调用方与测试更新；原有脱敏/摘要断言语义保留，并补 `POST /api/admin/users` 请求体脱敏、工具 INPUT 不落参数正文的断言。
  - `make ci` 通过，总覆盖率不低于现有阈值（80%），新增/改动核心逻辑单测覆盖率 ≥90%。
  - 方案经 reviewer 复审无 P0/P1 后进入实现；`docs/design/server-logging/design.md` 留档，AGENTS.md 影响记在文档尾部，按 release 收口时更新。

## 背景与问题

1. **分享 token 明文进错误日志**
   - `server/internal/controller/document_share.go:78`：`ViewSharedDocument` 查询失败时 `log.Printf("... token=%s err=%v", token, err)`，打印完整分享 token。
   - `server/internal/service/document_share_repo.go:94`：`IncrementVisitCount` 更新失败时同样打印完整 token。
   - 分享 token 是公开访问凭据（30 天有效，可撤销重建）；公开路径的 HTTP 请求日志已处理 query 与 `/api/share/*`，但这两条错误日志绕过了脱敏。
   - **路径也漏**：文档分享/消息分享的前端路由是 `/s/:token`、`/s/messages/:token`（`front-end/src/router/index.js`）；`middleware/logging.go:103` 对 `/s/...` 只清 query、原样保留 path，Go 内嵌前端（`NoRoute` 走 `RequestLogger`）与 helper nginx access log（map 只匹配 `/api/share/*`）仍会把 path 里的 token 写出。
   - `server/internal/middleware/auth.go:57` 打印被截断到 12 字符的认证 token 片段（`truncateToken`），也属于凭据片段，应移除。
   - GORM 默认 logger 在慢 SQL / SQL 错误时输出带参数的 SQL，查询 token 的失败语句也可能把 token 写进日志。
2. **已有日志里的其它敏感内容**
   - `internal/app/init_db.go:75-78` 启动配置摘要打印 LLM / Embedding API Key 前 8 位。
   - `internal/llm/embedding.go:58,86` 打印 API Key 前缀与待 embedding 文本前 80 字；`deepseek.go` / `ark.go` / `doubao.go` 打印 `last_msg`、响应文本或错误 body 原文。
   - `middleware/logging.go:44-49` 的 `redactedBodyPaths` 漏了 `POST /api/admin/users`（请求体含明文 `password`）；`tool.LoggingWrapper` 的 INPUT 打印完整 `args`，工具参数可能包含文档/笔记正文。
3. **日志体系**
   - 服务端非测试代码共 **988 处** `log.Printf/Fatalf/Fatal/Println` 调用，分布在 **160 个文件**（其中 `Printf` 961、`Fatalf` 18、`Fatal` 7、`Println` 2）；另有 **25 处生产 `log.Default()`**（传给 `NewLoggingWrapper` / `RequestLogger`）、`appinit/agents.go:157` 把 `log.Fatalf` 当函数值传入，3 个入口设 `log.SetFlags`；非测试代码共 162 个文件 import `"log"`。
   - 全部是标准库日志：无级别、无结构化字段、无法按 level 过滤；入口 `cmd/xhan-helper/main.go` 设置 `LstdFlags | Lshortfile`。
   - **30 个测试文件** import `"log"`（含 `worker_catalog_test.go` 的 `log.Default()`），其中 25 个用 `log.SetOutput` / `log.SetFlags` 捕获全局日志，其余用 `log.New(&buf, "", 0)` 注入捕获。
   - 生产通过 systemd/journald（`make logs` → `journalctl -u xhan-helper -f -n 200`）或 nohup 文件采集日志；仓库内脚本只 `tail`/`journalctl`，没有解析应用日志格式的消费者。

## 选型

**选 `uber-go/zap`**（`go.uber.org/zap`，确认时取最新稳定 v1.27.x）：

| 候选 | 结论 |
|---|---|
| `uber-go/zap` | **选它**：强类型 `Logger` + `SugaredLogger` printf API 可承接现有 961 处 `Printf`；成熟、文档全、测试 observer 齐全；Console/JSON encoder、caller、stacktrace、level 都开箱即用 |
| `rs/zerolog` | 更轻、更快、JSON 原生；但链式 API 对现有大量 printf 文案迁移略别扭，当前日志以人读为主，性能不是瓶颈 |
| `log/slog` | 标准库零依赖；但本次全量迁移，桥接兼容的核心收益不存在，且性能和字段/错误栈工具链不如 zap |
| `logrus` | 上游维护模式，不新引入 |

迁移后**不再保留** `log/slog` 兼容桥接：存量一次迁完，新代码只走 zap。

## 方案

### 1. `internal/logging`：统一初始化与全局出口

新增包 `server/internal/logging`（约 120 行 + 测试）：

- **始终有可用 logger**：包初始化一个默认 Info/stderr console logger；`L()/S()` 永远不返回 nil，未调 `Init()` 的单测、`config.Load` 测试或未接线入口不会 panic。
- 全局状态存 `atomic.Pointer[loggerSet]`（`{l *zap.Logger; s *zap.SugaredLogger}`，二者派生自同一 logger）：
  - `Init() error`：读取环境变量 `LOG_LEVEL`（`debug|info|warn|error`，大小写不敏感，缺省 `info`），构造新 logger 后原子替换；非法级别返回 error，由入口进程打印错误到 stderr 后以非 0 退出（不静默降级）。
  - `L() *zap.Logger` / `S() *zap.SugaredLogger`：读取当前 bundle；`S()` 与 `L()` 共享同一底层 core 和级别。
  - `Replace(l *zap.Logger) (restore func())`：仅供 `logtest` 原子替换全局 bundle（同时更新 L/S），返回恢复用闭包；并发安全。
- 固定 encoder 配置：
  - `zapcore.NewConsoleEncoder`，**无色**（`CapitalLevelEncoder`，避免 journald/文件出现 ANSI 转义码）；
  - 时间 `ISO8601TimeEncoder`（带毫秒/时区）、`ShortCallerEncoder`、Level 大写、`LineEnding: "\n"`；
  - `zap.AddCaller()`；`zap.AddStacktrace(zapcore.ErrorLevel)`（Error 及以上带栈；Error 按级别规则只用于意外失败，预期 4xx/降级不算 Error）；
  - 不注册 Sync 关闭钩子：stderr 每次 `Write` 直接落到 fd，无需缓冲刷新，避免终端/管道上 `Sync()` 返回 `EINVAL` 的噪音。
- 入口接线：
  - `cmd/xhan-helper/main.go`：启动最前面 `logging.Init()` 替换 `log.SetFlags(...)`；`Init()` 失败时 `fmt.Fprintln(os.Stderr, ...)` + `os.Exit(1)`；后续启动/退出失败日志走 `logging.S().Fatalf` / `logging.L().Fatal`；`-check-config` 成功仍 stdout 打印 `config ok`。
  - `cmd/profile-rebuild/main.go`、`cmd/entity-gc/main.go`：同样最前面 `Init()` 并去掉 `log.SetFlags`。
  - 其他 cmd（`voice-smoke`、`sandbox-normalize`）当前未使用 `log`，不接。
- 日志行形态示例（保持 `[模块]` 前缀；错误参数放字段不再拼进 msg）：
  ```text
  2026-12-25T12:34:56.789+0800	INFO	controller/chat.go:329	[chat] create conversation	{"user_id": "u1"}
  2026-12-25T12:34:57.001+0800	ERROR	service/document_share_repo.go:93	[share] increment visit count failed	{"error": "database is locked"}
  ```
- 级别规则（迁移时逐条判定，不按文案关键词机械猜测）：
  - `Error`：当前操作意外失败且已向上返回/响应 500/502、DB/LLM/IO 错误、后台任务失败；
  - `Warn`：有意降级/跳过/重试/冷却/达到上限/客户端输入拒绝，以及「主流程成功但附带动作失败」；
  - `Info`：正常生命周期、配置启动摘要、HTTP/SSE 请求日志、工具调用摘要、定时任务正常完成；
  - `Fatal`：进程无法继续启动/运行，保持 `os.Exit(1)` 且不执行 defer（与标准库 `log.Fatal` 语义一致）。
- 结构化字段规则：
  - 所有错误对象用 `zap.Error(err)`，不把错误值 `%v` 拼进 msg 再重复一份；
  - 关键排查路径（分享/鉴权/HTTP+SSE 请求/工具包装器/聊天与 compaction 错误/后台 worker 失败）把 id、耗时、计数、状态、错误放字段，msg 只留人读描述；
  - 低价值纯生命周期日志可保留原文用 `S().Infof/Warnf`，但必须给出正确 level；
  - 仍保留 `[模块]` 前缀，便于现有 grep 习惯；
  - **凭据**绝不进任何字段或 msg（token / 密码 / API Key / Authorization）；**用户/模型正文**不作为本次新增或迁移日志的内容，LLM/agent/工具参数/错误值里的正文只记长度或计数；
  - 例外：`RequestLogger` 保留既有请求体策略（认证类 `<redacted:auth>`、`/api/chat` 与 `/api/chat/tool-result` 只记长度、其余非认证文本请求体照旧记录 `body`）；本次只把 `/api/admin/users` 补进凭据路径，不改变其它端点的请求体记录范围。
- 不把 logger 作为依赖逐层注入 160 个文件；只保留现有两处显式注入点（见下）供隔离测试。

### 2. GORM 日志收口（安全 + 统一出口）

`internal/logging/gorm.go` 提供 `GormLogger(logger *zap.Logger, slowThreshold time.Duration) gormlogger.Interface`：

- 实现 `gorm.io/gorm/logger.Interface` + `ParamsFilter`；`ParamsFilter` 永远返回 `(sql, nil)`，让 GORM 用 `?` 占位符（不把参数值交给日志）。
- 内部保存 `level gormlogger.LogLevel`（初值 `Warn`）：
  - `LogMode(l)` 返回携带新 level 的副本（不改共享实例），`Silent` 时全部方法直接返回；`Info/Warn/Error` 按 level 阈值转发到 zap 对应级别（保持 GORM 框架自身的错误/警告，不丢日志、不拼 SQL 值）。
  - `Trace`：`Silent` 直接返回；
    - `err != nil && !errors.Is(err, gorm.ErrRecordNotFound)` 且 level ≥ Error → `Error`，字段 `error` / `sql` / `rows` / `elapsed_ms`；
    - `err == nil && elapsed > slowThreshold` 且 level ≥ Warn → `Warn`，字段 `sql` / `rows` / `elapsed_ms` + `slow_sql`；
    - level ≥ Info → 普通 SQL 以 `Debug`/`Info` 输出（`NewDB` 默认 `Warn`，不会打开）。
  - 跳过 `gorm.ErrRecordNotFound`（避免公开链接探测/正常不存在刷 Error，属有意降噪，文档+测试钉住）。
- `service.NewDB`：`gorm.Open(..., &gorm.Config{Logger: logging.GormLogger(logging.L(), 200*time.Millisecond)})`；不再向 stdout 写 GORM 自带纯文本。
- 单测（直接用 `logtest.New` + buffer，测适配器本身）：`ParamsFilter` 返回 nil 参数且 SQL 为 `?`；错误查询带参数 `SECRET` 日志无 `SECRET`；`ErrRecordNotFound` 不输出；慢查询输出；`LogMode(Silent)` 全静默；`Info/Warn/Error` 按 level 转发；`LogMode` 不篡改原实例。
- 边界：MySQL 驱动返回的错误文本本身可能带绑定值（例如唯一键冲突 `Duplicate entry 'xxx'`）；`ParamsFilter` 只保证 SQL 文本与参数不落入 `sql` 字段，不额外改写 driver error。分享 token 为 UUID、冲突可忽略；若后续要求更严，在 GORM 适配层只记错误类型/错误码，不记原始 error 文本。

### 3. 敏感信息 / 凭据日志脱敏

| 位置 | 处理 |
|---|---|
| `controller/document_share.go` `ViewSharedDocument` | 不再打印 `token`；`ErrShareExpired` / `gorm.ErrRecordNotFound` 是预期 404 → `Info`（仅 `zap.Error(err)`）；其他 DB 错误 → `Error`（`zap.Error(err)`）；响应文案不变 |
| `service/document_share_repo.go` `IncrementVisitCount` | 失败从 `log.Printf` 改 `Warn`（`zap.Error(err)`），不带 token；访问本身已成功，属有意降级 |
| `middleware/logging.go` `sanitizeLogRequest` | 补 `/s/...` 路径打码：`/s` 原样；`/s/messages/<任意>` → `/s/messages/<redacted>`；其他 `/s/<任意>` → `/s/<redacted>`；query 一律清空。`/a/<id>` 保持只清 query（id 非凭据）；`/api/share/*` 逻辑不变 |
| `middleware/logging.go` `redactedBodyPaths` | 加 `POST /api/admin/users`（请求体含明文 password，返回 `<redacted:auth>` 且 handler 仍读到完整 body）；补请求日志不含密码断言 |
| `middleware/auth.go` 本地环境不匹配 | 去掉 `got %q` 的 token 片段；只记录 `want prefix` 与 path；删除不再使用的 `truncateToken` |
| `server/nginx-helper.conf.example`（tracked 模板） | map $uri 增加 `/s/messages/<任意>`、`/s/<任意>` 打码规则；本地未入库的 `server/nginx-helper.conf` 同步补同样规则（安装需手工，不在自动部署内；在风险/部署说明中写明） |
| `internal/app/init_db.go` | 启动摘要不再打印 LLM/Embedding API Key 前缀；只留 provider/model/base_url 等非凭据项 |
| `internal/llm/embedding.go` | 请求/完成日志去掉 `key=...` 与 `text=...`，改 `text_chars`（rune 数）等非内容字段；非 200 返回错误也去掉响应 body（仅状态码 + `body_len`），避免调用方 `zap.Error(err)` 带入正文 |
| `internal/llm/retry.go` `StatusError` | `Body` 字段保留（`overflow.go` 判定要用），但 `Error()` 只返回 `status <code>`，不再拼 `Body`；调用方 `zap.Error(err)` 不带响应正文；补测试：`Error()` 不含 Body 且 overflow 判定仍命中 |
| `internal/llm/{deepseek,ark,doubao}.go` | 请求日志去掉 `last_msg`；响应/工具调用/错误 body 不再打印文本或 JSON 内容，只记长度/计数/状态；`doubao.go` 返回错误文案去掉 `respBytes`（改为状态 + `body_len`），`deepseek`/`ark` 的 `StatusError` 走上面 `Error()` 收口；其它非 200 错误返回链复核不夹带正文；错误返回值状态码/类型语义不变 |
| `internal/agent/{orchestrator_verify,profile_worker,event_assembler,record_loop_tools,record_loop,record_loop_persist,topic_namer,mini_react}.go`、`internal/tool/reminder.go`、`internal/tool/unified_search_semantic.go` | 去掉正文日志：`raw=` / `topic %q` / `cand=%.40s` / `msg.Content` / `tc.Args` / `args=` / `content=%s` / `body=%q` / `trigger=%q` / sub-query 文本等一律改为长度/计数或删除；保留 id、attempt、success、length 等非内容字段。`record_loop_persist.go` 的 topic 文本、`record_loop.go:165` 候选内容、`topic_namer.go:83` 标题输入、`mini_react.go:337` 工具参数、`reminder.go:347/356/361` 生成正文均改为长度 |
| 新增回归测试 | 控制器/服务层用假 token 触发失败路径，断言捕获日志不含 token；`RequestLogger` 断言 `/s/<token>`、`/s/messages/<token>` 均打码、`/api/admin/users` 密码不出现；auth 环境不匹配断言不含 token 片段；GORM 参数占位测试；Embedder 请求日志断言不含 API Key/输入文本（fake HTTP server + capture 或提取纯函数测）；LLM 错误链（`StatusError.Error()` / doubao / embedding 非 200）断言日志与 `err.Error()` 不含响应正文；reminder/mini_react/topic_namer/record_loop 等清单内路径用 sentinel 正文断言日志不含该正文；静态守卫扩展检查已知正文变量/字段不直接作为日志参数 |

其他已有 token 日志点复核：`middleware/logging.go` 对 `/api/share/*` 的 token 段已打码；`RequestLogger` 不再把 `/s/<token>` 路径原样放行。历史已写入 journald/文件/nginx access log 的 token 无法由代码清理；分享 token 30 天过期且可撤销重发，若怀疑泄漏由运维撤销分享并按部署权限清理日志。`server/nginx-helper.conf` 未入库且不会被 `make deploy` 安装，需要随上线手工安装/ reload（与既有 nginx 变更流程一致）。

### 4. 全量迁移（988 处格式化调用 + 25 处 `log.Default` / 函数值 / 30 个测试文件）

按批次改，每批 `go build ./...` + 相关包 `go test`，最后统一 `make ci`：

1. 地基：`internal/logging`（含 GORM 适配 + 测试辅助）、分享 token / 路径泄漏修复、回归测试；
2. `middleware`、`controller`、`service`；
3. `tool`、`agent`、`internal/llm*`；
4. `app`、`appinit`、`config`、`backup`、`async`、`idgen`、`entitygc`、`util`、`imagegen`、`monitor` 等；
5. `cmd/*`；
6. 测试捕获迁移 + 静态门禁 + 文档核对。

映射规则：

- `log.Printf` → 按上面级别规则改 `logging.L().Error/Warn/Info(..., zap.Error(err), ...)`（关键/错误路径）或 `logging.S().Infof/Warnf(...)`（消息型日志）；
- `log.Fatalf` / `log.Fatal` → `logging.S().Fatalf` / `Fatal`（注意 `Fatal` 是 Println 风格）；`log.Println`（2 处）→ `logging.S().Info`（或按语义升级）；
- `log.Default()`（25 处生产 + 1 处测试）→ `logging.L()`（测试用 `logtest.New` / `logtest.Capture`）；
- `appinit/agents.go:157` 的函数值 `log.Fatalf` → 传闭包 `func(format string, args ...any) { logging.S().Fatalf(format, args...) }`（保持 `onFatal` 测试注入点可用）；
- 错误文本保留原有 `[模块]` 前缀和中文信息，测试断言语义不变的前提下允许字段化展示差异；
- 特例：
  - `middleware.RequestLogger(logger *zap.Logger)`：保留全部 `peekBody` / `sanitizeLogRequest` 脱敏逻辑；`http`/`sse` 改为 `logger.Info` + 字段（msg 保留 `[http] METHOD path` / `[sse] METHOD path`，字段含 `rid/api/client/status/duration_ms/query/body` 等）；`appinit/router.go` 传 `logging.L()`。请求体既有策略保持不变（见 §1 例外）：只补 `/api/admin/users` 进 `redactedBodyPaths`，不把其它文本端点改成只记长度。
  - `tool.LoggingWrapper` / `dataRawID`：`logger *zap.Logger`；OUTPUT 保持「只打摘要、不打完整结果正文」；**INPUT 不再打印完整 args**：`len(args) <= 4096` 字节时解析 JSON 顶层对象，只记排序后的字段名列表 + `args_bytes` / `args_chars`；超过 4096 字节（文档/HTML 正文等大参数）**不解析/不复制**，只记 `args_bytes` + `args_parse_skipped=true`；非对象/解析失败只记 `args_bytes` + 解析错误（不落原值）。字段化 `success/data_bytes/data_runes/raw_id/writes/error/elapsed_ms`；`dataRawID` 解析失败用 `Warn` 仅记录错误。补断言：参数正文/密码类值不出现在日志，大 payload 不触发解析（输出仅长度/跳过标记）。
  - 迁移后删除各文件对 `"log"` 的 import；非测试与测试代码达到 0 import。
- 不强行把每个 `key=value` 文案拆字段，但错误日志一律 `zap.Error`，登录/分享/HTTP/工具/聊天/compaction/worker 等排查路径按字段输出。

### 5. 测试辅助与测试迁移

- 新增 `server/internal/logging/logtest`（仅测试用包）：
  - 定义并发安全的 `logtest.Buffer`（内含 `sync.Mutex`，提供 `Write` / `String` / `Reset` / `Len`），所有写与读共用同一把锁；
  - `Capture(t *testing.T) *Buffer`：通过 `logging.Replace` 将全局 bundle 原子替换为写入 `Buffer` 的 console logger（级别 Debug 以捕获全部级别），返回 `*logtest.Buffer` 并 `t.Cleanup` 恢复；异步 goroutine 写旧 buffer 与测试 `buf.String()` 读之间也由 Buffer 锁保护，无 data race；恢复后才调用 `logging.L()` 的异步日志落到新全局 logger（测试不应依赖 cleanup 后的异步日志）。
  - `New(t *testing.T) *zap.Logger` / `NewWithBuffer`：给 `RequestLogger` / `NewLoggingWrapper` 等显式注入点使用，输出格式与生产一致的 console encoder（测试可省略时间/caller 减少噪音，字段/msg/level 一致）。
  - 当前全仓 `t.Parallel()` 为 0；helper 用原子替换 + 锁保护 buffer，仍要求并行测试用注入式 `New`。
- **30 个** import `"log"` 的测试文件迁到上述辅助（含 `worker_catalog_test.go` 的 `log.Default()`）；特例：
  - `middleware/logging_test.go` / `logging_redact_test.go` 改用 `logtest.New` 注入，断言字段名/值随新格式更新，但仍断言敏感内容不出现。
  - `tool/logging_summary_test.go` 等把 `log.New(&buf, "", 0)` 改 `logtest.New`；原来 `success=true` 等断言改为结构化输出中对应字段/值。
  - 各测试里 `log.SetOutput(&buf)` + `log.SetFlags(0)` 改 `logtest.Capture(t)`；只删 `SetFlags`。
- 新增 `internal/logging` 单测：默认 logger（未 Init 时 `L()/S()` 非 nil）、`LOG_LEVEL` 合法/非法、级别过滤、encoder 无 ANSI、Error 带 stacktrace、`Capture` 恢复全局/并发 swap 不 race（可 `go test -race ./internal/logging/...`）、异步写 + 并发读 `logtest.Buffer` 的 race 测试、`GormLogger` 全部行为。
- 静态守卫测试（`internal/logging/log_guard_test.go`）：用 `go/parser` 扫描 `server/internal`、`server/cmd` 的全部 `.go`（含 `_test.go`），断言无 `"log"` import；并扫描日志调用行禁止已知正文变量/格式直接入日志（`last_msg`、`args=`、`cand=`、`raw=`、`msg.Content`、`resp.Content`、`tc.Args`、`topic %q` 等模式；注释/测试白名单受限），防回退。
- 分享 token 回归测试：控制器层 `ViewSharedDocument` 失败（过期/不存在/DB 错）与 repo 层 `IncrementVisitCount` 失败，日志不含假 token；auth 本地环境不匹配日志不含 token；`RequestLogger` 的 `/s/<token>`、`/s/messages/<token>`、`/api/admin/users` 密码脱敏；工具 INPUT 不含参数正文且大 payload 仅记长度/跳过；正文清单路径（reminder / mini_react / topic_namer / record_loop / LLM 错误链）用 sentinel 断言不泄漏正文。

### 6. 文档与 AGENTS.md

- 新增本设计文档；不新增用户可见 API/配置。
- 同步既有描述请求日志脱敏的设计文档（`docs/design/desktop-import/release-plan.md`、`docs/design/desktop-import/test-cases.md` 等）中「token 只在 query / `/s` 不记 query」的范围，补 `/s/<token>` 路径打码的「后续变更」；`docs/design/html-artifact/design.md` 如有旧表述一并更新。
- AGENTS.md 影响（release 收口时更新）：
  - 目录树新增 `internal/logging/`（`logtest/` 为其测试辅助包）；
  - 依赖/技术栈：后端日志使用 `uber-go/zap`；环境变量增加 `LOG_LEVEL`；
  - 错误处理约定里的 `log.Printf` 说明更新为 `logging.L().Error/Warn/Info` 或 `logging.S()`；
  - 注明全量迁移完成，非测试与测试代码禁止 import `"log"`。

## 测试与验收

1. `make ci`：`go build ./...`、`go vet ./...`、`go test ./... -coverprofile` 全绿且覆盖率 ≥ `COVER_MIN`；本次新增/改动核心逻辑覆盖率 ≥90%；`go test -race ./internal/logging/...` 通过。
2. 守卫测试：`internal` / `cmd` 所有 `.go`（含测试）不再出现标准库 `log` import / 调用。
3. 安全断言：公开分享失败两处、auth 本地环境不匹配、GORM 错误/慢 SQL、Embedder 请求、工具 INPUT 均不含 token / token 片段 / 密码 / API Key / 正文参数；LLM 错误值（`StatusError.Error()` / doubao / embedding）不含响应正文；正文清单路径（reminder / mini_react / topic_namer / record_loop）不含用户/模型正文。
4. 请求日志：`/s/<token>`、`/s/messages/<token>` 路径打码；`POST /api/admin/users` body 标记 `<redacted:auth>` 且不出现密码；`/api/share/*` 既有打码不退化；其它非认证文本请求体按既有策略保留 `body`。
5. 格式断言：console 输出无 ANSI 转义；`[模块]` 前缀保留；error 字段与栈正常；HTTP/SSE 与工具日志原有摘要不退化。
6. 既有测试迁移后全部通过；`go.mod` 中 `go.uber.org/zap` 为直接依赖。
7. 生产显示（不在本次自动验收）：部署后由人工看一次 `make logs` / journald 与既有 grep 命令；`server/nginx-helper.conf.example` 规则需手工同步到线上 nginx 并 reload；如仓库外存在解析旧格式的采集脚本，另行适配（本次不处理）。

## 风险与回滚

- **格式变化**：时间格式、列顺序、tab 分隔、level 列、字段 JSON 会与旧日志不同；`make logs` / journald 仍可读，但外部采集/告警脚本若依赖旧格式需上线后确认。可配置 `CapitalLevelEncoder` 无色规避 ANSI 污染。
- **迁移面大**：988 处 / 160 文件 + 25 处 `log.Default()` + 30 测试文件；按模块分批 + 全量 `make ci` 控制。级别分类是人工判断，可能出现个别日志级别与原来语气不一致，不改变业务语义。
- **测试全局 logger**：`logtest.Capture` 替换进程全局（原子指针 + 锁保护 `logtest.Buffer`）；当前无并行测试，helper 强制 `t.Cleanup` 恢复；未来并行测试需用注入式 `New`；异步日志不保证进入已恢复的 buffer。
- **GORM 日志适配**：自实现 `logger.Interface` 只保留错误与慢查询/Info（默认 Warn）；`ErrRecordNotFound` 不再打印属于有意降噪；driver error 文本可能自带绑定值（唯一键冲突等），属已记录边界。
- **请求体记录范围**：本次保留 `RequestLogger` 对其他非认证文本端点的既有 `body` 记录（含文档导入、智能体/提示词/记忆等），不扩大脱敏面；仅新增 `/api/admin/users` 凭据脱敏与 `/s/...` 路径打码。需要进一步收紧时另开专题把相关路径加入 `lengthOnlyBodyPaths`。
- **nginx 手工步骤**：`server/nginx-helper.conf` 未入库；即使更新模板，不手工安装并 reload 线上 nginx，helper 访问日志仍可能记录 `/s/<token>`。用户已确认：实现完成后由 agent 给出同步/校验/reload 命令，用户自行在线上执行；agent 不操作线上。
- **历史泄漏**：已落盘日志（Go / nginx access log）中的分享 token 不自动清理；修代码只堵新日志。用户确认旧日志不处理；已知悉旧 `/api/admin/users` 请求体可能含初始密码、旧 `init_db` 日志可能含 API Key 前 8 位，是否轮换由用户自行决定。新日志保证不再写入账号密码 / API Key / token。
- **回滚**：无 schema/配置/接口变更；回滚本次提交即可恢复标准库日志。新增 `LOG_LEVEL` 环境变量对旧版本是多余环境变量，无影响。

## 待拍决定

- 无。选型（zap）、全量迁移、Console 格式与保留 `[模块]` 前缀已由用户确认；reviewer 意见收敛后进入实现。

## 评审回填（首轮）

首轮 reviewer：**BLOCK**（P1 ×2、P2 ×7、P3 ×2），已按下列方式收敛（见第二轮结果）：

| 级别 | 评审点 | 处理 |
|---|---|---|
| P1 | `init` 之前 `L()/S()` 会 nil panic；L/S 同源 | §1 改为包级默认 logger + 原子 bundle，`Replace` 同时替换 L/S；补未初始化单测 |
| P1 | `/s/<token>` 路径 token 仍进 Go / nginx 日志 | §3 补 `sanitizeLogRequest` 路径打码、nginx 模板 map 规则与回归；风险写明 nginx 需手工安装 |
| P2 | 禁凭据/正文规则与 API Key 前缀、LLM 正文日志冲突 | §3 列明清理 `init_db` / `embedding` / `deepseek` / `ark` / `doubao` 及其它 `raw=/text=` 片段，只记长度/计数 |
| P2 | GORM logger `LogMode` 与框架日志转发未定义 | §2 明确 `LogMode` 返回副本、`Silent` 全静默、`Info/Warn/Error` 按级别转发、补单测 |
| P2 | 漏 `log.Default()` / 函数值 / `worker_catalog_test.go` / 30 个测试文件 | §4 映射规则补齐；测试数改为 30 |
| P2 | `POST /api/admin/users` 请求体含密码未脱敏 | §3 加入 `redactedBodyPaths` + 断言 |
| P2 | 工具 wrapper INPUT 打印完整 args | §4 改为只记顶层字段名 + 长度，补断言 |
| P2 | `logtest.Capture` 全局替换 + bytes.Buffer 并发风险 | §5 改为原子 bundle + 锁保护 buffer；异步不依赖 cleanup 后捕获；补 race 验证 |
| P3 | Error 级全量 stacktrace 体积 | 暂保留 `AddStacktrace(ErrorLevel)`：级别规则保证 Error 只用于意外失败，预期失败已降 Info/Warn；上线后抽样日志体积再决定是否降 Fatal |
| P3 | GORM `zap.Error(err)` 可能自带绑定值 | §2 风险边界已显式记录；本次不额外改写 driver error 文本 |

## 评审回填（第二轮）

第二轮 reviewer：**MINOR（不阻塞进入实现，剩 P2/P3）**；已继续收敛：

| 级别 | 评审点 | 处理 |
|---|---|---|
| P2 | 错误值携带响应正文：`StatusError.Error()` 拼 `Body`，`doubao.go:108` / `embedding.go:74` 返回错误带正文 | §3 明确 `StatusError.Body` 仅保留给 overflow 判定、`Error()` 只返回状态码；doubao/embedding 返回错误改为状态 + `body_len`；补错误链不含正文断言；`deepseek`/`ark` 非 200 走 `StatusError` 已收口 |
| P2 | `Capture` 返回裸 `*bytes.Buffer` 与并发安全声明矛盾 | §5 改为 `logtest.Buffer`（`Write/String/Reset/Len` 共用一把锁），`Capture` 返回 `*Buffer`；补异步写 + 并发读的 race 测试 |
| P2 | 「正文只记长度」与 `RequestLogger` 对非认证文本端点记 `body` 矛盾 | §1/§4/风险明确例外：`RequestLogger` 保留既有 body 策略，仅补 `/api/admin/users` 与 `/s/...`；全局正文规则约束本次新增/迁移日志，不扩大旧 body 脱敏范围 |
| P2 | 正文清理清单不完整（record_loop / record_loop_persist / topic_namer / reminder / mini_react 等） | §3 扩充为具体文件清单与字段替换规则；静态守卫扫描禁止已知正文变量/格式入日志，并给清单路径加 sentinel 断言 |
| P3 | `LoggingWrapper` 对大 args 做 `json.Unmarshal` 复制载荷 | §4 限定仅 `len(args) <= 4096` 时解析顶层字段名；超限不解析/不复制，只记 `args_bytes` + `args_parse_skipped=true`，补大 payload 测试 |

## 实现记录（2026-12-25）

- 依赖：`go.uber.org/zap v1.27.0`（`go.mod` 直接依赖，`go mod tidy` 已收口）。
- 新增：
  - `server/internal/logging/{logging.go,gorm.go,logging_test.go,gorm_test.go,log_guard_test.go}`：`L()/S()` 默认 logger + 原子 `Replace`、`Init()` 校验 `LOG_LEVEL`、无色 ConsoleEncoder（ISO8601 + ShortCaller + AddStacktrace(Error)）、`GormLogger(logger, slowThreshold)`（`ParamsFilter` 只留 `?`，跳过 `ErrRecordNotFound`，`LogMode` 返回副本）、静态守卫测试（AST 扫 `internal`+`cmd` 全 `.go` 禁 `"log"` import/`log.*`，并禁凭据/正文模式与敏感字段直传）。
  - `server/internal/logging/logtest/{logtest.go,logtest_test.go}`：并发安全 `Buffer`、`Capture(t)`、`New(t,...)`、`NewWithBuffer`。
- 迁移与修复：
  - `internal`/`cmd` 全部 `.go`（含测试）已移除标准库 `log` import 与 `log.*` 调用；`cmd/xhan-helper`、`cmd/profile-rebuild`、`cmd/entity-gc` 入口调用 `logging.Init()`。
  - 分享 token：`controller/document_share.go`、`service/document_share_repo.go` 失败日志不再带 token；`middleware/logging.go` 对 `/s/<token>`、`/s/messages/<token>` 路径打码并清 query，`/api/admin/users` 请求体脱敏（handler 仍读到完整 body）；`middleware/auth.go` 环境不匹配日志去 token 片段并删 `truncateToken`。
  - 凭据/正文：`app/init_db.go`、`llm/{embedding,retry,doubao,deepseek,ark}.go`、`agent/{orchestrator_verify,profile_worker,profile_consolidate,event_assembler,record_loop,record_loop_persist,record_loop_tools,topic_namer,mini_react,msg_extra,worker_writes}.go`、`tool/{reminder,unified_search_semantic,unified_search_sources,unified_search_fetch}.go`、`imagegen/ark.go`、`voice/{tts,asr}.go` 等日志/错误值改为长度/计数/状态；`ParseFlashJSON` 错误不再携带正文 excerpt；`StatusError.Error()` 只返回 `status <code>`（`Body` 保留给 overflow 判定）。
  - `tool.LoggingWrapper` INPUT 只记顶层字段名列表 + `args_bytes`/`args_chars`，>4096 字节仅记 `args_bytes` + `args_parse_skipped=true`；OUTPUT 摘要字段保留。
  - `RequestLogger` / `NewLoggingWrapper` / `GormLogger` 接线改为 `*zap.Logger`；`appinit/router.go`、`service/db.go` 等调用方同步。
  - 批量迁移级别/字段人工复核：DB/IO/LLM 意外失败 → `Error`；降级/跳过/重试/客户端输入拒绝/可达上限 → `Warn`；预期 404/Not Found 与正常生命周期 → `Info`；错误对象统一 `zap.Error(err)`。
  - `server/nginx-helper.conf.example` map `$uri` 补 `/s/messages/<any>`、`/s/<any>` 打码规则；主工作区未入库副本 `server/nginx-helper.conf` 已同步（线上安装/reload 由用户执行）。
- 测试：
  - 新增回归：分享 token（controller 过期/不存在/DB 错 + service `IncrementVisitCount`）、请求日志（`/s/<token>`、`/s/messages/<token>`、`/api/admin/users`）、auth 环境不匹配、Embedder/Doubao/StatusError 凭据与正文、`LoggingWrapper` INPUT/大 payload、正文 sentinel（reminder / mini_react / topic_namer / record_loop / profile_worker / event_assembler / orchestrator_verify / unified_search）。
  - 30 个测试文件迁移到 `logtest.Capture`/`logtest.New`/`NewWithBuffer`；原 `log.SetOutput(&buf)` 捕获语义保留。
- 本地验证（2026-12-25）：
  - `make ci` 全绿；总覆盖率 **87.34%**（≥80%，阈值 `COVER_MIN`）；`internal/logging` **96.4%**、`internal/logging/logtest` **100%**。
  - `go test -race ./internal/logging/...` 通过。
  - `make ci-frontend` 通过（本 worktree 无 `front-end/node_modules`，临时软链主工作区 `node_modules` 后跑通，测试后已移除软链；无前端源码改动）。
  - `swift test` 通过（0 failures）；`uitest` `pytest --collect-only` 收集 323 条通过。
  - 未跑 UI 套件（本 worktree 仅后端改动，UI 用例留待 release `--regress` 集中运行）。
- 实现评审修复（2026-12-25，`975c7c82` + 第 2 轮 P3 收尾）：
  - P1 `profile_consolidate.go`：`factInputsFromValues` 超长截断日志去正文/`truncateRunes(v,60)`，只留字段名与长度（`TestFactInputsFromValuesLogsNoContent`）。
  - P2 `concept_embedder.go`：全部日志与空向量错误值改为 `concept_type`/`value_chars`/`concept_id`（`TestConceptEmbedLogsNoValue` + `TestEnsureTopicEmbeddedLogsNoValue`）；`llm/files.go` 上传失败错误只留状态码+`body_len`（`TestFilesClient` 断言更新）；`voice/asr.go` 握手失败错误只留状态码+`body_len`（`TestDialASRFailureOmitsBody`）；`tool/web_http.go` 非 200 日志改 Warn 且只记 path/status/body_len（`TestWebCoverage_Non200LogsNoBody`）。
  - P3：`compaction_resource.go` 正常未裁剪改 Info；`backup.go` 剪枝失败改 Warn；`llm_cost_repo.go` 文案去 `(e.g. )`；`voice/asr.go` 帧解析失败错误改为仅带首 4 字节帧头（`head4`，`TestASRDecodeFailureErrorOmitsFrameBody`）；`log_guard_test.go` 增补 `truncate:`、`[concept]` 禁止模式。

## AGENTS.md 影响（release 收口用，功能分支不直接改 AGENTS.md）

- 目录树：新增 `server/internal/logging/`（含 `logtest/` 测试辅助子包）。
- 技术栈 / 依赖：后端日志使用 `uber-go/zap v1.27.0`；新增环境变量 `LOG_LEVEL`（`debug|info|warn|error`，默认 `info`，大小写不敏感；非法值启动即失败）。
- 错误处理约定：`log.Printf` 说明替换为 `logging.L().Error/Warn/Info`（错误参数用 `zap.Error(err)`）或 `logging.S().Infof/Warnf/Errorf`；测试捕获走 `logging/logtest`（`Capture`/`New`/`NewWithBuffer`）；`internal`/`cmd` 全部 `.go`（含测试）禁止 import 标准库 `log`（静态守卫 `internal/logging/log_guard_test.go`）。
- 行为契约：`RequestLogger` 对 `/s/<token>`、`/s/messages/<token>` 路径打码、query 清空，`/api/admin/users` 请求体记为 `<redacted:auth>`；公开分享 token 不再进错误日志；`tool.LoggingWrapper` INPUT 只记字段名与长度（>4096 字节不解析）；GORM 日志走 `logging.GormLogger` 且 SQL 只保留 `?` 占位符；`LOG_LEVEL` 控制全局级别；`server/nginx-helper.conf.example` 补 `/s/...` 打码规则（线上 `nginx-helper.conf` 需手工安装/reload）。
- 日志格式：Console 无色 encoder（`时间\t级别\tcaller\t[模块] message\t{fields}`），Error 及以上带栈；依赖旧纯文本格式的仓库外采集/脚本需另行适配。
