# 081 · 生产卡死：snapd watchdog/启动超时重启循环

**日期**：2026-12-01 22:03–22:34（CST）
**级别**：P1（服务不可用约 15 分钟，分两段；无数据损坏）
**状态**：已恢复；根因已定位；snapd 根除待办
**影响**：个人生产实例（单用户）。聊天、图片、灵阅、分享等 API 返回 500，Mac 客户端界面卡住；无数据丢失、无数据损坏。

## 摘要

一句话：**snapd 被 systemd 的 watchdog/启动超时反复重启，启动期的 CPU/IO/AppArmor 重载把 2 vCPU 整机拖死；应用没有崩，MySQL 没有独立故障的迹象**。每次 snapd 启动成功，应用都在前后 1–2 秒内恢复。

- 第一段：22:03:24–22:12:21（约 8m57s），32 个请求 500，最长单请求 8m56s。
- 第二段：22:27:46–22:34:25（约 6m39s），21 个请求 500，最长单请求 5m22s。
- 事发时无人介入，系统自行恢复；用户准备就寝，没有做重启、回滚或数据修复。
- 图片链路和 MySQL 只是放大因素/同期问题，**不是本次根因**：应用 PID 全程未变；MySQL 完整错误日志未归档，但没有独立故障迹象。

## 影响

| 项 | 结论 |
|---|---|
| 可用性 | 两段不可用，合计约 15 分钟 |
| 受影响功能 | `/api/chat`、`/api/conversations`、`/api/images/*`、`/api/artifacts/*`、`/api/voice/config` 等；所有依赖同一进程/同一台机器的请求 |
| 错误 | 53 个请求返回 500；未返回的请求在客户端侧表现为转圈/超时 |
| 数据 | 无丢失、无损坏；手账 artifact 已正常落库 |
| 恢复方式 | 系统自行恢复，无人工止血、无重启、无回滚 |
| 安全 | 未发现异常访问；未做专项安全审计 |

## 时间线

时间均为 CST（UTC+8）。应用侧证据来自 `journalctl -u xhan-helper`；snapd 侧来自 `journalctl -u snapd`。

| 时间 | 事件 | 证据 |
|---|---|---|
| 22:03:06 | 手账《20261201 · 有回音的客厅》落库 | `artifacts.id=0af60af1-1faa-4cee-8fa5-49f90d834d58`，`created_at=2026-12-01 14:03:06Z` |
| 22:03:24 | 第一段卡死开始 | 22:12:21 的 500 请求 duration `536681ms`，反推起点 22:03:24 |
| 22:12:21 | 第一段恢复 | 32 个 500 在此秒收尾 |
| 22:12:23 | snapd 启动成功 | `systemd[1]: Started Snap Daemon.` |
| 22:24:02–22:24:13 | 短暂正常：创建分享链接，4 张 `fit=1` 图各 1.22s | 应用日志 200；旧代码无单飞/并发上限 |
| 22:27:24 | snapd watchdog 超时（`WatchdogSec=5m`） | `snapd.service: Watchdog timeout (limit 5min)!` |
| 22:27:24 | systemd 对 snapd 发 SIGABRT | `Killing process 666548 (snapd) with signal SIGABRT` |
| 22:27:46 | 第二段卡死开始 | 22:29:05 的 500 请求 duration `79386ms`，反推起点 22:27:46 |
| 22:28:55 | `stop-watchdog` 超时，改发 SIGKILL | `State 'stop-watchdog' timed out. Killing.` |
| 22:29:00 | snapd 被 KILL，systemd 判 `watchdog` 失败 | `Failed with result 'watchdog'`；`Consumed 24.619s CPU time` |
| 22:29:02 | 重启计数到 8 | `Scheduled restart job, restart counter is at 8` |
| 22:29:02 | snapd 重新启动 | `Starting Snap Daemon...` |
| 22:30:33 | 启动超时（约 91s） | `start operation timed out. Terminating.` |
| 22:32:16 | 再次启动超时 | 同上 |
| 22:34:02 | 再次启动超时 | 同上 |
| 22:34:15 | 重启计数到 11 | `restart counter is at 11` |
| 22:34:25 | 第二段恢复 | 21 个 500 在此秒收尾 |
| 22:34:27 | snapd 启动成功 | `Started Snap Daemon.` |
| 23:13 起 | 图片、聊天恢复 200 | 应用日志正常 |

