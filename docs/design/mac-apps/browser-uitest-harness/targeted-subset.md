# UI 测试设备队列：targeted 子集与入口收口

估算（开工）：10 面 / 2 缝（1 条需先建探针）/ 0 次真机往返 / 0 个待拍决定 · ~1–2h
估算（定稿）：10 面 / 2 缝（1 条需先建探针）/ 0 次真机往返 / 0 个待拍决定 · ~1.5h

## 背景与目标

多 worktree 并行开发时，每个 worktree 开发完成后只需要先验证自己新增的用例；
合并到 release 分支后再做完整 `--regress` 总体回归。即使只有一个 worktree，
先跑新增用例也能把日常反馈从 6–25 分钟压到构建 + 几条用例的时间。

同时把 agent 的 UI 测试入口统一到 `uitestd` 队列：

- agent 文档只展示队列命令，不再列旧的直跑命令和回滚方式；
- 直接绕过队列时由脚本守卫拦住并打印可复制的
  `client/xHelper/scripts/uitest/uitestd submit` 命令；
- 不自动把旧入口转发到队列（沿用 B12 已拍“拒绝并提示”的决策）。

## 1. targeted 模式（`--new` / `--only`）

```bash
UITESTD=client/xHelper/scripts/uitest/uitestd
# worktree 开发完成：只跑本 worktree 相对 main 新增的用例
$UITESTD submit --worktree . --new --wait --json

# 显式指定一两条
$UITESTD submit --worktree . --only tests/xhan_helper/test_bills.py::test_bills_search_filters_and_clears \
  --only tests/xhan_helper/test_bills.py::test_bills_pagination_loads_more --wait --json
```

- `--new` 可选 `--base <ref>`，默认 `main`；与 `--safe/--fast/--ship/--intrusive/--deep/--regress/--auto`
  互斥；`--new` 与 `--only` 互斥；`--base` 只能配合 `--new`；targeted 只支持 `--slots 1`。
- `--only` 只接受 `tests/xhan_helper/` 下的 pytest nodeid（`文件::用例`，可带参数），可重复；
  提交时校验格式，执行时校验都在当前收集集合内。
- 队列 job mode 记为 `targeted`；request 里记录 `select={"kind":"new","base":...}` 或
  `{"kind":"only","nodeids":[...]}`。
- daemon 把选择透传为 `run_parallel.sh --targeted --new --base <ref>` 或
  `--targeted --only <nodeid> ...`；队列子进程仍带 `XHAN_UITEST_QUEUE_JOB`，不抢 gate。
- 查询、取消、日志、报告、清理与普通 job 相同；`status` 显示 `mode=targeted`。

### `--new` 的判定规则

- 在**任务执行时**由 job 所在 worktree 的代码解析（保持 B12 执行时快照语义）。
- 取 `git merge-base HEAD <base>` 的提交中
  `client/xHelper/scripts/uitest/targets/xhan_helper/baseline/suite.json` 作为基线。
- 用当前 worktree 的 `pytest --collect-only` 收集当前全部 nodeid，减去基线里的 nodeid。
- 新函数/新参数化展开/未提交或未跟踪的新测试文件都能被选中；即使 worktree 里已经运行
  `inventory update` 更新了 `suite.json`，仍相对基线提交挑选，不会漏。
- 只选新增 nodeid；修改已有测试函数不自动选中（用 `--only` 指定）。
- 空集或 git ref / 基线文件错误在构建前失败（rc=3），不浪费构建。

### 资源与调度

- `resource_guard.DEFAULT_TIMEOUTS["targeted"] = 1800`，
  `DEFAULT_MODE_TEMPLATES["targeted"] = {"slots": 1, "fixed_mem_mb": 900, "slot_mem_mb": 650}`。
- 默认 1 个 App slot；仍走 ResourceGuard 准入/抢占、构建缓存、失败重试、清理钩子和报告。
- `targeted` 是独立 mode：**不写 `--fast` 成功标记**，不影响 `run_nightly.sh --auto` 的选档。
- 队列去重在 worktree + mode 之外，对 targeted 额外比较 `request_json`；重复提交同一选择去重，
  不同 `--only` 不会互相吞掉。
- coordinator targeted 计划：
  - 跳过 catalog/整档 suite 覆盖与布局预检（本来就在等 `suite.json` 更新前先跑），但校验目标
    nodeid 可收集；worker 环境带 `XHAN_UITEST_TARGETED=1`，让 `run_uitest.sh` 子进程同样跳过
    catalog/inventory 整档预检（否则新测试还没同步 CASES.md/suite.json 时会卡在构建前）；
  - 已选 UI 用例合成一个 UI shard（job id `targeted-0`，`regress=True` 走自起后端/真实旅程环境）；
    API 文件用例进 API worker，meta 用例并入 API worker；
  - 报告标题标 `targeted 子集`；`plan.json` 的 `nodeids` 为实际选中条数、`select` 记录
    `{"kind":"new","base":...,"merge_base":...}` 或 `{"kind":"only","nodeids":[...]}`；
    不改全量报告结构；
  - 侵入用例沿用既有 idle 守卫（用户在场时按规则跳过）。
