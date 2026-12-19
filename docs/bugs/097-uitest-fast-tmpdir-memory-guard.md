# bug 097：`--fast` 在队列里因共享 TMPDIR 级联报错、8GB 构建被 swapout 误抢占

## 问题表现（2026-12-19 `job-20261219-105938-ddbf`，mode=fast，8GB M1）

- 最终 `failed rc=1`：前两次 attempt 都在构建基准 app 阶段被 `uitestd` 以
  `系统内存压力（mem_free=31.0%）` 抢占；第 3 次才跑完，但门仍红。
- `safe-0` 首跑 4 failed + 35 error，重跑后仍有 1 failed + 36 error；`safe-1` 首跑 1 failed +
  2 error。大量 `FileNotFoundError: .../.opencode/uitest/tmp/pytest-of-hanxiao/pytest-*`。
- `test_run_parallel_guard_blocks_direct_and_allows_plan_only` 失败：假 python 调用日志停在
  `workspace enforce`，没出现 `locks.py run instance:uitest-probe`。
- 抢占后残留 PPID=1 的 `swift-frontend` 孤儿编译进程，继续占用内存。
- 既有非本次框架问题（已由 bug 098 修复）：`agent_browser_select` 在 CEF 下超时；`test_deep_02_settings_window`
  前台断言被外部应用切前台干扰；`test_journey_02` 文档卡等待 30s 偶发。

## 根因

1. **共享分支 TMPDIR 被测试整体删除**：队列 worker 的 `TMPDIR` 指向
   `ROOT/.opencode/uitest/tmp`，pytest 的 `tmp_path` 在其下；`test_targeted_main_manifest_and_env`
   进程内调用真实 `coordinator.main()` 且没有隔离 `coordinator.ROOT`，`main` 的
   `_target_workspace().reset_tmp_dir(ROOT)` 删掉整个分支 tmp（含本测试 `out` 与其它分片的
   `pytest-of-*`），导致自身断言失败 + 后续所有用 `tmp_path` 的测试 setup 报错。
2. **测试继承了外层实例锁/队列标记**：队列 worker 由 `run_uitest.sh` 通过
   `locks.py run instance:<slug> -- env XHAN_INSTANCE_LOCKED=1 "$SELF"` 重启，pytest 继承
   `XHAN_INSTANCE_LOCKED=1`（以及 `XHAN_UITEST_GATE_LOCKED/TARGETED/SHARDED/SYSTEM_TMPDIR`）。
   `test_uitestd._env` 只清 `XHAN_UITEST_QUEUE_*`，导致子 `run_uitest.sh` 跳过 instance 锁直接走到
   `workspace enforce`，被假 python 的 42 拦住，永远到不了 `locks.py` 断言点。
3. **资源守卫构建期误抢占**：默认 `swapout_critical=300`（`vm_stat Swapouts` pages/s）单次采样即 red。
   8GB 机器上 Swift 编译本身 swapout 峰值可达 4415/s（attempt 1）/ 866/s（attempt 2），两次都被判
   red 抢占；`pressure_reason` 只拼 `mem_free`，看不出真实触发是 swapout；`max_attempts=3` 被两次
   误抢占消耗后仅剩一次机会。
4. **进程组清理漏改 session 的子孙**：`terminate_group` 只 `killpg(pgid, ...)`；Xcode 编译链中
   改 `pgid/session` 的 `swift-frontend` 不在原进程组，被抢占后父进程退出即变 PPID=1 孤儿。
5. **8GB 构建并发未限制**：`xcodebuild` 默认按核数开编译任务，8GB 机器上并发编译加剧 swapout 尖峰。

## 最终方案

- **测试隔离**：`test_targeted_main_manifest_and_env` `monkeypatch coordinator.ROOT = tmp_path`，
  并断言隔离目录下有 `.opencode/uitest/tmp`，绝不触碰真实分支 tmp。
