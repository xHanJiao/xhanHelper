# 079 · activity 派生层重建被重启反复打断：CPU/磁盘队列打满

**日期**：2026-11-30
**影响面**：生产后端（activity 派生层）。服务始终 `active`、`/api/health` 始终 `ready`，无数据损坏；影响是重启窗口内 CPU、内存、磁盘写队列的持续高水位，触发云监控告警。

## 现象

2026-11-30 傍晚连续做了 4 次重启（no-op 部署 17:22、hardening 发布 17:26、systemd 安装 17:33、`sudo systemctl restart` 验证 17:44）。从 17:44 起服务器持续告警：

- load average 一度 `4.61 / 5.35 / 2.99`（2 vCPU）；
- `vmstat` 的 `wa` 47–73%，`iostat` 的 `vda %util` 91%、`await` 21ms；
- 内存 used 1.3GB / 1.7GB，无 swap 使用；
- 日志每 1–2 分钟出现几十条 `SLOW SQL >= 200ms`，全是 `INSERT INTO event_session` / `event_resources` / `sessions` / `interval_closed`，500 行一批、单批 300–500ms；
- `data/events.db` 340MB，`events.db-wal` 210MB。

服务本身没有崩：`systemctl is-active xhan-helper` 为 `active`，健康检查一直是 `{"status":"ready"}`。叠加因素：`snapd` 同期占 35–53% CPU，但不是主因（snapd 自身的 watchdog/启动超时循环见 [081](081-prod-freeze-snapd-restart-loop.md)）。

## 根因

`CronRunner` 启动时调用 `RecomputeDue(24h)`，过期就**同步触发全量重建**；`last_recompute_at` 只在**全部重建成功后**才写入。于是：

```text
启动 → 判断过期 → 开始全量重建（清空并重写全部派生表）
  → 重建到一半被下一次重启打断
  → last_recompute_at 仍是旧值 → 下次启动又判断过期
  → 从零再来
```

四次重启间隔都在重建完成之前，每次都把上一次的进度作废。全量重建本身在设计里就标注为「离线夜间重建」（`internal/activity/interval.go`）：读整个 `events.db`、逐表清空重写、`event_session` 每批 500 行。它不该出现在启动路径上，而启动路径恰好是部署/排障时最容易被连续踩的路径。

触发链条上的三个设计缺口：

1. **调度口径错位**：重算 ticker 从进程启动起算 24h，频繁重启永远等不到；为了补这个洞，启动补算被加了回来，等于把离线任务搬进了启动路径。
2. **没有「进行中」状态**：外部（部署脚本）无法知道现在重启会不会打断重建。
3. **失败不可恢复**：重建不是断点续跑，一旦中断只能从头开始，重启次数直接放大总工作量。

## 处置（本次）

1. **全量重建移出启动路径**（`internal/agent/cron_runner.go`、`internal/activity/recompute.go`）：改为墙钟每天 03:00 触发（`NextRecomputeAt`，按 `day_timezone`），重启不改变节拍；启动只读状态 + 跑 90 天保留期清理，不重建。
2. **手动入口**：`xhan-helper -activity-recompute` 在维护窗口立即重建，替代「重启一下顺便重算」。
3. **部署门禁**（`server/scripts/activate-release.sh`）：重启前跑 `xhan-helper -activity-status`，`"running":true` 时拒绝发布并保留旧进程；确认要打断时用 `FORCE_DEPLOY=1`。
4. **重建状态可查**：`Recompute` 开始时写 `recompute_started_at=<pid>:<RFC3339>`，结束时清除；`-activity-status` 用只读连接（`OpenReadOnly`）读取，不与重建抢写锁。`running` 只认活着的 pid，且标记超过 6 小时按崩溃残留处理——崩溃残留或 pid 被复用都不会永久挡住部署。

## 验收

- `go test ./internal/activity/ ./internal/agent/ -run 'TestRecompute|TestNextRecomputeAt|TestActivityStartCheck|TestRecomputeActivity'`
- `bash scripts/test-activate-release.sh`：28 项通过，含「重建中拒绝重启」「FORCE_DEPLOY=1 越过门禁」两条新用例。
- 真机：部署后重启一次，`journalctl` 应出现 `activity 派生数据新鲜/已过期，等 ... 墙钟窗口重算`，且**不再**出现启动即 `event_session` 批量写入；03:00 后出现 `[activity] 重算完成`。

## 未做 / 后续

- 重建内部的批量大小、批间让出 IO、慢 SQL 日志降噪本次不动（属于性能优化，不是本次根因）。
- 没有 Prometheus/Grafana；状态靠 `-activity-status` 与日志，够这次用。
- 若将来单日事件量继续增长，重建可能超过夜间窗口，届时再评估按天分片或独立维护进程。