- `--only` 里的 meta/API 目标若只跑无 App 用例，仍走同一构建/报告链路（v1 不额外裁剪构建）。

## 2. 入口收口

### 文档

- `AGENTS.md` 的 UI 验收段先定义 `UITESTD=client/xHelper/scripts/uitest/uitestd`，只列 `$UITESTD submit`
  队列命令和“不要绕过队列直接跑旧入口”，
  不展开旧命令、直跑回退或手动回滚细节。
- `CASES.md` 由 `drivers/catalog.py` 的 `PREAMBLE` 生成，只展示队列命令（含 `--new`/`--only`）。
- README 顶部“怎么跑”改为队列入口；维护细节仍留在设计文档与脚本注释中。

### 守卫 `queue_guard.sh`

- 共用函数 `uitestd_guard_or_exit "$ROOT" "$MODE_HINT" "$LABEL"`：
  若 `XHAN_UITEST_QUEUE_JOB` 非空放行；否则 `client/xHelper/scripts/uitest/uitestd probe` 返回活跃（rc=0）时退出 2 并提示
  `client/xHelper/scripts/uitest/uitestd submit --worktree <ROOT> <MODE_HINT>`；
  只有明确的 `inactive`（rc=1）放行，probe 其他异常（含锁被持有但队列库不可读返回 unknown rc=2）
  写 warning 并按活跃拦截（fail-closed）。
- `run_parallel.sh`：`--plan-only` 不拦，其余走共用守卫；被拦时独立解析并保留
  `--new/--base/--only`（含 `--base=REF`/`--only=NODEID` 与任意参数顺序）带入
  `client/xHelper/scripts/uitest/uitestd submit` 提示，不退化成 `--safe`。
- `run_uitest.sh`：`--ship` / `--regress` 以及默认安全档走守卫；`--doctor` 提前退出、
  `--build-only`（含 `--ship/--regress --build-only`）不抢 gate、始终保持直跑，
  `--dev-server` 仅在带 pytest 过滤参数（单条调试）时豁免；
  `XHAN_UITEST_QUEUE_JOB` 内部调用放行。
- `--base` 校验（拒 `-` 开头与非法字符）下沉到 `inventory.validate_base_ref`，submit 与
  coordinator/inventory 共用，避免直接调 coordinator 时把 ref 当 git 选项。
- 不自动转发：守卫只拒绝并提示。

## 3. 验证

- `test_uitestd.py`：submit 参数校验、targeted daemon argv/1 slot/资源、守卫拦截与放行。
- `test_queue_store.py`：targeted 去重包含请求选择。
- `test_resource_guard.py`：targeted 模式模板与默认资源。
- `test_coordinator.py`：targeted 计划拆分、`--new` 基线选择、`--only` 校验、参数互斥。
- 更新 `catalog --write`、`inventory update`、`suite.json`/`CASES.md` 与文档计数；
  `check-agents-md.py`、`bash -n`、`git diff --check`、gitleaks。

2026-12-15 实现结果：相关单测 **83 passed, 1 skipped**；清单预检 323 条通过；
真实工作区 `coordinator --targeted --new --base main --plan-only` 正确挑出本次新增的 5 条测试；
真实运行中的 daemon 下 `run_parallel.sh --fast` / `run_uitest.sh --ship|--regress|默认`
均退出 2 并给出 `client/xHelper/scripts/uitest/uitestd submit` 命令，`--doctor` 放行。
复审收口：文档改用完整 `uitestd` 路径、`--base` 校验下沉 `inventory.validate_base_ref`、
targeted 拒绝 `--slots != 1` 且 `plan.json` 记录实际选中数与 `select`、
`--build-only`（含 ship/regress）不抢 gate 锁、带过滤 `--dev-server` 豁免与其余守卫 fail-closed
（含 probe 在锁被持有但队列库不可读时返回 unknown rc=2）、`--base=REF`/`--only=NODEID`
提示解析均补了测试。真机 UI 未在本次改动重跑（仅纯逻辑/CLI/守卫/解析改动，无测试执行语义改动）。

## AGENTS.md 影响

- UI 测试入口改为 `client/xHelper/scripts/uitest/uitestd submit --new/--only/--fast/--ship/--regress`，不列旧直跑命令；
- 记录 targeted 子集是独立队列模式、不写 fast 标记；
- 其余 queue state/TCC/env 事实保持更新。