两段恢复都发生在 snapd 启动成功前后 1–2 秒内，这是本次定位的直接证据。

第一段窗口之前的 snapd 日志不在抓取范围内，但 22:29 时 `restart counter` 已到 8，说明此前已多次重启；22:12:23 的启动成功正好对应第一段恢复，可确认两段属于同一循环。

## 根因

### 直接原因

`snapd.service` 的配置组合让它在异常时不断重启，且每次重启都要做大量启动工作：

```ini
# /lib/systemd/system/snapd.service
Type=notify
WatchdogSec=5m
Restart=always
OOMScoreAdjust=-900
KillMode=process

# /etc/systemd/system/snapd.service.d/override.conf
[Service]
TimeoutStartSec=300
```

- 22:27:24 watchdog 超时 → SIGABRT；`KillMode=process` 下 `stop-watchdog` 又卡了 90s，22:28:55 才 SIGKILL。
- 22:29:02 起连续 3 次启动超时（22:30:33 / 22:32:16 / 22:34:02），直到 22:34:27 才成功。
- `Restart=always` 没有有效退避；重启间隔是分钟级，`StartLimitBurst` 不会触发。`TimeoutStartSec=300` 只延长启动超时，不改变循环语义；事发日志里仍在约 91s 报 `start operation timed out`（该 override 的生效时间未记录）。
- `OOMScoreAdjust=-900` 让 snapd 在内存压力下优先存活，反而可能把其他进程挤掉。

### 为什么应用会整机卡住

snapd 启动时要重新加载 AppArmor profile、检查/挂载 snap、清理缓存；机器上 snapd 自报 12 个 snap：

```text
certbot, core, core20, core22, core24, core26, go, hugo, lxd, node, snapd, tree
```

snapd 自己按「30s + 5s/snap」调整启动预算（日志：`adjusting startup timeout by 1m30s`）。在 2 vCPU / 2GB 的机器上，这些启动工作和随后的重启风暴会占满 CPU/IO，Go 进程的 HTTP handler 和 MySQL 查询一起被拖慢，最终表现为所有接口 500。

关键反证：

- MySQL 没有独立故障的迹象：应用 PID 全程未变；没有证据表明 MySQL 在窗口内自动重启（`NRestarts=0` 会被手动重启重置，只能作旁证）。完整的 MySQL 错误日志窗口未归档，见「证据缺口」。
- 应用进程 PID `642670` 全程未变，不是 OOM、不是 systemd 拉起、不是应用 panic。
- 同一台机器上大量不相关的接口（`/api/voice/config`、`/api/agents-for-input-bar`、`/api/events/batch`）一起 500，符合整机资源被拖死，而不是某个业务模块的问题。

### 放大因素

1. **2GB 内存偏紧**：事发前 mysqld RSS 约 762M，`temptable_max_ram=1G`，可用内存约 400M；没有 OOM，但余量不足以吸收 snapd 启动期的峰值。
2. **图片 fit 旧实现**：22:24 的 4 张 `fit=1` 并发解码各 1.22s，说明当时无单飞、无全局并发上限；这是独立加固项，不是本次根因。
3. **客户端 2048 大图**：与服务端 1600 内联目标不一致，增加了解码/传输成本；同样是加固项。
4. **没有监控告警**：load、`snapd NRestarts`、`MemAvailable`、OOM、health、5xx 都没有阈值通知；用户先于监控发现。

### 为什么没有更早发现

- 健康检查在同一台机器上，整机卡住时探针本身也卡住，无法从外部区分「服务挂了」和「机器挂了」。
- snapd 的 `NRestarts` 没有告警；这次是在几分钟内从 8 涨到 11。
- 事故初期容易先怀疑图片/MySQL（两者确实同期在改），但时间相关性最终指向 snapd：两次恢复都在 snapd 启动前后 1–2 秒内。

