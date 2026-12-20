# Go 覆盖率 80%（2026-12-04）

估算（开工）：6 面 / 3 缝（2 需先建探针）/ 2 次往返（升阈值后 CI 验证）/ 0 个待拍决定 · ~19–26h
估算（定稿）：本轮 2 面 / 2 缝（SQLite 夹具、闸门自检）/ 1 次往返 / 0 个待拍决定 · ~4–5h（R0 1h + R1 3–4h）

## 目标

把 `./internal/...` 的 Go 语句覆盖率补到 **80%+**，并让 `make cover` / CI 硬卡阈值，
防止后续改动把覆盖率吃回去。

## 口径

- 统计 `server/internal/...`；`server/cmd/**` 为一次性维护工具，本就不在口径内。
- **排除 `internal/eval`**：离线检索评测工具（独立 `eval.db`、admin 路由 + `cmd/eval-label` /
  `cmd/eval-export`），不在用户聊天链路，久未使用。2026-12-04 拍定不补测试。
  - 排除仅指不计入覆盖率和分母；`go build ./...` / `go vet ./...` 仍覆盖它。
  - 以后重启评测：先补测试，再纳入口径，避免「排除后永远不测」。
- `internal/monitor` **保留**：AdminOnly 中间件 + 运行时快照（health / hooks）是产品逻辑；
  LLM 客户端的成本 / 活动装饰器在 `llmcost` / `activity`。
- 覆盖率数字由 `server/scripts/cover-report.py` 统一计算，make / CI 只用这一份口径。

## 基线（2026-12-04 实测）

- 原始 `make cover`：56.2%（含 eval 929 条、0 覆盖）。
- 排除 eval：**13,257 / 22,642 = 58.55%**；80% 需 18,114，缺口 4,857。
- 缺口 73% 集中在 controller（2,901）、agent（1,448）、service（1,394）、tool（1,063）。

## R0 · 闸门

- `server/scripts/cover-report.py`：读 profile → 只统计 `internal/` → 排除 `internal/eval/`
  → 打印总数 + 未覆盖最多的 8 个包 → 低于 `COVER_MIN` 退出 1；`--selftest` 用合成 profile
  验证过滤与阈值。
- `server/Makefile`：
  - `COVER_MIN ?= 57`（初始值；阈值只放这一处）。R1 完成后已升到 **61**。
  - `cover` = `TZ=UTC go test ./... -count=1 -coverprofile=data/coverage.out` +
    `cover-report.py`；不再单独跑两遍。
  - `ci` = `go build ./...` + `go vet ./...` + `make cover`。
- `.github/workflows/ci.yml` backend 改为一条 `make ci`，与本地 pre-push 完全一致。
- **ratchet 规则**：初始 57（基线下方约 1.5 点，容纳删代码/重构的正常波动）；每轮升到
  「实测 −1」，只升不降，最终 80。超过 1.5 点的下降必须先解释，再按新基线调阈值。

## 爬坡路线

| 轮 | 补哪 | 本轮后总覆盖 | COVER_MIN | 估时 |
|---|---|---:|---:|---:|
| R0 | 闸门 + 分项报告 | 58.6% | 57 | 1h |
| R1 | service 59.9→85%（实测 86.1%） | 62.6% | 61 | 3–4h |
| R2 | controller 27.4→60%（实测 60.8%） | 68.46% | 67 | 4–6h |
| R3 | agent 68→85% + retrieval 55.2→80% | ~72.2% | 71 | 3–4h |
| R4 | tool 70.3→90% | ~75.3% | 74 | 3–4h |
| R5 | llm 21.6→75% + config 64.4→85% + monitor 0→75% | ~78.6% | 78 | 3–4h |
| R6 | 扫尾：appinit / replay / backup / voice / util / model / idgen / entitygc | **80.0%** | 80 | 2–3h |

某轮没达到目标就按实际值 −1 升阈值，不硬凑数字。每轮固定动作：补测试 → `make cover`
看分项 → 升阈值 → `make ci` 绿 → 提交/推分支确认 CI。

## R1 · service（本轮）

- 现状 2,078 / 3,472 = 59.85%，需再覆盖约 875 条到 85%。
- 已有 25 个 `*_repo_test.go`，套路：真实 SQLite 临时库 + `AutoMigrate` + repo 构造器。
- 优先补 0 覆盖的小 repo（note / entity-purger / message-share / delayed-task / user-prompt /
  llm-call-io / embedding-chunk / tool / conversation-plan / concept-embedding 等），
  再补大 repo 的分页、过滤、更新影响行数为 0、软删/恢复、批量空集合等真实分支。
  （2026-12-20：`message-share` repo 已随消息分享下线删除，该条不再适用。）
- 不写「调用一下不报错」的空测试；断言钉住返回值、落库结果与错误分支。
- 实际落地（2026-12-04）：service **86.1%**，总覆盖 **62.6%**（两次实测
  14,165–14,168 / 22,642），`COVER_MIN=61`。顺带发现 SQLite 聚合时间列扫描缺陷，
  见 `docs/bugs/083`（未修）。
- 实际落地（2026-12-04，R2）：controller **60.8%**，总覆盖 **68.46%**（15,501 / 22,642），
  `COVER_MIN=67`。
- 实际落地（2026-12-05，R3）：agent **85.1%**、retrieval **88.2%**，总覆盖 **72.79%**
  （16,709 / 22,954），`COVER_MIN=71`。
- 实际落地（2026-12-05，R4）：tool **85.4%**（未达到 90%，主要剩 event/web/html 的
  错误分支与退役笔记写路径），总覆盖 **75.18%**（17,257 / 22,954），`COVER_MIN=74`。
- 实际落地（2026-12-05，R5）：llm **90.0%**、monitor **92.6%**、config **97.2%**，
  总覆盖 **79.44%**（18,235 / 22,954），`COVER_MIN=78`。
- 实际落地（2026-12-05，R6）：补 replay **35.7%**、entitygc **82.3%**、util 集群/SafeGo、
  idgen、model getters、appinit debug_json 逻辑；总覆盖 **80.16%**（18,401 / 22,954），
  `COVER_MIN=80`。appinit 的 InitTools/InitAgents 为纯接线，按 AGENTS 豁免，未强补。

## 验收

- R0：`COVER_MIN=99 make cover` 退出码非 0；默认 `make cover` 绿（当时基线打印 58.55%）。
- R1：service ≥85%（实测 86.1%），总覆盖 ≥61%（实测 62.6%），`COVER_MIN=61` 下
  `make cover` / `make ci` 绿。
- CI backend 只跑 `make ci` 且绿。

## 风险

- 覆盖率高 ≠ 测试有用：只补主链路、边界和错误分支，评审看断言不看百分比。
- controller / llm 夹具重（R2/R5），估时已留缓冲。
- R6 的 appinit / replay 边际收益低：只补到总盘 80，不追每包 80。

## 后续变更

- 2026-12-05：`internal/eval` 整体删除，`cover-report.py` 不再需要 `EXCLUDE = ("internal/eval/",)`，已移除该排除逻辑与相关注释；覆盖率口径恢复为「所有 `internal/`」。