- **测试环境清理**：`test_uitestd._env` 清掉 `XHAN_INSTANCE_LOCKED`/`XHAN_BUILD_LOCKED`/
  `XHAN_KEEP_INSTANCE` 与全部继承的 `XHAN_UITEST_*` 标记后再写入自己的 queue/lock/load-guard；
  补 `test_env_clears_inherited_runtime_markers` 与在 `XHAN_INSTANCE_LOCKED=1` 下仍通过原守卫测试；
  新增 `test_run_uitest_direct_run_calls_workspace_enforce` 覆盖直接跑预算钩子。
- **构建期资源守卫放宽**（用户 2026-12-19 拍板）：daemon 按 job 日志出现 worker `开跑（` 判定构建期；
  构建期 `ResourceGuard.observe(..., build_phase=True)` 忽略 swapout 与低内存持续累计，仅
  `mem_free < mem_critical_pct`（默认 8%）极端不足单次判 red；worker 开跑后恢复全部原阈值。
- **抢占/准入原因写真实指标**：新增 `resource_guard.pressure_reason(sample, config, build_phase=...)`，
  写明触发阈值（如 `swapout=4415.7/s > 300/s`、`mem_free=7.0% < 8%`）及当前
  `mem_free/swapout/load` 样本；用于运行中 `preempted_resource`/`jobs.error` 与准入 red
  `resource_deferred` 详情，不再只写 `mem_free=xx%`。
- **进程树清理**：`terminate_group` 从 `ps -axo pid=,ppid=,pgid=,stat=` 快照 pgid 与全部子孙
  （含改 pgid/session 的进程），SIGTERM → grace → 对存活整棵树 SIGKILL，并忽略僵尸判断存活；
  `ps` 失败时记录 warning 并退回 `killpg` 探活。
- **构建并发上限**：`build_settings.py` 新增 `xcode_jobs` 与 `jobs` 子命令（≤12GB 机器 `-jobs`
  取核数一半，否则按核数；`XHAN_UITEST_XCODE_JOBS` 可覆盖，非法值告警后忽略）；
  `build_instance.sh` 的 `xcodebuild build` 传入 `-jobs "$JOBS"`。
- `max_attempts` 保持默认 3（可配置），不改变现有配额语义；`agent_browser_select` 超时已由 bug 098
  修复，两个 flaky 另行处理。

## 验证

- 本地相关纯逻辑 pytest **122 passed / 1 skipped**（`test_resource_guard` / `test_build_settings` /
  `test_coordinator` / `test_uitestd` / `test_queue_store` / `test_clean` / `test_build_cache` /
  `test_catalog` / `test_manifest`），`CASES.md`（323 条）与 `baseline/suite.json`（361 条）已重生成。
- `make ci` 通过（Go 覆盖率 83.95% ≥ 80%）；`bash -n`、`compileall`、`git diff --check`、
  `scripts/check-agents-md.py` 通过。
- 真实队列 `--fast`（worktree `fix/uitest-fast-green`，先 `uitestd daemon install --force` 重装新 daemon）：
  - 作业 `job-20261219-124017-34f1`：`attempts=0`（构建期无抢占），attempt 1 完成，wall 1474s
    （build 489s + tests 970s），`job_metrics(outcome=completed, peak_mem=1742.2MB,
    min_mem_free=37%, peak_load=12.7, slots=2)`；
  - 用例：`safe-0` 154 passed；`safe-1` 152 passed / 1 failed（唯一失败为既有
    `agent_browser_select` 超时，失败重跑仍失败，已由 bug 098 修复）；`api` 8 passed / 2 skipped；
  - 目标回归全过：`test_targeted_main_manifest_and_env`、`test_run_parallel_guard_blocks_direct_and_allows_plan_only`、
    `test_env_clears_inherited_runtime_markers`、`test_build_phase_swapout_spike_does_not_preempt_until_tests`、
    `test_terminate_group_kills_setsid_descendant` 等均 passed，无共享 TMPDIR 级联错误；
  - 收尾：报告只保留最新 1 份且 `latest` 软链正确，worktree 占用 1.14G / 4.0G，
    测试前缀克隆 / 测试数据根 / 分支 tmp 清零。
- 已另修：`agent_browser_select` 超时（bug 098）；未修（另行处理）：`test_deep_02_settings_window`
  前台断言 flaky、`test_journey_02` 文档卡等待时序 flaky。