## 处置

### 事发时

- 没有人工止血。用户判断是个人使用、时间已晚，选择让它自行恢复。
- 系统在 22:12:21 和 22:34:25 自行恢复；没有重启应用、没有重启 MySQL、没有回滚数据。

### 2026-12-02 已完成的加固（非本次根因）

1. **图片链路**（commit `9b9c1f05`，merge `34339984`，已部署）：
   - `FitBytes` 单飞：同一张图并发只解码一次。
   - 全局解码并发上限 2（`fitSem`）。
   - 上传成功后异步预热 fit 缓存（`StartFitWarm`）。
   - Mac / Web 客户端压缩长边 2048 → 1600，对齐服务端 `InlineMaxEdge`。
2. **MySQL 内存调参**（2026-12-02 11:33）：
   - `temptable_max_ram` 1G → 64M。
   - `temptable_max_mmap` → 128M。
   - `innodb_redo_log_capacity` 100M → 64M。
   - `MALLOC_ARENA_MAX=2`（systemd drop-in）。
   - 实测 mysqld RSS 762M → 222M，可用内存约 400M → 950M。

### 待办（根除）

**把 snapd 从生产机移除**，这是唯一能根除该类事故的动作：

1. 将 certbot 从 snap 迁到 apt 或 acme.sh。
2. `certbot renew --dry-run` 验证续期。
3. `snap remove` 所有 snap（至少 certbot、core22、core24；按 `snap list` 实际为准）。
4. `apt purge snapd`，确认 `/etc/systemd/system/snapd.service.d/override.conf` 一并清理。
5. 观察一个证书续期周期，确认 HTTPS 正常。

在移除前，如果再遇到同类卡死，临时止血可以是：

```bash
sudo systemctl stop snapd.service snapd.socket
```

这只救急，不解决证书续期；停掉后必须尽快安排迁移。

## 监控缺口与行动项

| # | 事项 | 优先级 | 状态 | 验收 |
|---|---|---|---|---|
| 1 | snapd 根除：certbot 迁 apt/acme.sh，删 snap，purge snapd | P0 | 待办 | `systemctl status snapd` 不存在；`certbot renew --dry-run` 通过；连续 7 天 load 无 snapd 峰值 |
| 2 | 外部探针 + 告警：health、5xx、load5、`MemAvailable`、`oom_kill`、`snapd NRestarts` | P0 | 待办 | 任一越阈值 5 分钟内收到通知；探针不在同一台机器 |
| 3 | 图片链路单飞/限流/预热 + 客户端 1600 | P1 | 已完成 | commit `9b9c1f05` / merge `34339984`；线上 10 张图 warm fit 124–169ms/张 |
| 4 | MySQL 内存调参 | P1 | 已完成 | RSS 762M→222M；available 400M→950M；观察 7 天不反弹 |
| 5 | Go 内存上限：`GOMEMLIMIT=320MiB` + cgroup `MemoryMax` | P2 | 待办 | 图片解码峰值不触发 OOM；正常 RSS 不受影响 |
| 6 | 升 4G | P2 | 待评估 | 变配后 `MemAvailable` 长期 >1.5G |
| 7 | 清理 `mysqld.cnf` 里重复的 `innodb_buffer_pool_size=384M`（被 `zz-memory.cnf` 覆盖） | P3 | 待办 | 只剩一处 256M，`mysqld --print-defaults` 无重复 |

## 做对了什么 / 做错了什么

**做对了：**

- 没有在深夜盲目重启或回滚，避免了二次破坏。
- 保留了完整日志；应用进程没有重启，时间线可追溯。
- 先用低风险改动（图片单飞、MySQL 调参）买余量，再安排根除。

**做错了 / 需要改进：**

