# QA 补强（2026-12-04）

估算（开工）：6 面 / 3 缝（1 需探针）/ 1 次往返（push 看 CI）/ 4 个待拍决定 · ~4–6h
估算（定稿）：5 面 / 2 缝（仅剩 Ubuntu 差异待 CI 验证）/ 1 次往返 / 0 个待拍决定 · ~3–5h

## 目标

把「已有但不可靠」的 QA 资产补成能真正拦回归的门：

1. GitHub Actions 从上线起全红（backend `go test` 在 UTC 下挂），先修绿；
2. 让本地 pre-push 与 CI 同环境（TZ=UTC），避免再出现「本地绿、远端红」；
3. 量一次覆盖率并让 CI 每次打印，不再靠感觉补测试；
4. 给后台流水线补一条确定性的链式集成测试（摘要 → 事件），补上 UI 门
   （`XHAN_DISABLE_BACKGROUND_TASKS=1`）与单测之间的空白；
5. `swift test` 进 pre-push，纯逻辑改动不再能绕过本地门。

## 不做什么

- 不做 appinit 装配层的接线测试（需要先把 session-end 组装抽成可注入函数，+2h，本轮不做）。
- 不做像素/截图基线、LLM 文本快照、性能测试。
- 不做 Web 前端 e2e、admin/分享/语音/MCP。
- 不设覆盖率硬阈值（先有数，阈值留到下一轮）。
- 不改产品行为（唯一例外：S0 的时区修复，见 `docs/bugs/082`）。

## 步骤

### S0 · 修 CI（时区）

- `internal/tool/search_helpers.go::parseTimeString` 返回 `t.In(time.Local)`，与写入侧
  `time.Now()` 对齐；影响 message_search / note / get_summary 三处共用解析器。
- `make ci` 的 test 加 `TZ=UTC`，pre-push 与 CI 对齐。
- `TestParseTimeString` 增加 `Location()==time.Local` 断言；bug 记录见 `docs/bugs/082`。
- 验收：`TZ=UTC go test ./...` 绿；推 `feat/uitest-probe` 后 GitHub CI backend job 绿。

### S1 · 覆盖率

- `server/Makefile` 增加 `cover`：只统计 `./internal/...`（cmd 一次性工具不计入产品覆盖），
  输出 `data/coverage.out`（已 gitignore），打印 total。
- 本机 `go` 是 Homebrew 1.25.5、项目要求 1.26；`-cover` 的 `covdata` 子进程会混用工具链，
  target 里前置 `PATH="$(go env GOROOT)/bin:$PATH"` 规避（已验证 rc=0）。
- CI backend job 的 `go test` 加 `-coverprofile` 并打印 total；只打印、不卡阈值。
- 基线（2026-12-04，internal，13,184/23,522 statements）：**56.0%**。
  重点：agent 67.1 / tool 70.3 / service 59.9 / retrieval 55.2 / controller 27.4 /
  llm 21.6 / appinit 15.9。controller 低是契约测试在 HTTP 层、不计入 Go 覆盖率；
  llm 是薄 adapter；appinit 是接线层，本轮不补。

### S2 · 后台链式集成测试

- 新文件 `server/internal/agent/post_chat_chain_test.go`，无 build tag，进
  `go test ./...` / `make ci` / CI。
- 用真实 `SummaryWorker` + `EventWorker` + 真实 repos + SQLite，LLM 用 `syncMockLLM`，
  embedder/chunkBuilder/vectorStore 用固定桩；记忆用「inline 已写入」种子
  （模拟主循环 `record_memory` 先写了，`memory_auto_extract` 全环境关闭）。
- `PostChatWorkerGroup.Process` 一次跑完，断言：摘要 1 行、事件 1 行、2 条记忆挂到事件、
  LLM 恰好被调 2 次（摘要 + 拼装）。
- 两个已踩的坑：SQLite `:memory:` 必须 `SetMaxOpenConns(1)`（否则第二个连接看不到表）；
  convID 必须 ≥8 字符（`post_chat_group.go` 直接 `convID[:8]`）。
- 边界：测试在 agent 层自己装配 worker，覆盖「worker 之间的契约」，不覆盖
  `appinit.InitAgents` 的装配漂移（见「不做什么」）。

### S3 · swift 进 pre-push

- `.githooks/pre-push` 增加 `(cd "$ROOT/client/xHelper" && swift test)`；用
  `make -C server hooks` 重新安装到 git hooks 目录（安装的是拷贝，不重装不生效）。
- 不加 GitHub macOS job：仓库公开、分钟免费，但 runner 的 Xcode/SDK 低于本机
  (macOS 26)，`swift test` 有 SDK 风险；本地 20s 足够。
- 验收：改 `client/xHelper` 纯逻辑后推送，swift 挂则推不出去。

## 决策（2026-12-04 用户拍定）

- D1：`parseTimeString` 统一 `time.Local` + `make ci` 加 `TZ=UTC`（不掩盖 bug）。
- D2：链式测试只做 summary + event，memory 用 inline 种子（不测 auto-extract）。
- D3：swift 只进 pre-push，不加 GitHub macOS job。
- D4：覆盖率只打印不设阈值。

## 验证

- `make ci`（TZ=UTC）
- `make cover`（输出 total）
- `go test ./internal/agent -run TestPostChatChain -count=1`
- `swift test`
- 推 `feat/uitest-probe` 后 GitHub Actions backend + frontend 均绿。

## 后续变更

- 2026-12-04：首版。S0–S3 一次落地；appinit 装配测试与覆盖率阈值列为后续可选。
- 2026-12-04：D4「覆盖率只打印不设阈值」被 `docs/design/coverage-80/` 取代——
  `make ci` 现含 `make cover`（ratchet 阈值，当前 `COVER_MIN=61`）。影响
  `server/Makefile`、`server/scripts/cover-report.py`、`.github/workflows/ci.yml`、`AGENTS.md`。