- 让 snapd 在生产机长期存在，且已经有一个 `TimeoutStartSec=300` 的 override，给了「已经处理过」的错觉。
- 没有外部探针和资源告警，用户先于监控发现。
- 事故初期先怀疑图片/MySQL，多花了一轮排查；以后遇到「所有接口一起 500、进程没重启」，第一步应查同机系统服务（`systemctl --failed`、`NRestarts`、`journalctl -u snapd`）。

## 附录

### 关键命令

```bash
# snapd 重启证据
sudo journalctl -u snapd --since "2026-12-01 21:55" --until "2026-12-01 22:40" --no-pager

# 应用 500 / 耗时
journalctl -u xhan-helper --since "2026-12-01 22:00" --until "2026-12-01 22:40" --no-pager \
  | grep -E "status=500|SLOW SQL"

# MySQL 是否崩过（只看事发窗口）
sudo grep -E '2026-12-01T14:(0[3-9]|[12][0-9]|3[0-4])' /var/log/mysql/error.log

# 当前 snapd 配置
systemctl cat snapd
systemctl show snapd -p NRestarts,ActiveEnterTimestamp
```

### 关键日志摘录

```text
Dec 01 22:12:23 systemd[1]: Started Snap Daemon.
Dec 01 22:27:24 systemd[1]: snapd.service: Watchdog timeout (limit 5min)!
Dec 01 22:27:24 systemd[1]: snapd.service: Killing process 666548 (snapd) with signal SIGABRT.
Dec 01 22:28:55 systemd[1]: snapd.service: State 'stop-watchdog' timed out. Killing.
Dec 01 22:29:00 systemd[1]: snapd.service: Failed with result 'watchdog'.
Dec 01 22:29:02 systemd[1]: snapd.service: Scheduled restart job, restart counter is at 8.
Dec 01 22:30:33 systemd[1]: snapd.service: start operation timed out. Terminating.
Dec 01 22:32:16 systemd[1]: snapd.service: start operation timed out. Terminating.
Dec 01 22:34:02 systemd[1]: snapd.service: start operation timed out. Terminating.
Dec 01 22:34:15 systemd[1]: snapd.service: Scheduled restart job, restart counter is at 11.
Dec 01 22:34:27 systemd[1]: Started Snap Daemon.
```

```text
22:12:21 GET /api/images/.../file 536681ms 500
22:12:21 GET /api/agents-for-input-bar 499726ms 500
22:34:25 POST /api/chat 322453ms 500
22:34:25 GET /api/conversations 320758ms 500
```

### 相关文档 / 提交

- `docs/bugs/079-activity-recompute-restart-storm.md`：另一起重启相关事故；079 里的 snapd 只是同期噪声，本次事故见本文。
- `docs/bugs/012-disk-io-bottleneck-2c2g-ecs.md`：2C2G 机器的磁盘 IO / MySQL 调参历史。
- `docs/design/image-refs/design.md`、`docs/design/multimodal-images.md`：图片 fit 单飞/预热/客户端 1600 的设计记录。
- 图片加固：`9b9c1f05`（feat）、`34339984`（merge）。
- MySQL 调参：2026-12-02 11:33 生产变更，无代码提交（`/etc/mysql/mysql.conf.d/zz-memory.cnf` + systemd drop-in）。

### 证据缺口

- 第一段卡死（22:03–22:12）之前的 snapd 日志不在本次抓取范围内；只能由 22:12:23 的启动成功和 22:29 的 `restart counter=8` 反推同一循环。
- 事发时没有留下 `top`/`iostat`/`vmstat` 采样，无法给出当时的 CPU/IO 曲线；「整机被拖死」的依据是时间相关性 + 所有接口同时 500 + 应用进程未重启。
- 完整的 MySQL 错误日志窗口未归档（`work` 无读权限，`journalctl -u mysql` 不可见）；目前只有「应用进程未重启」和 `NRestarts=0` 的旁证。补证命令：
  ```bash
  sudo grep -E '2026-12-01T14:(0[3-9]|[12][0-9]|3[0-4])' /var/log/mysql/error.log
  ```
- 没有外部监控数据；时间线以应用日志和 snapd 日志为准。
