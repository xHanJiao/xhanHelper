# B12：唯一 `uitestd` 设备队列（设计）

- 日期：2026-12-15
- 状态：**已实现（2026-12-15；待 TCC helper 授权 + 真机验收）**
- 分支：`feat/uitest-coverage-p0`
- 范围：**仅 xhanHelper 仓库的 worktree**（不接其他 app / 通用 target 适配器；队列、路径校验、资源模板和
  profile 都只按 xhanHelper 的约定）
- 估算（开工）：5 面 / 4 缝（2 需探针）/ 3 次真机往返 / 1 个待拍决定 · ~4–6h
- 估算（定稿）：5 面 / 3 缝（2 需探针：TCC 权限归属、取消/超时后的进程与实例清理）/ 2 次真机往返 / 0 个待拍决定 · ~4–5h
- 关联：[`design.md`](design.md)、[`intrusive-tier.md`](intrusive-tier.md)、
  [`README.md`](../../../../client/xHelper/scripts/uitest/README.md)、
  [`drivers/coordinator.py`](../../../../client/xHelper/scripts/uitest/drivers/coordinator.py)、
  [`drivers/locks.py`](../../../../client/xHelper/scripts/uitest/drivers/locks.py)

## 1. 要解决什么

现在一台 Mac 上的 UI 测试只有一个**一次性协调器** `run_parallel.sh`（`drivers/coordinator.py`）：
它启动时用 `flock` 抢全局 `gate` 锁（`timeout=0`），抢不到就直接报「另一个完整门正在跑」退出。
这能防并发，但防不住多 worktree 的日常撞车：

- 3–4 个 worktree/agent 同时调 `run_parallel.sh --fast`，只有一个能跑，其余直接红；
- `--ship` / `--regress` 是 15–25 分钟的**设备任务**，现在要么人工排队、要么靠
  `run_parallel.sh` 直接拒绝，没人知道前面还有谁、还要等多久；
- `run_nightly.sh` 只能在「没人用电脑」时由人守着起；多个 worktree 各起一份 nightly 会互相挤；
- 跑中的作业没有统一入口查状态、取报告、取消；协调器被 kill 后残留实例只能靠手工 `--doctor` 清；
- `run_parallel.sh` 和 `run_uitest.sh --ship/--regress` 各自抢锁，没有**唯一设备看门人**。

目标：**整台 Mac 的所有并行门作业都由唯一常驻 daemon `uitestd` 串行执行**。

1. 任何 worktree / agent / nightly 都只提交作业，不再直接抢设备；
2. 排队持久（daemon 重启不丢队列）、FIFO、可查状态、可等待、可取消；
3. daemon 是唯一执行者：持有全局 `gate` 锁并执行 `run_parallel.sh`；直接跑 `run_parallel.sh`
   会被守卫挡住，不会再出现两份门同时跑；
4. 作业仍用各自 worktree 的代码和脚本构建/运行，daemon 不替它们切分支、不改工作区；
5. 本机个人工具：**SQLite 单文件队列（stdlib `sqlite3`）+ 一个 Python 进程 + launchd**，
   不引入 HTTP 服务 / 第三方依赖 / 外部数据库。

### 非目标（明确不做）

- 不做 Web UI、HTTP/TCP 控制端口、跨机器调度、多设备队列；
- 不做优先级抢占 / 多队列；FIFO 队头阻塞先接受（急用 `cancel` 后重提）；
- 不重写 `coordinator.py` 的构建/shard/exclusive/api 调度，B12 只是在外面加一层串行队列；
- 不让 `run_parallel.sh` 自动改走队列并等待（守卫已拍 A：拒绝并提示；B 不采用）；
- 不管理单实例调试（`run_uitest.sh --dev-server ... <nodeid>`）——它本来就不抢 `gate` 锁，
  仍靠 instance/focus 锁；只把完整的并行门与 `--ship/--regress` 纳入设备串行；
- 不做完整多 app target 适配：v1 的 app 白名单只有 `xhanHelper`（其它 app 的 manifest 也会被拒）；
  现在只为未来预留最小的 schema/配置/清单接缝（见 §4.11.3），清理/报告/TCC 等适配以后再补；
- 不做自动清理所有 worktree 的旧报告；报告仍落各 worktree `.opencode/html/...`；
- 不现在接 MySQL：单机离线设备队列不依赖服务；`drivers/queue_store.py` 只写标准 CRUD SQL，
  以后若有多机共享队列需求再换实现（届时还需要 daemon API/认证，不只是换库）。

## 2. 架构结论

```
 worktree A ─┐
 worktree B ─┼─ uitestd submit ──▶ ┌───────────────────────────────┐
 agent      ─┘                     │ SQLite queue.db (WAL)         │
 run_nightly ─                      │ jobs / job_events / daemon_state
                                   └──────────▲────────────────────┘
                                              │ 1s poll；BEGIN IMMEDIATE
                                              │（事务毫秒级，不持锁跑测试）
                                   ┌──────────┴────────────────────┐
                                   │ uitestd serve（launchd）       │ 持有 daemon + gate 锁
                                   │ 串行执行一个 job               │
                                   └──────────┬────────────────────┘
                                              │ 子进程（独立进程组）
                                              ▼
                       <job.worktree>/client/xHelper/scripts/uitest/run_parallel.sh --<mode>
                       env XHAN_UITEST_QUEUE_JOB=<job-id>
```

- **不引入网络/Unix socket**：CLI 和 daemon 共用同一个 SQLite 文件（WAL + `busy_timeout`）；
  `submit/status/wait/cancel` 都是数据库操作，daemon 只有执行权。
- **唯一执行权**：daemon 启动后先拿本机 `daemon` 锁（`flock`，单实例），再拿现有 `gate` 锁
  （与 `run_parallel.sh` / `run_uitest.sh --ship/--regress` 共用）。daemon 存活期间始终持有
  `gate`；直接启动协调器会撞 `gate` 拒绝。daemon 拉起的子进程带 `XHAN_UITEST_QUEUE_JOB`，
  协调器见此环境变量就跳过自己的 `gate` 获取（锁由父 daemon 持有）。
- **状态固定在家目录**（跨 worktree 可见、不随 worktree 删除丢失），可用
  `XHAN_UITEST_QUEUE_DIR` 覆盖（测试用）：

```
~/Library/Application Support/xhanHelper-uitest/
├── queue.db                 # SQLite（WAL）：jobs / job_events / daemon_state
├── logs/<job-id>.log        # 子进程 stdout/stderr（大文本不进 DB）
└── （SQLite 自动生成 queue.db-wal / queue.db-shm）
```

现有锁目录仍是 `~/Library/Caches/xhanHelper-uitest/locks/`（`targets/xhan_helper/config.py`）；
`gate` / `daemon` 锁继续走 `drivers/locks.py` 的 `flock` 文件锁（进程退出自动释放，适合做
「谁在持有设备」的存活判据），不塞进 SQLite。

### 2.1 SQLite schema（`PRAGMA user_version = 1`）

```sql
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA busy_timeout = 5000;
PRAGMA foreign_keys = ON;

CREATE TABLE jobs (
  id               TEXT PRIMARY KEY,
  name             TEXT NOT NULL DEFAULT '',
  app_id           TEXT NOT NULL DEFAULT 'xhanHelper', -- target 标识（v1 只允许 xhanHelper）
  worktree         TEXT NOT NULL,
  runner           TEXT NOT NULL DEFAULT 'client/xHelper/scripts/uitest/run_parallel.sh',
  mode             TEXT NOT NULL,
  request_json     TEXT NOT NULL DEFAULT '{}',   -- slots/retry/out_root/keep/timeout
  resources_json   TEXT NOT NULL DEFAULT '{}',   -- slots/fixed_mem_mb/slot_mem_mb/mem_hint_mb
  status           TEXT NOT NULL CHECK (status IN (
                     'queued','running','succeeded','failed',
                     'interrupted','timeout','canceled','skipped')),
  created_at       REAL NOT NULL,
  started_at       REAL,
  finished_at      REAL,
  pid              INTEGER,
  pgid             INTEGER,
  resolved_mode    TEXT NOT NULL DEFAULT '',
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  rc               INTEGER,
  run_dir          TEXT NOT NULL DEFAULT '',
  report           TEXT NOT NULL DEFAULT '',
  error            TEXT NOT NULL DEFAULT '',
  attempts         INTEGER NOT NULL DEFAULT 0          -- 被资源保护抢占/重排的次数
);
CREATE INDEX idx_jobs_status_created ON jobs(status, created_at, id);

CREATE TABLE job_events (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id   TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  at       REAL NOT NULL,
  kind     TEXT NOT NULL,          -- submitted/admitted/resource_deferred/preempted_resource/
                                   -- attempt_started/claimed/running/finished/cancel_requested/
                                   -- timeout/interrupted/cleanup_error/killed_by_signal/
                                   -- report_missing/...
  message  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE job_metrics (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id            TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  attempt           INTEGER NOT NULL DEFAULT 1,  -- jobs.attempts + 1（抢占重排后同一 job 有多行）
  outcome           TEXT NOT NULL DEFAULT 'completed',  -- completed / preempted
  peak_mem_mb       REAL,          -- 本 job 进程树 + 测试实例 RSS 峰值（≈2s 采样）
  min_mem_free_pct  REAL,          -- 运行期间 system memory_pressure -Q 最低值
  max_swapout_rate  REAL,          -- pages/s 最高值
  peak_load         REAL,          -- 1m load average 最高值
  effective_slots   INTEGER,       -- 实际使用的 safe slot 数
  wall_seconds      REAL,
  measured_at       REAL NOT NULL,
  UNIQUE(job_id, attempt)
);
CREATE INDEX idx_job_metrics_measured ON job_metrics(measured_at);

CREATE TABLE resource_profiles (
  profile_key       TEXT PRIMARY KEY,  -- 'xhanHelper:mode:fast' / 'xhanHelper:<worktree_hash>:fast'
  samples           INTEGER NOT NULL DEFAULT 0,           -- completed 样本数
  peak_mem_p90_mb   REAL NOT NULL DEFAULT 0,              -- 最近 N=10 条 completed 的 p90
  peak_mem_max_mb   REAL NOT NULL DEFAULT 0,
  recent_peak_mb    REAL NOT NULL DEFAULT 0,              -- 最近 3 条 completed/preempted 的峰值最大值
  updated_at        REAL NOT NULL
);

CREATE TABLE daemon_state (
  id             INTEGER PRIMARY KEY CHECK (id = 1),
  pid            INTEGER NOT NULL,
  worktree       TEXT NOT NULL,
  started_at     REAL NOT NULL,
  version        INTEGER NOT NULL,
  state          TEXT NOT NULL,     -- starting / waiting_gate / waiting_resource / waiting_user / idle / running / stopping
  current_job    TEXT NOT NULL DEFAULT '',
  resource_json  TEXT NOT NULL DEFAULT '',  -- 最近一次负载探针快照 + 阻塞原因
  updated_at     REAL NOT NULL DEFAULT 0,   -- 心跳（每 5s 更新，崩溃检测用）
  shutdown_clean INTEGER NOT NULL DEFAULT 0 -- 正常退出置 1；下次启动据此判断 unclean_exit
);

CREATE TABLE daemon_events (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  at       REAL NOT NULL,
  kind     TEXT NOT NULL,          -- start/clean_stop/unclean_exit/daemon_error/migration/
                                   -- config_reload_error/preflight_error...
  message  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_daemon_events_at ON daemon_events(at);
```

- `id`：`job-YYYYMMDD-HHMMSS-<4hex>`；FIFO 排序 `ORDER BY created_at, id`。
- `status` 状态机：`queued → running → succeeded | failed | interrupted | timeout | canceled | skipped`；
  终态不再变化。`skipped` 只给 nightly `auto` 判出「fast 红/源码变了跳过」用，`rc=0`。
- 每次状态转换在**单个短事务**里 `UPDATE jobs` + `INSERT job_events`（`BEGIN IMMEDIATE`），
  WAL 下读不阻塞写；daemon 不在事务里等待测试进程。
- 保留策略：终态 job 保留最近 **100 条**（按 `finished_at`），同一事务 `DELETE` 更老的
  `jobs` 行（`job_events` 级联删）并清理对应 `logs/<id>.log`；`queued/running` 永不删。
- schema 升级：`PRAGMA user_version` 比对，启动时在 `BEGIN IMMEDIATE` 里顺序执行迁移函数；
  打开高于本代码支持版本的库直接报错退出（不猜、不误跑）。
- 选型说明：文件队列要自己保证原子 rename / 锁纪律 / 多文件不变量 / 损坏跳过 / 裁剪同步；
  SQLite 用事务和索引直接覆盖这些，单文件易备份、零部署、离线可用。以后若换 MySQL，只动
  `queue_store.py` 这一层（占位符 / 时间类型差异集中在此），上层 CLI/daemon 不感知；但
  多机队列仍需独立的 API 与认证，不在本次范围。

### 2.2 全链路组件（谁负责什么）

| 组件 | 形态 / 生命周期 | 输入 → 输出 | 职责 |
|---|---|---|---|
| `uitestd`（wrapper） | 短命 shell 进程：每次 CLI 命令一个 | argv → `exec python3 -m uitest.drivers.uitestd` | 设 `PYTHONPATH` 到 `uitest/..`，不处理业务 |
| `drivers/uitestd.py`（CLI 前端） | 短命 Python 进程 | 命令/参数 → stdout / exit code | 参数校验、daemon 活性探测、调 `queue_store` 或 `launchctl`；`submit/status/wait/cancel/daemon` |
| `drivers/queue_store.py` | 库（被 CLI 与 daemon 共同 import） | SQL + 参数 → 行/状态 | 唯一碰 SQLite 的地方：连接参数、建表/`user_version` 迁移、FIFO claim、状态转换、事件、裁剪、恢复 |
| `drivers/resource_guard.py`（新） | 库（被 daemon import），纯逻辑可单测 | 系统采样 + job 声明 + 历史 profile → 准入决策/档位/slots | 采样内存压力、swapout 速率、load、磁盘；`admit(job, resolved_mode)` 算 `est_mem`、`avail`、`effective_slots`；运行中 red 检测；不自己跑进程 |
| `queue.db`（SQLite，WAL） | 用户目录下的单文件 | — | 队列源真相：`jobs` / `job_events` / `job_metrics` / `resource_profiles` / `daemon_state`；多进程读写靠 WAL + `busy_timeout` |
| `drivers/locks.py` | 库 + 已有锁文件 | 锁名 → fd | 只保留两类存活锁：`daemon`（单实例）与 `gate`（设备独占，和 `run_parallel.sh` / `run_uitest.sh` 共用）；进程退出/崩溃自动释放 |
| `uitestd serve`（daemon） | launchd 常驻 Python 进程（单实例） | 读 `queue.db` → 资源准入 → spawn/回收子进程 → 写 `queue.db` | 启动恢复、拿 `daemon`+`gate` 锁、1s 轮询取队头、解析 `auto`、**ResourceGuard 准入/降 slot**、spawn 作业、轮询进程/取消/超时、写终态、**采样本 job 峰值并回填 profile**、清理钩子、保留裁剪 |
| `<worktree>/…/run_parallel.sh` | daemon 的子进程（独立 session/pgid） | `--<mode>` 参数 → coordinator 退出码 | 顶部守卫；`XHAN_UITEST_QUEUE_JOB` 存在时放行；exec coordinator |
| `drivers/coordinator.py` | `run_parallel.sh` 起的 Python 进程（同外层 pgid） | mode/参数 → `run_dir` / `report.html` / rc | 见 `XHAN_UITEST_QUEUE_JOB` 跳过 `gate` 获取；构建、分片、起 worker、汇总报告；提前写 `<run_dir>/slugs.json` 与 `<run_dir>/plan.json`（实际 slots / shard/case 数）；SIGTERM 时停 worker + 清理 |
| coordinator 的 worker | 每个 UI/API shard 一个独立 session（`start_new_session=True`） | `run_uitest.sh` + nodeids → pytest JUnit / 测试实例 | safe-0/safe-1/exclusive/api 是**作业内部**的并行/独占调度，**不写入** `queue.db`；仍由 coordinator 管 |
| `targets/xhan_helper/adapter.py` | 被 daemon/coordinator import | slug → 清理 | `cleanup_slug`：按 `--test-instance <slug>` 结束残留测试 App / CEF 并等退出，删除数据根/日志根/该 slug 的 CEF 启动克隆（`X/<bundle-id>.code_sign_clone`）与 `chromium_chrome_url_fetcher_*`；实例仍活跃时保留克隆/临时目录 |
| `run_nightly.sh` | 短命入口（可选） | `auto` → 提交 `--auto` job | daemon 跑起来时转发 `uitestd submit --auto --wait`；daemon 未运行保持现状直跑 |
| launchd LaunchAgent | 系统服务（`~/Library/LaunchAgents/…uitestd.plist`） | — | 登录后拉起/保活 `uitestd serve`；stdout/stderr 落 `~/Library/Logs/xhanHelper-uitestd.*.log` |

> 关键边界：**队列里只有外层“门作业”**（一次 `run_parallel.sh --<mode>`）；coordinator 内部的
> 2 个 safe slot、exclusive、api worker 不进队列，生命周期仍在 coordinator 的 `run_dir` 和
> `gate.json` 里。`queue.db` 只管“谁可以占用这台设备跑下一次门”。

### 2.3 一次提交到反馈的完整链路（示例：B 提交 `J-102 --fast`）

1. **提交（CLI 进程）**：`uitestd submit --worktree /path/B --fast`
   - 解析并校验 worktree（`realpath` + `QUEUE_CONTRACT.json`：contract=1、app_id 在 v1 白名单
     `xhanHelper`、runner 为无 `..` 相对路径且存在）、mode、白名单 flag；
   - 探测 daemon：`daemon` flock 被持有 + `daemon_state.pid` 存活；不在则退出 2；
   - 打开 SQLite（WAL / `busy_timeout=5000` / `foreign_keys=ON`），校验 `user_version`；
   - 资源声明默认由 mode 模板生成（§4.8.1）：`resources_json = {"slots":2,
     "fixed_mem_mb":900,"slot_mem_mb":650,"needs_exclusive_input":false,"build":true,
     "mem_hint_mb":null}`；可被 `--slots` / `--mem-hint-mb` 覆盖；
   - 单事务：
     ```sql
     INSERT INTO jobs(id, name, worktree, mode, request_json, resources_json, status, created_at)
     VALUES (?, ?, ?, 'fast', ?, ?, 'queued', ?);
     INSERT INTO job_events(job_id, at, kind, message) VALUES (?, ?, 'submitted', '');
     ```
   - 提交即返回 `J-102`（或加 `--wait` 继续进入第 6 步）；CLI 进程退出。
2. **排队（SQLite 中静止）**：`J-102` 行 `status='queued'`。它不占设备、不占锁、不持有事务。
   `status J-102` 用 `SELECT COUNT(*) FROM jobs WHERE status='queued' AND (created_at < ? OR (created_at = ? AND id < ?))`
   算前面还有几个。
3. **调度（daemon 轮询 + 资源准入）**：daemon 此时正盯 `J-101` 跑；当 `J-101` 结束并写回终态后，
   下一轮循环先取队头 `J-102`（若 `mode='auto'` 先解析 `nightly decide`，`skip` 直接置
   `skipped` 不占设备），再调 `ResourceGuard.admit(J-102, 'fast')`（§4.8.3）：
   - 估算 `est(2 slots) = max(模板 2200MB, p90) = 2300MB`；系统内存可用 2.8G、预留 1.6G → 不够 2 slot；
   - 试 1 slot：`est(1) = 900 + 650 = 1550MB`，`1550 + 1600 = 3150MB` 仍高于 2.8G → **不认领**，
     `J-102` 保持 `queued`，`daemon_state.state='waiting_resource'`、`resource_json` 写原因；
   - 等 2s 再采；若负载恢复/或可用上升到够 1 slot → `effective_slots=1`；
   - 决策可认领后在 `BEGIN IMMEDIATE` 里：
     ```sql
     SELECT id FROM jobs WHERE status='queued' ORDER BY created_at, id LIMIT 1;  -- 仍应等于 J-102
     UPDATE jobs SET status='running', started_at=?, resolved_mode='fast'
     WHERE id=? AND status='queued';
     INSERT INTO job_events(job_id, at, kind, message) VALUES (?, ?, 'claimed', ?);
     ```
     `message`/event 记 `effective_slots` 与准入摘要；提交事务后释放写锁。
4. **执行（daemon → 子进程）**：daemon 以 `cwd=<B worktree>`、`start_new_session=True` 并用
   `effective_slots` 覆盖 `--slots` 后 spawn：
   ```text
   <B>/client/xHelper/scripts/uitest/run_parallel.sh --fast --slots 1
   env: XHAN_UITEST_QUEUE_JOB=J-102, XHAN_UITEST_QUEUE_DIR=...
   stdout/stderr -> ~/Library/Application Support/xhanHelper-uitest/logs/J-102.log
   ```
   spawn 后短事务补写 `pid/pgid`。子进程内部由 coordinator 完成 build → safe slots →
   exclusive → report，写 `<B>/.opencode/html/uitest-p0b/<时间>-parallel/`、
   `slugs.json` 和 `plan.json`（真实 slots / safe shard / exclusive / api 数）。
   daemon 每 0.5s `proc.poll()`，同时检查取消标记/总超时；每 2s 采一次本 job 进程树 +
   slug 对应测试 App 的 RSS 峰值和系统指标；不持有任何 SQLite 事务。
5. **反馈写入（daemon 终态事务 + 指标回填）**：进程退出后从日志尾部提取 `==> 运行目录：` /
   `==> 报告：`，单事务写：
   ```sql
   UPDATE jobs SET status=?, rc=?, finished_at=?, run_dir=?, report=?, error=?
   WHERE id=?;
   INSERT INTO job_events(job_id, at, kind, message) VALUES (?, ?, 'finished', ?);
   ```
   （`status` 由 rc/取消/超时决定：0→succeeded，非 0→failed，取消→canceled，超时→timeout。）
   completed（succeeded/failed）或被抢占时写 `job_metrics`（`outcome=completed/preempted`），并用
   最近 N=10 条 completed 重算 p90、取最近 3 条 completed/preempted 的最大值作为
   `recent_peak_mb`，写 `resource_profiles`（`xhanHelper:mode:fast` 与 `xhanHelper:<worktree_hash>:fast`）；随后执行清理钩子（§4.4），
   回到第 3 步；`J-103` 这时才成为队头。
6. **查询（提交者/其他进程）**：`uitestd wait J-102` 每 250ms 执行
   `SELECT status, rc, report, error FROM jobs WHERE id=?`；看到终态即打印 report 路径并按
   §3 退出码返回。`uitestd status` 只读查询 running/queued/最近终态，不会阻塞 daemon 写入。
   取消是另一条连接 `UPDATE jobs SET cancel_requested=1 WHERE id=? AND status='running'`；
   daemon 下一次轮询看到后走 §4.4 的信号链，最终也落到同一个终态事务。

### 2.4 演进边界：如果以后变成“中心调度 + 多台电脑”的大规模工具

先说结论：**只把 SQLite 换成 MySQL 改动很小；要做“中心电脑往不同电脑发任务”，不是换数据库，
而是把 daemon 拆成控制面（server/scheduler）和执行面（agent）——中等架构升级，不必推倒重来；
要做到“大规模 UI 测试平台”则还要加调度策略、产物存储与可观测，工作量再上一个台阶。**

| 层 | 现在（本机） | 多机中心调度需要什么 | 改动量 |
|---|---|---|---|
| CLI | 直接读写本地 SQLite | 同一组 `submit/status/wait/cancel` 改为调中心 HTTP API，命令语义不变 | 小（换 client 实现，保留契约） |
| 队列存储 | SQLite `queue.db` | 中心 MySQL/Postgres（或仍 SQLite，若中心只有一个进程）；加 `workers` / `leases` / `attempts` 表，claim 用租约 + 心跳（如 `SELECT … FOR UPDATE SKIP LOCKED`） | 小到中（`queue_store.py` 单层替换 + schema 迁移） |
| 调度/执行 | 一个 `uitestd serve` 同时调度和跑作业 | 拆成**中心 server**（收单、选 worker、租约、下发、取消路由、汇总）和**每台 Mac 一个 agent**（本地持 `gate` 锁、领任务、跑 `run_parallel.sh`、心跳/日志/产物回传） | **中**（B12 daemon 约一半逻辑可复用，进程拓扑要拆） |
| 测试执行层 | 每台机器上的 `run_parallel.sh` / `coordinator.py` / pytest / App 隔离 | **基本原样复用**：每个 agent 仍把整个 job 交给该机 worktree 的 `run_parallel.sh`，仍靠本地 `gate` 锁保证一台机一次只跑一个门 | 小 |
| 代码/构建产物 | 作业直接用提交 worktree 的代码与本地 DerivedData | worker 需要拿到目标 commit/worktree（git checkout、rsync 或共享盘）；App 构建、签名身份、CEF/依赖缓存各机自备；或中心构建一次分发 `.app` | **中**（运维复杂度常比代码大） |
| 产物与报告 | report 留各 worktree 的 `.opencode/html/`，daemon 只记本地路径 | 报告/截图/AX 树上传到中心可访问的存储（HTTP 上传或对象存储/NFS）；中心聚合统一索引 | 中 |
| 安全 | 本机用户目录 + 本机 flock | 网络 API 的 TLS/认证、worker token、提交来源权限、密钥/环境隔离 | 中 |
| macOS 运维前提 | 本机已登录且有辅助功能/屏幕录制权限 | **每台 Mac 都必须登录图形会话并授权**（通常不能用无登录 headless 跑 AX/CEF）；权限、屏幕锁定、caffeinate、系统更新要统一巡检 | 非代码大头 |

**建议现在只留三条便宜接缝（不提前实现多机）**：

1. 所有 SQL 只出现在 `queue_store.py`，CLI/daemon 不写 SQL；只用标准 CRUD，SQLite 方言细节
   集中在连接层（`user_version` 迁移仍保留）。
2. CLI 与队列之间留一个客户端接口（今天 = 直接调用 `queue_store` 的函数），以后换成 HTTP client
   不修改命令语义。
3. `uitestd.py` 内部把 ** scheduler（选队头/claim/状态）** 与 **runner（spawn/监控/清理）**
   分成两个模块；今天同进程运行，以后 scheduler 进中心、runner 变成每台机的 agent。

**明确不现在做**：worker 注册/心跳、租约、网络 API、产物上传、多机鉴权、跨机分片；单机 B12
先把队列/锁/守卫/取消/恢复做扎实，多机时再按上表替换。粗略量级：最小多机版（中心 server +
2–3 台 agent，不做 Web UI/自动扩缩容）约为 B12 本身的 2–4 倍工作量（不含每台 Mac 权限与
部署运维；且需另出设计文档）。

### 2.5 首要目标场景：一台 Mac、多个 worktree 各自提任务

B12 的**第一目标场景**不是多机，而是你本机的多个 worktree / app / agent 同时往一个设备队列里提任务：

| 关注点 | B12 的行为 |
|---|---|
| 提交 | 每个 worktree 在自己的目录里跑 `uitestd submit --worktree . --fast`（或 `--ship` / `--regress`）；CLI 把 `realpath` 后的绝对 worktree 写进 job；各自立刻拿到 job id，不需要等设备 |
| 执行代码 | daemon 以 `cwd=<job.worktree>` spawn **该 worktree 自己的** `run_parallel.sh --<mode>`；不会用 A 的代码跑 B 的作业，也不切分支/改工作区 |
| 构建/隔离 | 每个 worktree 有独立 `.opencode/uitest/DerivedData`、`.opencode/uitest/cache`、`.opencode/html/uitest-p0b/<run>/` 报告目录；每个 job 独立 `run_id`、slot slug、端口段、SQLite 测试库与数据根；不会互相覆盖报告或串测试数据 |
| 设备串行 | daemon 一次只执行一个外层门作业；同一时刻只有一份 run 占 2 个 App slot / exclusive / 物理输入。多个 worktree 同时提交时按 SQLite FIFO 排队（各自 `status` 能看到前面还有几个） |
| 公平/排队 | FIFO 按 `created_at, id`；一个 worktree 连续提多个也按提交顺序排（不抢占、不按 worktree 轮流）。急用可 `cancel` 后重提；优先级/按 worktree 配额不进 v1 |
| 失败/取消 | `cancel` 只影响指定 job；其它 worktree 的 queued 作业不受影响；超时/取消清理只按本 job 的 `slugs.json` 清自己的实例 |
| 夜间门 | 多个 worktree 各跑 `run_nightly.sh` 时，各自在 daemon 活跃时提交 `--auto --wait`，由 daemon 排进同一 FIFO；`auto` 在**轮到该 job 执行时**用该 worktree 的 fast 标记/源码时间判定 |
| daemon 安装 | `daemon install` 只需在**一个稳定 worktree**（建议主 worktree）安装一次；LaunchAgent 指向该 worktree 的 `uitestd` 代码，作业仍执行各自 `job.worktree` 的脚本。该 worktree 被删/挪动要重新 install |
| 直接执行守卫 | 任一 worktree 直接 `run_parallel.sh` 都会在顶部被守卫挡住（daemon 活跃时退出 2 并提示 submit）；不会绕过队列抢设备 |

**契约与边界（需要知道）**：

- **执行时快照语义**：作业在**轮到执行时**读取提交 worktree 的当前代码/改动（与今天直接跑
  `run_parallel.sh` 一致）；排队期间若 agent 继续改这个 worktree，跑的就是新代码。若以后需要
  「按提交时 commit 精确跑」，再记录 `submit_commit` 或做 worktree 锁/快照，v1 不做。
- **单测调试不经队列**：`run_uitest.sh --dev-server ... <nodeid>` 这类临时单条调试仍不拿
  `gate` 锁、不排队；多个 agent 同时调试时可能和队列里的设备 job 抢内存/前台，这是已知
  边界（若以后要全串行，再给单测入口也加守卫/队列）。
- **job id 冲突**：`job-YYYYMMDD-HHMMSS-<4hex>` 在 INSERT 主键冲突时由 `submit` 重生成重试
  （同一秒多 worktree 并发提交时不会失败）。
- **8GB 机器排队时长**：一个 fast 约 6 分钟、ship 约 8–10 分钟、regress 约 20–25 分钟；
  3 个 worktree 同时提 fast 大约依次 6/12/18 分钟完成（不是并行 3 份，避免内存和物理输入冲突）。

### 2.6 运行环境与权限（仅 xhanHelper）

**范围**：daemon 只执行通过 `QUEUE_CONTRACT.json` 校验且 `app_id=xhanHelper` 的 worktree；runner 路径
从清单读取（v1 xhanHelper 指向 `client/xHelper/scripts/uitest/run_parallel.sh`）；不加载其他 app 的配置/代码。

**为什么不能靠继承 shell 环境**：launchd 拉起的用户 Agent 只有最小环境。本机实测最小
`PATH=/usr/bin:/bin:/usr/sbin:/sbin` 下能找到 `python3`（实际解析到 Xcode 自带 Python，含 `pytest 8.4.2`）、
`xcodebuild`、`xcrun`、`swiftc`、`security`、`codesign`，但 **`node`、`npm`、`go`、`agent-desktop`、
`peekaboo` 全找不到**（都在 `/opt/homebrew/bin`）。所以 daemon 需要一套显式、可复现的环境模板。

#### 环境模板
- daemon 启动时**不复制任意调用者环境**，只组装白名单：
  - `HOME` / `USER` / `LOGNAME` / `TMPDIR` / 系统 locale；
  - PATH 基线：`/opt/homebrew/bin:/usr/local/bin:<home>/go/bin:/usr/bin:/bin:/usr/sbin:/sbin`（由
    `daemon install` 按当前机器生成进 LaunchAgent plist；仓库不写死用户名/机器路径）；
  - 可选 `~/Library/Application Support/xhanHelper-uitest/daemon.env`（0600，仅非敏感配置：额外
    PATH 项、代理、`DEVELOPER_DIR`）；加载时若发现 `*_API_KEY` / `*_TOKEN*` / `*_PASSWORD*` /
    `*_SECRET*` 这类键直接报错拒绝（密钥应放 worktree 的 `server/.env` 或 Keychain）；
  - 其余（尤其 API key/token）不传入 daemon 子进程；这样手动 `uitestd serve` 调试与 launchd 启动行为一致。
- job 子进程环境 = daemon 白名单环境 + `XHAN_UITEST_QUEUE_JOB` + `XHAN_UITEST_QUEUE_DIR`；
  `cwd=job.worktree`；`PYTHONPATH` 由各 worktree 的 `run_parallel.sh`/`run_uitest.sh` 自己设；
  `server/.env` 继续走现有 `dev_auth.py env-file`：**当前 worktree 的 `server/.env` 优先，否则只读借用
  主 worktree 的**，且只在 `run_uitest.sh` 启动后端的子 shell 里 `source`（daemon、`queue.db`、日志都
  不读、不存、不打印密钥）。
- 资源采样器调用 `memory_pressure -Q` / `vm_stat` 时子进程显式 `LC_ALL=C`（稳定英文输出，避免系统
  语言导致解析失败）；job/App 的 locale 不改。
- 签名：`build_instance.sh` 继续用 `security find-identity` 的 Apple Development 身份 + 登录钥匙串；
  daemon 不需要 sudo / 不修改钥匙串。登录钥匙串若被锁，job 以明确错误失败（提示先解锁登录钥匙串）。

#### `daemon install` 前置检查（缺必需项退出 3，不等到第一单 job 才炸）
- 解析后的 PATH 中检查：`python3 -m pytest`、`node`、`npm`、`go`、`xcodebuild`、`xcrun`、`swiftc`、
  `agent-desktop`、`peekaboo`、`caffeinate`、`ioreg`、`lsof`、`df`、`memory_pressure`、`vm_stat`、
  `security`、`codesign`；缺哪个逐条列出并给出安装提示；
- `security find-identity -v -p codesigning` 有 Apple Development 身份；
- 当前是 Aqua 图形登录会话（LaunchAgent `LimitLoadToSessionType=Aqua`；SSH/未登录不跑）；
- 屏幕未锁；磁盘 ≥ 15G；状态目录权限 `/0700`；
- TCC 权限探针（下）；结果摘要写入 `daemon status`（不打印 env 值）。

#### macOS TCC 权限（实现前必须做探针）
- **风险**：现在在 OpenCode/Terminal 里能跑 AX/截图/System Events，是因为宿主 app 有辅助功能/屏幕
  录制/自动化授权；launchd 拉起的 daemon **不继承**这些授权，直接装完可能 `agent-desktop` / `peekaboo`
  （AX）、`screencapture`（屏幕录制）、`osascript System Events`（自动化）全被拒。
- **实现第一步先做最小探针**：由 launchd 起的子进程分别做一次 AX 读取/点击、一次截图、一次
  System Events Esc，记录 TCC 把权限归给哪个进程（`uitestd serve` / python / agent-desktop 等）。
- 若被拒（大概率）：安装一个**固定路径、固定 bundle id** 的小 helper（如 `cn.xhan.xhanHelper.uitestd`
  的 `.app` 包装器或稳定可执行文件），在「系统设置 → 隐私与安全」里一次性授予 **辅助功能 + 屏幕录制
  （+ 自动化）**；`daemon install` / `daemon status` 输出授权检查结果和系统设置链接；
  备选是授权固定二进制路径，但 worktree 移动/升级易失效，不如固定 helper 稳。
- 全程用户级，不装 root LaunchDaemon、不要求 sudo。

#### 屏幕锁定 / 睡眠 / caffeinate
- 现有 `run_uitest.sh` 每次 job 自己起 `caffeinate -dims -w $$`，跑测试期间不会自动锁屏；daemon 空闲
  不占 caffeinate。
- 认领前检查屏幕锁定（沿用 `run_uitest.sh` 的 `CGSSessionScreenIsLocked` 检查）：锁屏时留在队列
  `waiting_resource: screen_locked`，不 claim 也不判失败；解锁后自动继续。
- 睡眠唤醒后 launchd daemon 恢复轮询；job 被系统休眠打断由现有超时/中断清理与重启恢复处理。

#### 命令/数据边界
- `submit` **不接受**任意环境变量透传（避免密钥进队列/DB）；worktree 专属配置走该 worktree 的
  `uitest.json` / `uitest.local.json` / `server/.env`；daemon 全局非敏感配置走 `daemon.env`；
- `daemon status` 可显示解析后的 PATH、`daemon.env` 是否存在（不打印值）、前置检查/TCC 结果。

## 3. CLI 规格

新增薄入口 `client/xHelper/scripts/uitest/uitestd`（bash + `python3 -m uitest.drivers.uitestd`）。
所有命令支持 `--json`（脚本用，stdout 只出 JSON）；退出码：

| 退出码 | 含义 |
|---|---|
| 0 | 命令成功；`wait` 时作业 `succeeded` / `skipped` |
| 1 | `wait` 的作业 `failed` / `timeout` |
| 2 | 参数/使用错误（未知 mode、worktree 非法、daemon 未运行等） |
| 3 | 作业 `canceled` / `interrupted`，或 daemon 内部错误 |

### 3.1 `submit`

```bash
uitestd submit --worktree . --fast
uitestd submit --worktree ../xhanHelper-feat --ship --slots 2 --name "feat-x ship"
uitestd submit --worktree . --auto --wait          # nightly 用：执行时按 nightly.decide 解析
uitestd submit --worktree . --deep --wait --json
```

- `--worktree PATH`：必填或默认 `cwd`；解析为 `realpath`，校验目录含 `client/xHelper/scripts/uitest/QUEUE_CONTRACT.json`
  （`contract=1`、`app_id` 在 daemon 支持的 app 白名单内（v1 仅 `xhanHelper`）、`runner` 无 `..` 且文件存在），
  否则退出 2；通过后把 `app_id`/`runner` 快照进 job。
- 模式互斥：`--safe --fast --ship --intrusive --deep --regress --auto` 之一（默认 `safe` 与
  `run_parallel.sh` 对齐）。
- 透传白名单（daemon 用 argv 列表拼命令，不经过 shell）：`--slots N`、`--retry N`、
  `--out-root PATH`、`--keep`、`--timeout SEC`、`--mem-hint-mb N`（只提高资源估计，不提高
  daemon 实际放行的 slot 上限）、`--allow-duplicate`。其它未知参数直接拒绝（防注入/防两边漂移）。
- `resources_json` 默认由 mode 模板生成（§4.8.1）；CLI 不要求提交者手工写资源。
- **queued 去重（§4.9）**：同一个 `(worktree, mode)` 已有 `status='queued'` 的 job 时，默认不新增
  行，直接返回已有 job id 并提示 `deduplicated`（`--json` 带该字段）；`--allow-duplicate` 可强制
  再排一份；`running` 的 job 不参与去重（代码改了可再排一轮）；不同 worktree 或不同 mode 不去重。
- `submit` 前探测 daemon：检查 `daemon` 锁是否被持有 + `daemon_state.pid` 活着；
  **未运行直接退出 2** 并提示 `uitestd daemon install`，不悄悄堆无主队列记录。
- `--wait` 等价于 submit 后立刻 `wait <id>`（打印 id 与最终结果）；不加则打印一行 job id 即返回。
- `auto` 由 daemon 在**轮到该作业执行时**解析：在 `job.worktree` 下调用
  `python3 -m uitest.drivers.nightly decide`；`deep` / `regress` 正常跑，`skip` 直接置
  `skipped`（`job_events` 记原因）。

### 3.2 `status`

```bash
uitestd status                 # daemon 状态 + 队列 + 最近 10 条终态
uitestd status job-... --json
```

输出：daemon 是否运行 / pid / 当前 job / 已运行时长；队列按 FIFO 列出前面还有几个、每个的
worktree basename / mode / name / 等待时长，以及 `waiting_resource` 的数字原因（声明/估计
内存、当前可用、预留、系统档位）；终态列出 rc、耗时、`report` 路径（从 coordinator 日志里
`==> 报告：` 行提取，提取不到留空）。

queued/running job 的资源摘要示例：

```text
J-102  queued  waiting_resource
  est 2.20G (declared template; p90 2.30G from 8 samples @ fast)
  avail 2.80G (mem_free 35% of 8G)   reserve 1.60G (20% RAM)
  系统: green/yellow/red  mem_free=35%  swapout=12/s  load=2.4/8  disk_free=42G
```

### 3.3 `wait`

```bash
uitestd wait job-... [--timeout SEC] [--json]
```

- 每 250ms `SELECT status, rc, report, error FROM jobs WHERE id = ?`；`--timeout` 到了仍是
  queued/running → 退出 124，不取消作业。
- 退出码映射见上；`--json` 输出最终 job 对象（含 `result.report`）。
- `submit --wait` 复用同一实现。

### 3.4 `cancel`

```bash
uitestd cancel job-... [--force]
```

- `queued`：事务内 `UPDATE status='canceled', finished_at=..., rc=143` + event，退出 0。
- `running`：事务内 `UPDATE cancel_requested=1` + event；daemon 0.5s 轮询发现后向子进程组发
  `SIGTERM`，等 15s 仍未退则 `SIGKILL` 整组（`--force` 立即 SIGKILL）；结束后由 daemon 走
  清理钩子（§4.4），状态置 `canceled`。
- 终态 job：幂等提示已结束，退出 0（不报错）；不存在的 id 退出 2。

### 3.5 `daemon`

```bash
uitestd daemon install              # 安装/更新 LaunchAgent 并启动
uitestd daemon uninstall [--force]  # 停止并删除 plist；有 running job 时默认拒绝，--force 先 cancel
uitestd daemon status               # launchd 状态 + daemon_state + 锁是否持有
uitestd serve                       # 内部：前台循环（launchd 或调试手动用）
```

`daemon install`：

- 生成 `~/Library/LaunchAgents/cn.xhan.xhanHelper.uitestd.plist`（Label
  `cn.xhan.xhanHelper.uitestd`，`RunAtLoad=true`，`KeepAlive=true`，`ThrottleInterval=10`，
  `ProcessType=Background`，`LimitLoadToSessionType=Aqua`）；
- plist 带环境白名单（PATH 基线、HOME/USER/TMPDIR、locale），不写任何密钥；
- `ProgramArguments = [<当前 worktree 的 uitestd 绝对路径>, "serve"]`；stdout/stderr 分别落
  `~/Library/Logs/xhanHelper-uitestd.out.log` / `.err.log`；
- 执行 §2.6 的前置检查（PATH 工具、签名身份、Aqua 会话、屏幕锁、磁盘、TCC 探针），缺必需项退出 3；
- 先 `launchctl bootout gui/$UID/<label>`（容忍未加载），再 `launchctl bootstrap gui/$UID <plist>`；
- 打印服务状态和 queue 目录；重复 install 是幂等的（更新指向的 worktree）。

> 已知限制（写入 README）：LaunchAgent 指向**执行 install 时所在 worktree** 的 wrapper/代码。
> worktree 被删或代码升级后需重新 `daemon install`；SQLite schema 带 `user_version`，daemon
> 启动按版本迁移，遇到高于自身支持的版本明确报错拒跑。各作业仍执行各自 `job.worktree` 里的
> 最新 `run_parallel.sh`。

## 4. daemon 生命周期与调度

### 4.1 启动序列

1. `serve` 先拿 `daemon` 锁（`locks.acquire("daemon", timeout=0)`）；拿不到说明已有实例，打日志退出 0
   （launchd 不再重启也无害）。
2. 打开 `queue.db`（`drivers/queue_store.py` 建连接）：设置 `WAL` / `busy_timeout=5000` /
   `synchronous=NORMAL` / `foreign_keys=ON`；读 `PRAGMA user_version`，为 0 时在 `BEGIN IMMEDIATE`
   里建表并置 1；高于代码支持版本直接报错退出（不猜、不误跑）。
3. 写 `daemon_state` 单行（`pid`、`worktree`、`started_at`、`version`、`state='starting'`），
   `current_job=''`。
4. **崩溃恢复**（单事务）：查 `status='running'` 的遗留 job；验证并杀其 pgid（`SIGTERM` → 10s →
   `SIGKILL`，确认该 pgid 仍是 `run_parallel.sh` 进程避免误杀复用的 pid）→ 置 `interrupted`、
   `rc=3`、`error='daemon restarted while job was running'`、写 `job_events`；从
   `run_dir/slugs.json` 做清理。`queued` 行不动。
5. 拿 `gate` 锁：若此时有直接门在跑（例如 install 时正好有 `run_parallel.sh` 在跑），阻塞等待
   （每 10s 打日志，`daemon_state.state='waiting_gate'`），拿到后 `state='idle'` 进入事件循环。
   等待期间 `daemon_state` 已存在且 `daemon` 锁被持有 → `submit`/守卫都认为 daemon 活着。
6. 信号：`SIGTERM`/`SIGINT` 处理器只置 `stopping=True` 并置一个 `threading.Event`；空闲循环
   立即退出；若当前 job 在跑，则等它自然结束（或收到 cancel/超时）后退出并释放两把锁。
   `state='stopping'` 写入 `daemon_state`。launchd 关机强杀时由下次启动做恢复（§4.6）。

### 4.2 事件循环：**v1 就是轮询 SQLite，不做通知/长轮询**

SQLite 没有 NOTIFY；本机个人队列里作业耗时是分钟级，1s 轮询延迟完全可以接受，换来实现简单、
可重放、无丢唤醒。因此 v1 **不加 `SIGUSR1` 唤醒**（若以后要亚秒级响应再加，作为可选优化）。

daemon 单线程、单连接循环（伪代码）：

```python
stop = threading.Event()
while not stopping:
    state("idle")
    job = store.next_queued()                 # SELECT ... WHERE status='queued' ORDER BY created_at, id LIMIT 1
    if job is None:
        stop.wait(1.0)                        # 空闲每 1s 查一次队头；stop.wait 可被 SIGTERM 立即打断
        continue
    cands = store.queued_fifo()               # 严格 FIFO：ORDER BY created_at, id（§4.9）
    if not cands:
        stop.wait(1.0); continue
    job = None
    for cand in cands:
        if needs_user_idle(cand.mode) and hid_idle_seconds() < IDLE_MIN:
            mark_waiting_user(cand)           # 队头/侵入任务被用户在场挡住；不 claim，继续看后面
            continue
        resolved_mode = cand.mode
        if cand.mode == "auto":               # auto 准入前解析：deep/regress 资源模板不同，skip 不占设备
            resolved_mode = resolve_nightly(cand.worktree)
            if resolved_mode == "skip":
                store.finish(cand.id, "skipped", rc=0, error="nightly: skip")
                continue
        decision = load_guard.admit(cand, resolved_mode)  # §4.8.3：系统档位 + est fit → slots/wait
        if not decision.claimable:
            mark_waiting_resource(cand, decision); continue   # 资源类阻塞是全系统性的，后面也不试
        job, job_decision = cand, decision
        break
    if job is None:
        state_waiting(...)                    # waiting_user 或 waiting_resource；job 都保持 queued
        stop.wait(2.0); continue
    claimed = store.claim(job.id, resolved_mode=resolved_mode, decision=job_decision)
                                              # BEGIN IMMEDIATE + UPDATE ... WHERE status='queued' + event
    if not claimed:
        continue
    spawn_and_run(claimed, job_decision.effective_slots)  # 见 §4.3；运行中继续采样、red 可抢占重排（§4.8）
```

轮询频率与职责：

| 时刻 | daemon 在读什么 | 频率 | 说明 |
|---|---|---|---|
| 空闲（无运行中 job） | `SELECT next_queued()`（索引 `(status, created_at, id)`） | 每 **1.0s** | `stop.wait(1.0)`；提交后最坏 ≤1s 被认领 |
| 运行中 | `proc.poll()`（无 DB 查询） | 每 **0.5s**（`proc.wait(timeout=0.5)`/循环） | 退出即立刻感知；内核回收子进程 |
| 运行中 | `SELECT cancel_requested, timeout FROM jobs WHERE id=?` | 每 **0.5s** | 取消请求最坏 0.5s 响应；超时用 `time.monotonic()` 判 |
| 有 queued/running job 时 | `ResourceGuard.sample()`（`memory_pressure -Q` / `vm_stat` / `getloadavg` / 磁盘） | 每 **2.0s**（空闲无队列不采样） | 见 §4.8；采样一次实测约 7ms，负担 <1% 单核 |
| `wait` 客户端 | `SELECT status, rc, report, error …` | 每 **0.25s** | 纯读；WAL 不阻塞写 |
| `status` 客户端 | running / queued / 最近终态 | 按调用一次 | 纯读快照 |

- 所有写操作都走 `queue_store.py`；**事务只包住一次状态转换**（毫秒级），绝不跨 `proc.wait`；
  因此 CLI 的 `submit/cancel/wait` 不会被正在跑的测试卡住。
- 连接设置固定：`isolation_level=None`（显式 `BEGIN IMMEDIATE`/`COMMIT`）、`busy_timeout=5000`；
  CLI 和 daemon 各开各的连接，WAL 下多读一写并发。
- 如果读/写抛 `sqlite3.OperationalError: database is locked` 超时：打日志、`stop.wait(1.0)` 后重试；
  数据库损坏/版本不兼容：写 error 日志并退出非 0，由 launchd 保活（`daemon status` 可见）。
- 如果 `next_queued` 读到队头后 `claim` 失败（例如队头刚好被 `cancel` 成 canceled）：本轮不认领
  别的，下一轮重新查，保证 FIFO 语义不跳队。

### 4.3 作业进程管理（spawn / 监控 / 日志 / rc）

`spawn_and_run(job, effective_slots)` 的精确动作：

1. **模式**：`auto` 已在认领前的准入步骤解析（`cwd=job.worktree`、`PYTHONPATH=<worktree>/client/xHelper/scripts/..`
   下跑 `python3 -m uitest.drivers.nightly decide --json`，10s 超时；`skip` 不 claim 直接置
   `skipped`, `rc=0`, `error=原因`；命令失败/超时 → `failed`, `rc=3`）。spawn 时一律用
   `resolved_mode`（`safe/fast/ship/intrusive/deep/regress`）。
2. **argv 白名单拼装**（不经 shell）：

   ```text
   ["<worktree>/client/xHelper/scripts/uitest/run_parallel.sh", "--<resolved_mode>",
    "--slots", str(effective_slots)?, "--retry", str(retry)?, "--out-root", path?, "--keep"?]
   ```

   `effective_slots` = 用户显式 `--slots`（或按 mode 从 `settings.load` 取默认 `fast_app_slots`/`app_slots`），
   再被 ResourceGuard 的 `admit()` 按系统档位 + 内存 fit 降级（只会降低、不会提高）；事件里记实际使用的 slots。
   coordinator 启动后尽快写 `<run_dir>/plan.json`（真实 slots、safe shard 数、exclusive/api 数），
   daemon 把它作为 job_metrics/event 的一部分，不用于事后再改调度。

   `request_json` 里只保存 submit 时校验过的字段；daemon 不读任意字符串命令。
3. **环境**：`env = os.environ.copy()` + `XHAN_UITEST_QUEUE_JOB=job.id` +
   `XHAN_UITEST_QUEUE_DIR=<state dir>`；`cwd=job.worktree`；`start_new_session=True`（外层
   进程组 `pgid=pid`）；关闭继承的无关 fd（`close_fds=True`）；stdout/stderr 追加/覆盖写
   `logs/<job-id>.log`（覆盖，新 job 新文件）。
4. **记录**：spawn 成功后在短事务写 `jobs.pid/pgid = subprocess.pid`（pgid==pid），
   `job_events(kind='started')`；spawn 抛 `OSError`（脚本没了/权限）→ `failed` + `error`。
5. **监控循环**（同一线程，每 0.5s wake 一次）：

   ```python
   start = time.monotonic()
   deadline = start + timeout          # 优先级：--timeout > 环境变量覆盖 > config.timeout_seconds[mode] > mode 默认（§4.10）
   while True:
       rc = proc.poll()
       if rc is not None:
           break
       if store.cancel_requested(job.id):
           terminate_group(pgid, grace=15.0)   # 见 §4.4
           canceled = True; rc = 143; break
       if time.monotonic() >= deadline:
           terminate_group(pgid, grace=15.0)
           timed_out = True; rc = 1; break
       if load_guard.sample().preempt:         # 连续 red（§4.8）
           terminate_group(pgid, grace=15.0)
           preempted = True; break
       stopping.wait(0.5)              # 等待 0.5s 被 stop 打断时仍继续等当前 job 结束
   ```

   子进程返回负值（被信号杀）时，`rc` 归一化为 `128 + (-rc)`；`canceled`/`timed_out` 的
   `status` 分别固定为 `canceled`/`timeout`，不被子进程数字 rc 覆盖。
6. **收尾**（`preempted` 有单独分支，见 §4.8）：
   - 从 `logs/<job-id>.log` 尾部（最多读 64KB）提取 `==> 运行目录：` / `==> 报告：` 路径；
     提取不到不失败（report 留空，写 `job_events(kind='report_missing')`）；
   - 单事务写 `status`（succeeded/failed/canceled/timeout/interrupted）、`rc`、`finished_at`、
     `run_dir`、`report`、`error`，插 `finished`/`failed`/`canceled`/`timeout` event；
   - 写 `job_metrics` 并重算 profile（§4.8.2）：completed（succeeded/failed）与 **preempted** 写
     `outcome=completed/preempted`（同一 job 的每次 attempt 一行）；canceled/timeout/interrupted 不写；
   - 执行清理钩子（§4.4），失败写 `cleanup_error` event（不改终态，但可见）；
   - 保留裁剪（§4.7）；回到空闲轮询。

### 4.4 取消 / 超时的进程组信号链

作业的进程层级要分清（否则只杀外层会留一堆 pytest/App）：

```text
uitestd serve（daemon，launchd 进程）
└─ 外层 session/pgid P0：run_parallel.sh（bash）└─ coordinator.py（同 pgid P0）
   ├─ worker safe-0：run_uitest.sh（新 session P1）└─ pytest / 自起后端
   ├─ worker safe-1：run_uitest.sh（新 session P2）└─ pytest / 自起后端
   ├─ worker exclusive / api：各自新 session
   └─ 测试 App（由 run_uitest/build_instance 起，可能被 launchd/open 托管，不在 P0/P1）
```

- daemon cancel/timeout 的终止动作：
  1. 向 `-P0` 发 `SIGTERM`（bash + coordinator）；coordinator 新增
     `signal.signal(SIGTERM, lambda *_: sys.exit(143))`，让异常落入现有 `try/finally`：
     `run_pool` 的 `finally` 对每个 worker 调 `_stop` → `_kill_group`（`SIGTERM` → 5s →
     `SIGKILL`，pytest/后端同组）；coordinator 的 `finally` 里 `cleanup(slugs, run_dir)`。
  2. daemon 等 `15s`（覆盖 `_kill_group` 的 5s 上限）；外层仍活则 `SIGKILL` 到 `-P0`。
  3. 无论外层怎么退出，daemon **始终**执行清理钩子：读 `run_dir/slugs.json`（coordinator 在
     provision 前原子写入 `{"base":[...],"slots":[...]}`），**删除 `<run_dir>/slots`**（被克隆的 slot
     App；coordinator 被 SIGKILL 时来不及删），再对每个 slug 调
     `adapter.cleanup_slug(slug)`：按 `--test-instance <slug>` / CEF helper 模式 kill 残留进程并等退出，
     删除数据根、日志根、该 slug 的 CEF 启动克隆与 url_fetcher 临时目录（实例仍活跃则保留克隆）；
     失败写 `cleanup_error` event + `error`（不静默吞）。
- 取消 `queued` 作业不涉及信号：事务内直接 `status='canceled', rc=143, finished_at` + event；
  daemon 永远不会认领它。
- daemon 自身收到 `SIGTERM`（launchctl bootout/关机）时**不**主动取消当前 job：置 stopping、
  等在跑的 job 结束（或 timeout/cancel 条件），然后退出释放锁；若 launchd 随后 SIGKILL，
  下次启动按 §4.6 做恢复清理。

### 4.5 互斥与直接执行守卫

| 场景 | 行为 |
|---|---|
| daemon 运行中跑 `run_parallel.sh --fast ...` | `run_parallel.sh` 顶部守卫：无 `XHAN_UITEST_QUEUE_JOB` 时调 `python3 -m uitest.drivers.uitestd probe`（只读检查 `daemon` flock 是否被持有 + `daemon_state.pid` 活着）→ 退出 0 表示 daemon 活跃，脚本打印提示并退出 2：`uitestd submit --worktree <path> --fast` |
| daemon 运行中跑 `run_uitest.sh --ship/--regress` | 现有 `gate` 锁被 daemon 持有，直接拒绝（复用现有并发守卫路径） |
| daemon 拉起的子进程 | 带 `XHAN_UITEST_QUEUE_JOB`；coordinator 跳过自己的 `gate` acquire（`locks.acquire("gate")`），保留原有所有锁/隔离/清理逻辑 |
| daemon 没装/没跑 | `run_parallel.sh` 行为与现在完全一致：自己拿 `gate` 锁、直接跑 |
| 第二个 daemon（同用户） | `daemon` 锁拿不到直接退出 0 |
| `run_parallel.sh --plan-only` | 不执行、不动设备，守卫放行（仍可随时看计划） |

守卫在任何构建/检查之前（`run_parallel.sh` 最顶部），保证撞车时 0.1s 失败，不白等。
`probe` 只打开锁文件做一次非阻塞 `LOCK_EX` 试探并立即释放，不会抢走 daemon 的锁。

### 4.6 重启恢复（daemon 崩 / Mac 重启）

- daemon 启动时在事务里查 `status='running'` 的 job：
  - 若记录的 `pgid` 还活着：先用 `ps -p <pgid> -o command=` 确认仍是 `run_parallel.sh`（防 pid 复用），
    再 `os.killpg(pgid, SIGTERM)` → 10s → SIGKILL；不匹配只记事件不杀；
  - 状态置 `interrupted`（终态，rc 记 3），`finished_at` 写当前时间，
    `error = "daemon restarted while job was running"`，写 `job_events(interrupted)`；**不自动重排**
    （§4.10：4.1 A，中断要可见；需要再跑由用户重新 submit；`queued` 作业保留继续）
  - 跑一次清理钩子（读 `run_dir/slugs.json`：删 `<run_dir>/slots` + 按 `adapter.cleanup_slug` 清）；
- `queued` 的 job 保留，继续按 FIFO 执行（这就是「持久队列」的来源）；
- `daemon_state` 覆盖为当前进程；没有心跳超时机制——pid 存活 + `daemon` 锁即认为 daemon 活着。
- 若 daemon 在 job spawn 前崩（status 还是 queued）：下次启动正常认领，不丢；
  若在 spawn 后、写 pid/pgid 前崩：状态可能是 running 但 pid 为空 → 标 interrupted 并尽力按
  `run_dir/slugs.json`/测试实例 `slug` 清理。

### 4.7 保留与日志

- 每完成一个 job 后顺手清理：事务内选终态最新 100 条之外的 id，`DELETE FROM jobs`（级联删
  `job_events`/`job_metrics`），再删对应 `logs/<id>.log`；`queued/running` 不参与。
- `daemon_events` 单独保留最近 200 条（不随 job 裁剪）；`resource_profiles` 独立保留（§4.8.2）。
- launchd 的 daemon stdout/stderr 日志由 `uitestd` wrapper 在 `exec serve` 前按大小轮转（>5MB：拷贝到 `.1` 后截断原文件，保持 launchd fd 的 inode 不变）。
- daemon 自身日志走 launchd 的 stdout/err（`~/Library/Logs/xhanHelper-uitestd.*.log`）；
  单 job 的 coordinator 日志在 `logs/<job-id>.log`；完整 pytest 报告仍在各 worktree 的
  `run_dir/report.html`。

### 4.8 系统负载与 job 资源模型（ResourceGuard + history profile）

**为什么不能只限制任务数 / 只看系统红绿灯**：B12 已经把外层 gate 串行（最多 2 个 App slot），
但用户在电脑上开 Xcode/浏览器/IDE 会额外吃内存和 CPU；而不同 mode/worktree 的 job 峰值也不同
（fast 2 slots 与 regress + exclusive + api 不是一个量级）。所以资源分三层：

1. **job 声明**：submit 时按 mode 模板写 `resources_json`，特殊 job 可 `--slots` / `--mem-hint-mb` 覆盖；
2. **历史实测估计**：daemon 采样每个 job 的真实峰值，写 `job_metrics` + 重算 `resource_profiles`；
   准入估值取 `max(声明值, 历史 p90)`；
3. **实时保护**：ResourceGuard 采样系统内存/swap/load/磁盘，认领前做 fit 检查，运行中连续 red 抢占重排。

#### 4.8.1 job 资源声明（mode 模板 + 可选 hint）

`jobs.resources_json`（提交时由 CLI 填好；非法值拒绝退出 2）：

```json
{
  "slots": 2,
  "fixed_mem_mb": 900,
  "slot_mem_mb": 650,
  "needs_exclusive_input": false,
  "build": true,
  "mem_hint_mb": null
}
```

默认模板（**经验初值**，先放进 `uitest.json` 的 `resource_profiles`，真机几轮后校准）：

| mode | slots | fixed_mem_mb | slot_mem_mb | 估算公式示例 | 特征 |
|---|---:|---:|---:|---|---|
| `safe` / `fast` | 2 | 900 | 650 | 2 slots = 2200MB；1 slot = 1550MB | build + safe slots |
| `ship` / `regress` | 2 | 1100 | 650 | 2 slots = 2400MB | build + safe + exclusive + api |
| `intrusive` / `deep` | 1 | 1000 | 700 | 1 slot = 1700MB | build + exclusive |

- 估算公式：`est_mem_mb(slots) = fixed_mem_mb + slot_mem_mb * slots`。
- 提交者可 `--mem-hint-mb N` 提高估计（例如该分支新增大数据用例）；hint 只会让估计变大、不会
  把历史 p90 压低。`--slots 1` 可主动降并发；`needs_exclusive_input` / `build` 来自 mode，
  不开放随意伪造（将来若按测试标记变化，由 coordinator 的 `plan.json` 校准）。
- daemon 只信 mode 模板 + profile + 用户显式 hint；不从 worktree 代码里读资源声明，避免调度器
  与任意分支耦合。

#### 4.8.2 历史实测：`job_metrics` 与 `resource_profiles`

- **采样**：daemon 运行 job 时每 2.0s 采一次：
  - 本 job 进程树 RSS：由外层 `pgid` + 后代 pid（`ps -axo pid=,ppid=,pgid=,rss=`）求和；
  - 测试 App 进程 RSS：按 `<run_dir>/slugs.json` 里的 slug 匹配命令行 `--test-instance <slug>`
    （App 可能被 launchd/`open -n` 托管，不在外层进程树里）；
  - 同时记录系统 `mem_free_pct`、`swapout_rate`、`load1`、`effective_slots`、`wall_seconds`。
  - RSS 峰值只有一个采样周期内的误差，只用于**容量估计**，不用于告警/计费；读不到某个进程记 warning 后继续。
- **回填（每次 attempt 一行 `job_metrics`）**：
  - `outcome='completed'`：succeeded / failed，写真实峰值；
  - `outcome='preempted'`：被 ResourceGuard 抢占，**也写已观测到的峰值**（视作本次下界；
    不能因“没跑完”就完全不留痕迹，否则下次还会按旧账盲目重试）；`attempt` 记本次序号；
  - canceled / timeout / interrupted（用户取消、超时、daemon 重启）不写 metrics，避免污染估计。
- **profile 重算**：按最近 N=10 条 `outcome='completed'` 算 `peak_mem_p90_mb`；另取**最近 3 条
  `completed`/`preempted` 的 `peak_mem_mb` 最大值**存 `recent_peak_mb`（单条新高会立刻反映，
  旧尖峰在 3 次正常跑后滚出窗口）；写两条 key：
  - `<app_id>:mode:<resolved_mode>`（该 app 全 worktree 聚合，冷启动 fallback）
  - `<app_id>:<worktree_hash>:<resolved_mode>`（该 worktree 专属，样本 ≥3 时优先）
  profile 独立于 job 保留裁剪存在（`jobs`/`job_metrics` 裁剪不影响已物化的 profile 行）。
- **估值**：
  ```
  template = resources_json.fixed_mem_mb + slot_mem_mb * candidate_slots
  profile_p90 = profile.peak_mem_p90_mb（按 fallback 顺序：worktree+mode ≥3 → mode ≥3 → 0）
  recent_peak = profile.recent_peak_mb（最近 3 次 completed/preempted 的最大观测峰值）
  est(candidate_slots) = max(template, 缩放后的 profile_p90, 缩放后的 recent_peak, mem_hint_mb)
  ```
  说明：profile 记录的是该 job 在**实际 effective_slots** 下的峰值；若与 candidate slots 不同，
  按 `fixed + slot_mem * candidate_slots` 缩放后再比较取大。**不单用 p90**：10 个样本里混进
  1 个新高时 p90 可能被旧样本压住，`recent_peak_mb` 让一次变重后的下一次准入立刻抬高
  （等待或降到 1 slot）；被抢占的 attempt 也通过 `recent_peak_mb` 立刻反馈到下一次。

#### 4.8.3 认领前准入（系统档位 + 内存 fit）

**系统档位**（硬性安全线，阈值可配置；迟滞升立即/降需连续 3 次绿采样约 6s）：

| 档位 | 条件（任一） | 行为 |
|---|---|---|
| **green** | `mem_free_pct ≥ 25%` 且 `swapout_rate ≤ 20/s` 且 `load1/cores < 0.8` 且磁盘 ≥ 15G | 候选 slots = 请求 slots |
| **yellow** | `mem_free_pct 15–25%` 或 `swapout_rate 20–100/s` 或 `load1/cores 0.8–1.5` | 候选 slots 封顶 1 |
| **red** | `mem_free_pct < 15%` **持续 2 次采样（4s）** 或 `swapout_rate > 100/s` 持续 2 次；**或极端单次触发**：`mem_free_pct < 8%` 或 `swapout_rate > 300/s` 单次采样 | 不认领（`waiting_resource`）；运行中则抢占（§4.8.4）；极端单次触发不等 4s，缩短失控分配窗口 |
| **disk block** | `disk_free_gb < 15` | 不认领（`waiting_resource: disk`），清理后自动继续 |
| **load block** | `load1/cores ≥ 1.5` 持续 30s（仅认领前） | 不认领（`waiting_resource: load`）；运行中不因 load 抢占（测试自身会拉高 load） |

**构建期放宽（2026-12-19）**：8GB 机器上 Swift 编译本身会制造 `swapout` 尖峰（实测单次 >4000 pages/s）。
daemon 以 job 日志出现 worker `开跑（` 标记作为构建期结束；此前（构建/准备阶段）忽略 `swapout_*`
与低内存持续累计，**仅 `mem_free_pct < mem_critical_pct`（默认 8%）极端不足判 red**；worker 开跑后
恢复上表全部阈值。构建并发由 `build_instance.sh` 加 `xcodebuild -jobs` 上限（≤12GB 机器并发减半，
`XHAN_UITEST_XCODE_JOBS` 可覆盖）。

**内存 fit**（候选 slots 从 1 开始逐步试）：

```
avail_mb   = total_ram_mb * mem_free_pct / 100     # memory_pressure -Q 的免费百分比
reserve_mb = max(1024, total_ram_mb * 0.20)        # 给系统和用户留的余量（8G → 1.6G）
candidates = [请求 slots]（yellow 时先降到 1；[1] 也为候选）
for slots in candidates（从大到小）:
    need = est_mem_mb(slots) + reserve_mb
    if avail_mb >= need: → effective_slots = slots，claimable = true，break
否则：claimable = false，waiting_resource: memory（status 写 need/avail/reserve/档位）
```

- **认领前**：head queued 但不可认领时**不 claim**，job 保持 `queued`、`created_at` 不变；
  `daemon_state.state='waiting_resource'` + `resource_json` 存快照；每次档位/数值变化写日志，
  不往 `job_events` 刷屏（进入等待时写一次 `resource_deferred` 事件）。队列等待不计入 job 超时。
- **可认领时**：`store.claim(..., effective_slots)` 写 `started_at/resolved_mode` 与
  `job_events(claimed, message="slots=1 est=1.55G avail=2.8G reserve=1.6G")`；`status` 的 queued
  行也能显示当前估值与等待原因。
- **指标来源**（macOS 自带命令，无第三方依赖；空闲无队列不采样）：

| 指标 | 来源 | 备注 |
|---|---|---|
| `mem_free_pct` | `/usr/bin/memory_pressure -Q`（实测 7ms） | 主判据；输出解析失败按未知指标降级 |
| `swapout_rate` | `vm_stat` 的 `Swapouts` 两次差值 / 秒 | **不用 swap used 比例**（历史残留，本机 1.4G/2G 但内存正常） |
| `load1/cores` | `os.getloadavg()[0] / os.cpu_count()` | 只用于认领前限流 |
| `disk_free_gb` | `shutil.disk_usage("/System/Volumes/Data")` | 与现有 15G 门槛一致 |

每 2s 采样一次（仅在有 queued/running job 时），平均开销 <1% 单核；`memory_pressure -Q`
失败记 warning 并按未知指标忽略（全部读不到时按 green 放行但写 `job_events(load_unknown)`）。

#### 4.8.4 运行中 red：抢占重排

1. daemon 用 §4.4 信号链收掉当前 job 的进程组与测试实例（不标 failed/canceled）：`terminate_group`
   先按 `ps` 进程树快照 pgid 与全部子孙再 SIGTERM，宽限后对仍存活的整棵树 SIGKILL（覆盖用
   `start_new_session` 改了 pgid/session 的 `swift-frontend` 等孤儿）；
2. 写一行 `job_metrics(outcome='preempted', attempt=当前 attempts+1, peak_mem_mb=已观测峰值, …)`，
   并重算 profile（`recent_peak_mb` 立刻抬高）；
3. 单事务 `UPDATE jobs SET status='queued', attempts=attempts+1, started_at=NULL, pid=NULL,
   pgid=NULL, finished_at=NULL, error='preempted: <原因>' WHERE id=?`，写
   `job_events(preempted_resource)`（带指标快照）；原因由 `resource_guard.pressure_reason` 写明
   真实触发阈值与当前 `mem_free/swapout/load` 样本（构建期缩略为 `mem_free < 8%`），不再只写
   `mem_free=xx%`；`created_at` 不变 → 仍是队头；
4. 回到认领前准入等恢复：green 用请求 slots，yellow 或内存紧张用 1 slot 重试；
   下一次 `est_mem` 取 `max(模板, p90, recent_peak, hint)`，不会再按旧账盲目重试；
5. `attempts >= 3`（`XHAN_UITEST_QUEUE_MAX_ATTEMPTS` 可调）仍无法完成 → 终态 `failed`、
   `rc=3`、`error='resource_preempted x3: ...'`，避免无限重跑。

#### 4.8.5 用户活动与配置

- **用户活动**：安全档（fast/safe）后台可跑，不要求用户离开；用户开重任务导致内存/swap 进入
  yellow/red 时自动降 slot 或等待/抢占让路。侵入档（exclusive）仍由现有 `HIDIdleTime` 守卫：
  开跑前等空闲 5s、用户回来暂停并等空闲重跑同一条；ResourceGuard 是叠加的内存/CPU 保护。
- **coordinator 回报**：`<run_dir>/plan.json`（与 `slugs.json` 同时机写入，provision 前）记录
  `{"slots": effective_slots, "safe_shards": 2, "safe_cases": 224, "exclusive_cases": 0,
  "api_cases": 8, "nodeids": 234}`；daemon 记入 job metrics/events。v1 先整 job 峰值；以后要更细
  可按 phase（build/safe/exclusive/api）在 coordinator 写 `phase_events.jsonl` 再升级 profile。
- **可配置/关闭**：`uitest.local.json` / `uitest.json` 的 `resource_guard` 块（或环境变量
  `XHAN_UITEST_LOAD_GUARD=0` 关闭）：`mem_green_pct`(25)、`mem_red_pct`(15)、
  `swapout_yellow`(20)、`swapout_red`(100)、`mem_critical_pct`(8)、`swapout_critical`(300)、
  `load_yellow`(0.8)、`load_admit_block`(1.5)、`reserve`(20% RAM, min 1024MB)、`max_attempts`(3)、
  `sample_interval`(2s)、mode 模板 `fixed_mem_mb`/`slot_mem_mb`。阈值是经验初值，真机跑几轮
  fast/ship 后按 8GB 实测调。
- **失败/读不到指标**：任一命令失败/超时（5s）只记 warning 并按该指标未知忽略，不让 daemon 崩；
  如果全部指标都读不到，按 green 继续但写事件（可见、不静默）。

### 4.9 调度策略与公平性（2026-12-15 已拍）

**默认严格 FIFO**：`ORDER BY created_at, id`，不按 worktree 轮流、不抢占、无 fast 快车道；
排在前面的 job 永远先于后面的 job（除下面唯一的 `waiting_user` 例外）。

#### 4.9.1 queued 去重（3.2 A）
- `submit` 在 `BEGIN IMMEDIATE` 里先查 `SELECT id FROM jobs WHERE worktree=? AND mode=?
  AND status='queued' ORDER BY created_at, id LIMIT 1`：
  - 命中 → **不 INSERT**，直接返回已有 job id；输出/`--json` 标 `deduplicated: true`，退出码 0；
  - 命中且带 `--allow-duplicate` → 正常 INSERT 新 job（强制再排一份）；
  - `running` 的 job 不参与去重（同一 worktree 代码改了可以再排一轮，等前面跑完）；不同 worktree
    或不同 mode 互不影响；`--auto` 与其他 mode 按原始 `mode` 字符串区分。

#### 4.9.2 用户在场策略（3.3 A）
- 不新增整单 `requires_idle` 拦截：`ship/regress` 照常认领，先跑 safe 分片（后台、不碰鼠标），
  再 exclusive drain；exclusive 里的侵入用例继续走现有 `HIDIdleTime` 守卫（等空闲/暂停重跑/跳过）。
- ResourceGuard 叠加保护内存/CPU；用户在场不构成全局禁止条件。

#### 4.9.3 唯一例外：`waiting_user` 队头可被非侵入任务越过
- `needs_user_idle(mode)`：`intrusive` = true、`deep` = true；`safe/fast/ship/regress` 在**队头认领阶段**
  为 false（它们能先跑非侵入部分；内部 exclusive 的 idle 守卫不变）。
- 调度器按 FIFO 扫描 queued 列表：
  1. 候选需要用户空闲且 `HIDIdleTime < 5s`（`IDLE_MIN`，读不到 idle 时记 warning 并按现有 conftest
     约定放行，避免饿死）→ 该候选标 `waiting_user`，**不 claim**，继续看后面的候选；
  2. 后续候选不要求用户空闲（通常是其他 worktree 的 `fast/safe/ship/regress`）且通过 ResourceGuard
     准入 → 可以 claim 执行；
  3. 用户离开（idle ≥5s）后队头候选恢复 eligible；当前正在跑的非侵入 job 跑完后，下一轮从队头
     重新扫描，**原队头优先**（不会因为被越过过就丢位置；也不会被连续提交的 fast 饿死）。
- **例外边界**：
  - ResourceGuard red / 磁盘不足 / load block 是系统级阻塞 → 整个队列等待，不做越过；
  - 屏幕锁定（`screen_locked`）对所有 UI 作业都是阻塞 → 全部等待；
  - 越过只改变「谁先占设备」，不改 job 顺序/`created_at`；`waiting_user` 等待不计入 job 超时；
  - `status` 显示 `J-xxx queued waiting_user (idle 3s < 5s)`；进入等待写一次 `job_events`/日志，
    不每 2s 刷屏；`daemon_state.state='waiting_user'` 时 `resource_json` 带原因。
- **已知边界（v1 不改）**：`--ship/--regress` 跑到 exclusive 阶段时用户回来，现有 conftest 的
  暂停/等待逻辑仍占着 gate（最长 2h），期间队列被堵；`--deep` 的 15 条 slow 非侵入与 29 条
  intrusive 仍打包在一个 exclusive 作业里（整单 `deep` 按 needs_user_idle 等空闲）。以后有痛点
  再把 exclusive 段拆成可释放设备的独立阶段 / 把 deep 的 slow 先单独跑。

### 4.10 失败与重试语义（2026-12-15 已拍）

#### 4.10.1 中断不自动重跑（4.1 A）
- daemon 崩溃/重启/关机导致正在跑的 job 被终止 → 恢复逻辑标 `interrupted`（rc=3，终态），
  **不自动重排**；`queued` 的 job 保留继续按 FIFO 执行。
- 之后需要再跑：用户/agent 重新 `submit`；以后若确有无值守需求可另加 `--retry-on-interrupt`（v1 不做）。

#### 4.10.2 按 mode 的作业超时上限（4.2 已拍：4h 太长，按 mode 收紧）

| mode | 正常耗时 | 队列层超时上限（秒） |
|---|---:|---:|
| `safe` / `fast` | ~6m | **1800**（30 分钟） |
| `ship` | ~8–10m | **3600**（1 小时） |
| `intrusive` | ~15m | **3600**（1 小时） |
| `deep` | ~16–17m（可能等/暂停用户回来，最长 2h） | **14400**（4 小时） |
| `regress` | ~20–25m（同上） | **14400**（4 小时） |

- 实现在 `<config>.timeout_seconds`（见 §4.11 配置边界，可改）；单 job `submit --timeout SEC` 覆盖；
  环境变量 `XHAN_UITEST_QUEUE_TIMEOUT` 作为测试/临时覆盖；优先级：`--timeout` > 环境变量 >
  `config.timeout_seconds[mode]` > 上表内置默认。
- 超时从 **claim/`started_at`** 起算；`waiting_user` / `waiting_resource` 排队等待不计入；
  job 内部 exclusive 等用户空闲/暂停仍计入（所以 deep/regress 留 4h）。
- 超时到达走 §4.4 信号链杀进程组 + 清理，终态 `timeout`、`rc=1`（`wait` 退出 1）。

#### 4.10.3 其余规则（4.3 ok）
- **队列层不自动重跑测试失败的 job**：失败重跑只在 coordinator 内部按 `retry_failed` 做一次，
  首跑失败 + 重跑通过仍记 `flaky` 算红（门保持红）；构建失败/测试红/取消/超时/中断都不自动重排。
- 资源抢占重排是唯一自动重排路径（`attempts` 上限默认 3，到顶 `failed rc=3`，§4.8.4）。
- 取消/超时清理失败记录 `cleanup_error` event + `error`，**不改终态、不自动二次重试清理**；
  下一个 job 开始前可顺手清理自己的 slot，不跨 job 抢清。
- `wait` 退出码保持：成功/跳过 0、失败/超时 1、取消/中断 3、等待超时 124。
- 终态 rc 约定：succeeded 0；failed 归一化子进程 rc（被信号杀为 128+sig）；timeout 1；canceled 143；
  interrupted 3；skipped 0。

### 4.11 配置边界与升级（2026-12-15 已拍）

#### 4.11.1 配置分两层（都无密钥；密钥仍只在 worktree `server/.env`/Keychain）

**A. daemon 全局配置** `~/Library/Application Support/xhanHelper-uitest/config.json`（`version` 字段，
新建写完整默认；v1 只启用 `apps.xhanHelper`，但结构按 app 分组，以后加 sibling 即可）：

```json
{
  "version": 1,
  "queue": {
    "poll_idle_s": 1.0, "poll_running_s": 0.5,
    "keep_jobs": 100, "keep_profile_samples": 10, "recent_peak_count": 3
  },
  "apps": {
    "xhanHelper": {
      "timeouts": { "safe": 1800, "fast": 1800, "ship": 3600, "intrusive": 3600, "deep": 14400, "regress": 14400 },
      "resource_guard": {
        "mem_green_pct": 25, "mem_red_pct": 15, "mem_critical_pct": 8,
        "swapout_yellow": 20, "swapout_red": 100, "swapout_critical": 300,
        "load_yellow": 0.8, "load_admit_block": 1.5,
        "reserve_pct": 20, "reserve_min_mb": 1024,
        "sample_interval": 2.0, "max_attempts": 3,
        "mode_templates": {
          "fast": {"slots": 2, "fixed_mem_mb": 900, "slot_mem_mb": 650},
          "ship": {"slots": 2, "fixed_mem_mb": 1100, "slot_mem_mb": 650},
          "intrusive": {"slots": 1, "fixed_mem_mb": 1000, "slot_mem_mb": 700}
        }
      }
    }
  }
}
```

- `queue` 是设备/队列级共享配置；`apps.<app_id>` 是该 app 专属的超时/资源模板；配置结构支持多块，
  但 v1 的 app 白名单只有 `xhanHelper`（按 §2.6），其它 app 的 manifest 会被 submit 拒绝，配置结构
  无需迁移即可扩。
- **读取/校验**：daemon 启动时读；缺 key 用内置默认补齐；未知 key warning；类型/范围非法报错
  （启动失败，或 reload 拒绝并保留旧配置）；`daemon install` 先校验一遍。
- **热更新**：`uitestd daemon reload`（或 SIGHUP）重读 `config.json`，新值用于下一次认领/裁剪/保留，
  不改正在跑的 job；daemon 代码更新仍需重启（§4.11.2）。`daemon status` 显示 config 路径/版本/
  最近 reload 结果/错误。
- **优先级**（全局配置）：`submit --timeout`（单 job）> 环境变量覆盖（仅测试/运维）>
  `config.json` > 内置默认。worktree `uitest.local.json` 不能覆盖全局负载阈值/超时。
- `daemon.env` 仍只管进程环境（PATH/代理/`DEVELOPER_DIR`），不参与调度/超时/资源阈值；拒绝密钥键。

**B. worktree 执行配置** `client/xHelper/scripts/uitest/uitest.json`（入库）+ `uitest.local.json`（忽略）：
- 现有 `app_slots` / `fast_app_slots` / `retry_failed` 等测试执行参数仍归 worktree；
- **`submit` 时快照**：`submit` 用现有 `settings.load` 解析 worktree 配置，把 `slots` / `retry_failed`
  写进 job 的 `resources_json.slots` / `request_json.retry`；daemon 认领后用 `--slots <effective>` /
  `--retry <snapshot>` 传给 `run_parallel.sh`（只降不升；`effective_slots` 受 ResourceGuard 约束）。
  排队期间改 `uitest.json` 不影响本单旋钮；测试代码/nodeids 仍按执行时该 worktree 当前代码读。
- worktree 自身优先级不变：CLI `--slots/--retry` > `uitest.local.json` > `uitest.json` > 内置默认。

#### 4.11.2 升级 / 兼容 / 回滚

- **daemon 代码升级**：从主 worktree `uitestd daemon install` 重新生成 plist 并重启；**有 running job 时
  默认拒绝**（`--force` 才先 cancel 再重启）；queued 作业保留，重启后继续。`daemon status` 显示加载的
  daemon 代码版本/commit、plist 路径、config/前置检查/TCC 摘要。
- **SQLite 迁移**：启动读 `PRAGMA user_version`：
  - 相同 → 直接运行；
  - 较低 → 先用 SQLite backup API 备份 `queue.db` 到 `queue.db.bak-<old>-<timestamp>`，再在
    `BEGIN IMMEDIATE` 单事务里顺序迁移并写新 `user_version`；迁移失败事务回滚、退出非 0、日志给备份路径；
    迁移成功后只保留最近 3 份 `.bak-*`（daemon 负责删旧的）；
  - 较高（旧 daemon 遇新库）→ 明确报错拒跑，不猜不降级。
  - 迁移只加表/列/默认值；旧 `queued/running` 行保留，缺新字段的值在启动/认领时补默认
    （如旧行 `resources_json='{}'` 用 mode 模板补算、`attempts` 视 0）。降级需手工用备份恢复（写进 README）。
- **worktree 兼容**：B12 改了 `run_parallel.sh`/`coordinator.py`（守卫、跳过 gate、写 `slugs.json`/
  `plan.json`、SIGTERM 清理）。旧分支 worktree 没有这些改动，直接 submit 会因旧 coordinator 抢 gate
  而失败。新增纯文件清单 `client/xHelper/scripts/uitest/QUEUE_CONTRACT.json`：

  ```json
  {
    "contract": 1,
    "app_id": "xhanHelper",
    "runner": "client/xHelper/scripts/uitest/run_parallel.sh"
  }
  ```

  `submit` 读取该 JSON（不执行 worktree 代码）：校验 `contract == 1`、`app_id` 在 daemon 支持的
  app 白名单内（v1 仅 `xhanHelper`）、`runner` 是无 `..` 的相对路径且文件存在；通过后把
  `app_id`/`runner` 快照进 job。缺失/版本不符/未支持 app → 退出 2 并给出明确提示（旧 worktree
  提示「该 worktree 代码不支持 B12 队列，请先合并 main」）。daemon 用 `<worktree>/<runner>`
  spawn，不再把 xhanHelper runner 路径写死在调度器里。
- **卸载 / 回滚**：
  - `daemon uninstall`：停止服务、删 plist，**默认保留 `queue.db`/日志/`config.json`/`daemon.env`**；
    重新 install 可继续跑 queued。显式 `--purge` 才删状态目录（有 running job 需先 stop/cancel）。
  - 卸载后 `gate` 锁自动释放，`run_parallel.sh` 直接跑恢复原行为；队列数据仍在，`status` 仍可看历史。
  - 回滚：停 daemon → 如需降 schema 用 `queue.db.bak-*` 恢复 → 切回旧代码再 install；README 写清步骤。

#### 4.11.3 现在已预留的最小多 app 接缝（其他 app 仍拒绝 submit）
为了以后接入其他 app 不用重做 schema/配置，现在做三件几乎零成本的事：
1. **配置按 app 分组**（§4.11.1）：`apps.<app_id>` 放超时/资源模板；daemon 结构性支持多块，
   但 v1 的 app 白名单只有 `xhanHelper`。
2. **数据库按 app 分列**：`jobs.app_id`（默认 `xhanHelper`）+ `jobs.runner`（默认 xhanHelper 路径）；
   `resource_profiles.profile_key` 统一带 app 前缀（`xhanHelper:mode:fast` /
   `xhanHelper:<worktree_hash>:fast`）；`job_metrics` 通过 `jobs.app_id` 关联。
3. **worktree 清单 JSON**（`QUEUE_CONTRACT.json`）：`contract/app_id/runner` 不再是 xhanHelper 专用
   纯数字；`submit` 通用读取并快照 `app_id`/`runner`，daemon 用 `<worktree>/<runner>` 启动。

**仍然 xhanHelper 专用、接入新 app 时要补的**：daemon 的清理钩子（当前调 xhanHelper 的
`adapter.cleanup_slug`）、报告布局/汇总、`daemon install` 前置检查与 TCC 权限（不同 app 可能不同）、
app 专属 mode/超时/模板校验、官方 `supported_apps` 白名单放开。调度器/队列/资源模型/筛选/取消/
恢复本身不需要改——新增 app 只需加 manifest + `apps.<id>` 配置块 + 对应 adapter 并放进白名单。

### 4.12 可观测性与 UX（2026-12-15 已拍）

#### 4.12.1 数据分工：SQLite 存结构化状态，文件存原始日志与报告

| 数据 | 位置 | 内容 / 用途 | 保留 |
|---|---|---|---|
| `jobs` | SQLite | 源真相：状态、worktree、app_id/runner、mode、时间戳、pid/pgid、rc、report/run_dir 路径、error、attempts | 终态最近 100 条 |
| `job_events` | SQLite | 小事件流：submitted/waiting_*/attempt_started/claimed/finished/preempted/timeout/canceled/interrupted/cleanup_error/killed_by_signal/report_missing… | 随 job 级联删 |
| `job_metrics` | SQLite | 每次 attempt 峰值内存/最低内存%/swapout/load/slots/耗时 | 随 job 级联删（profile 独立保留） |
| `daemon_state` | SQLite | 单行：pid、state、current_job、resource_json、`updated_at` 心跳、`shutdown_clean` | 覆盖写 |
| `daemon_events` | SQLite | daemon 级事件：start/clean_stop/unclean_exit/daemon_error/migration/config_reload_error/preflight_error… | 最近 200 条 |
| `logs/<job-id>.log` | **文件** | daemon attempt 标记 + 子进程原始 stdout/stderr（coordinator/pytest/构建） | 随 job 保留/删除；0600 |
| run_dir：`report.html`/JUnit/`gate.json`/截图/AX 树 | **文件**（各 worktree `.opencode/html/uitest-p0b/<run>/`，`latest` 软链指向最新） | pytest 详细结果与证据；DB 只存 report 路径 | `clean.py` 每 worktree 留最新 1 份（见 §4.13） |
| daemon stdout/stderr | **文件**（`~/Library/Logs/xhanHelper-uitestd.{out,err}.log`） | Python traceback、启动/致命错误 | wrapper 在 `exec serve` 前按大小轮转：>5MB 时拷贝到 `.1` 后截断原文件（保持 launchd 打开的 fd inode 不变） |

原则：SQLite 不存长文本日志；文件不做状态源（`status/wait` 只读 DB）；job 行裁剪时同步删
`logs/<id>.log`，`job_events`/`job_metrics` 级联删；`daemon_events` 按 200 条裁剪。

#### 4.12.2 CLI：status / logs / report / wait

**`status [JOB_ID] [--history N] [--json]`**（默认最近 10 条终态，N≤100）：

```text
daemon: running  pid=12345  state=idle  code=feat/uitest@f1df0a53
config: v1 ok   TCC: ok   preflight: ok   last_unclean_exit: none
queue:
  J-102  queued  waiting_user (idle 3s < 5s)   2m ago   fast @ feat-a
  J-103  queued  (前面 1 个)                    1m ago   ship @ feat-b
recent:
  J-101  succeeded  6m12s  fast @ main   report=.../report.html
  J-099  failed     1m03s  fast @ feat-a  rc=1  error=build failed  report=...
```

- 单 job：状态/worktree/mode/耗时、`resources_json` 声明 + estimate/avail/reserve、最近 events、`rc`/`error`、report 路径；
- `was_unclean_exit`/`last_unclean_exit` 来自 `daemon_events`；`cleanup_error` 计数/摘要显式展示；
- `--json` 输出结构化对象（daemon/queue/recent/job+events）。

**`logs <JOB_ID> [--tail N] [--follow]`**：
- 读 `logs/<job-id>.log`；`--follow` 持续跟到终态（看到终态标记后退出；Ctrl-C 只退出跟随，不 cancel job）；
- queued 时提示「还没有日志；当前等待原因：…」；不存在 id 退出 2；
- 多次 attempt 追加在同一文件，daemon 在 spawn 前写 `=== attempt N === started ...`、exit 后写
  `=== attempt N === finished rc=... / preempted ...`；`logs --follow` 跨 attempt 连续看。

**`report <JOB_ID> [--open]`**：
- 打印 `jobs.report` 路径；queued/running/尚无 report 时说明原因退出 1；路径不存在提示 `report_missing`；
- `--open` 用 macOS `open` 打开 report.html（只在本机；不聚合报告）。

**`wait --json`**：输出完整 job + result（status/rc/report/error）；退出码保持 0/1/3/124。
**v1 不做**：系统通知、统计/图表看板、Web UI、报告服务；`job_metrics` 留在 DB 供以后 `uitestd stats` 再用。

#### 4.12.3 异常崩溃怎么发现、怎么报告

1. **job 子进程崩溃 / 被信号杀（daemon 正常）**：
   - `proc.poll()/wait` 返回负值 → `rc = 128 + sig`；`job_events(killed_by_signal, "SIGKILL(9)")`、
     `jobs.error` 写摘要；若最后一个 2s 资源样本接近 red（mem_free <15% / swapout 高），
     error 加一句「可能被系统内存压力终止（last sample mem_free=4%）」，不硬说是 OOM；
   - stdout/stderr 直接写 log 文件（**不经内存 pipe**）→ daemon 崩或子进程崩，崩溃前输出仍在
     `logs/<id>.log` 可查；
   - 子进程 Python traceback/构建错误走正常 rc 非 0 + 日志 + report。
2. **daemon 自身崩溃 / kill -9 / 断电 / 重启**：
   - `daemon_state.updated_at` 每 5s 心跳更新；正常 `SIGTERM` 退出时写 `shutdown_clean=1` + `clean_stop`；
   - 下次启动发现上次未干净退出（`shutdown_clean=0` 或 UI 状态 `running` 残留）：
     - 写 `daemon_events(unclean_exit, prev_pid, last_heartbeat, current_job)`；
     - 恢复 `running` job：验证 pgid 仍是 `run_parallel.sh` 后杀组 → 标 `interrupted`（rc=3，
       `error="daemon restarted while job was running"`，记 prev pid / last heartbeat），
       `job_events(interrupted, cause=daemon_restart)`，清理 `slugs.json`；
     - `daemon status` / `status` 显示 last unclean exit；
   - daemon 顶层 `try/except` 捕获未处理异常：traceback 写 daemon 日志 + `daemon_events(daemon_error)`；
   - **局限（如实记录）**：断电/SIGKILL/内核 bug 无法知道精确根因，只能报告「未干净退出 + 最后心跳 +
     当前 job + 最后日志/launchd stderr」；若是 OOM 杀 daemon 也归入此类，最后资源快照作参考。
3. **其它异常**：
   - report 缺失/损坏 → `job_events(report_missing)`，`report` 命令提示；
   - cleanup 失败 → `cleanup_error` + error，不改终态；
   - SQLite 打开/迁移失败 → daemon 日志 + 非 0 退出 + 备份路径 `queue.db.bak-*` 可见；
   - 配置 reload 失败 → `daemon_events(config_reload_error)`，保留旧配置继续。

#### 4.12.4 job 自己的日志与框架可观测性的关系（黑盒边界）

```text
job（coordinator / pytest / 后端）
  ├─ stdout / stderr ─────────────▶ logs/<job-id>.log（原始日志，文件；框架不解析/不二次加工）
  ├─ run_dir/plan.json、slugs.json ─▶ daemon 只读这两个小 JSON（计划/清理/指标）
  ├─ run_dir/gate.json、JUnit、report.html、截图、AX 树
  │                                  ─▶ 留在 worktree 报告目录（DB 只存 report 路径）
  └─ 退出码 / signal ─────────────▶ daemon 写 jobs + job_events（框架事实）
daemon / ResourceGuard
  └─ 生命周期、采样、崩溃恢复、资源准入 ─▶ queue.db（结构化状态/事件/指标）
```

- **job 不直接写 `queue.db`**（唯一写者是 daemon/CLI：submit/cancel），不提供日志表写口子；
  job 通过退出码/signal、stdout/stderr、约定文件表达自己。
- **job 自定义日志**：任何 `print`/logger → stdout/stderr → `logs/<job-id>.log`，`logs --tail/--follow`
  可看；信息量不限，不进 DB；详细 worker 日志/截图仍在 report.html 里。
- **结构化输出**：已有 `plan.json`/`slugs.json`/`gate.json`/JUnit XML/report.html；未来要进度/phase 事件，
  约定在 run_dir 写 `phase_events.jsonl`/`notes.jsonl` 纯文件，由 daemon 按需读取，不开 DB 写口子。
- **attempt 日志**：同一 job 多次 attempt 追加同文件，daemon 写 `=== attempt N ===` 起止标记；
  原始输出原样保留。
- **secret 边界**：框架不打印 env/密钥、`status` 不显示 `daemon.env` 值；job 原始输出沿用现有脱敏。

### 4.13 数据生命周期与磁盘清理（2026-12-15 已拍）

**范围原则（7.3 选 A）**：B12 只管队列 state 目录和本次 run 的直接产物；**不自动跨 worktree 删构建缓存**
（`.opencode/uitest/DerivedData`、`.cef/`、`front-end/node_modules`/`dist` 归各 worktree 的
`make uitest-clean` / 用户）；不加 `doctor`/`gc` 命令。

#### 4.13.1 清理责任表（谁删什么）

| 清理对象 | 位置 | 负责参与者 | 触发时机 |
|---|---|---|---|
| 终态 job 记录/事件/指标 | `queue.db`：`jobs` / `job_events` / `job_metrics` | **daemon**（`queue_store.prune`） | 每次 job 完成后的保留裁剪（终态留 100 条；queued/running 不删） |
| job 原始日志 | `logs/<job-id>.log` | **daemon** | 与 job 裁剪同步文件删除 |
| daemon 事件 | `queue.db`：`daemon_events` | **daemon** | 保留最近 200 条 |
| 资源 profile | `queue.db`：`resource_profiles` | **不删**（独立保留） | — |
| daemon：启停日志 | `~/Library/Logs/xhanHelper-uitestd.{out,err}.log` | **daemon wrapper**（`uitestd` 在 `exec serve` 前） | 每次服务启动：>5MB 拷到 `.1` 后截断原文件（保持 launchd fd inode），留 1 份旧 |
| 迁移前 DB 备份 | `queue.db.bak-<old>-<ts>` | **daemon** | 迁移前生成；成功后只留最近 3 份 |
| 失败/取消/超时/抢占/恢复的 job 进程组 + 测试 App/CEF | 外层 P0 / worker sessions / 测试 App | **daemon**（发信号 + 兜底清理钩子）→ **coordinator**（SIGTERM handler 停 worker） | cancel/timeout/red 抢占/daemon 重启恢复 |
| 被克隆的 slot App 与 job 测试数据根/日志根 | `<run_dir>/slots/`、`~/Library/Application Support/xhanHelper-dev-<slug>`、`~/Library/Logs/xhanHelper-dev-<slug>` | **coordinator**（`cleanup(slugs, run_dir)` 正常/优雅退出）；**daemon 兜底**（读 `slugs.json`，**一并删 `<run_dir>/slots`** + `adapter.cleanup_slug`） | 每个 job 结束 / cancel / timeout / 崩溃恢复 |
| CEF 启动克隆与 url_fetcher 临时目录 | `$TMPDIR/../X/xhanx.cn.xHelperMac.dev.<slug>.code_sign_clone`、`$TMPDIR/<同 bundle id>.chromium_chrome_url_fetcher_*` | **`adapter.cleanup_slug`**（先收进程并等退出；实例仍活跃则保留）；**clean.py 全局兜底**只扫测试前缀、跳过活跃 slug | 每个 job 结束 / cancel / timeout / 崩溃恢复；历史残留用 `make uitest-clean` |
| 单 run 报告/证据/backend-data | `<worktree>/.opencode/html/uitest-p0b/<run>/`（`latest` 软链指向最新） | **run_parallel.sh**（正常结束调 `clean.py --runs-only`）；coordinator 原子更新 `latest` | 每个 worktree 保留最新 **1** 份 run；保留的删 `slots/`/`backend-data/` |
| 后端二进制缓存 | `<worktree>/.opencode/uitest/cache/backend/xhan-helper` + `xhan-helper.key`（固定单份覆盖；旧 `<key>/` 目录由 clean 清） | **run_uitest.sh** 按源码 key 覆盖重编；**run_parallel.sh → clean.py --runs-only** 清旧多份目录 | 单份不轮转 |
| 分支临时目录 | `<worktree>/.opencode/uitest/tmp/`（worker `TMPDIR`；真实系统临时根在 `XHAN_UITEST_SYSTEM_TMPDIR`） | **coordinator** | 每次 run 开始/结束清空 |
| 每分支工作区预算 | DerivedData / 后端缓存 / 报告 / tmp 合计（默认 **4G**，`branch_budget_gb` / `XHAN_UITEST_BRANCH_BUDGET_GB` 可配） | **run_parallel.sh / direct run_uitest.sh → `workspace.py enforce`**；`uitestd status --disk` 只读展示 | 每次开跑前：超限按 tmp → 旧报告 → 后端缓存 → DerivedData 清理；仍超则拒绝开跑 |
| 构建 DerivedData / CEF / node_modules / dist | worktree 下各自的 `.opencode/uitest/DerivedData` / `.cef/` / `front-end/node_modules` / `dist` | **用户/开发者**（各 worktree `make uitest-clean` / `--all`；`--all` 清 CEF 缓存 + DerivedData） | 手动；超 4G 预算自动清时 DerivedData 是最后兜底 |
| 共享依赖缓存 / daemon locks | `~/Library/Caches/xhanHelper-uitest/`（SourcePackages/settings/locks） | `clean.py` 默认**不删** | 始终保留；daemon locks 不再被清理脚本误删 |
| TMPDIR 共享残留 | `$TMPDIR/peekaboo-see`、`$TMPDIR/xh-cef-fingerprint-probe`、`$TMPDIR/xh-cef-devtools-probe` | `clean.py`（`make uitest-clean`） | 手动清理；活跃测试运行中默认拒绝 |
| 队列 state 目录整体 | `~/Library/Application Support/xhanHelper-uitest/` | **CLI `daemon uninstall --purge`** | 用户显式执行；默认 uninstall 保留；`--purge` 要求无 queued/running（`--force` 才取消/清空并删） |
| worktree 被删后的孤立 queued job | 无进程可跑 | **daemon** | 认领时校验 worktree/runner 不存在 → `failed rc=3` + 明确 error |
| 崩溃后残留测试 App | `xhanHelper-dev-<slug>` 进程/数据根/CEF | **daemon 启动恢复**（`slugs.json` + `adapter.cleanup_slug`）；人工 `run_uitest.sh --doctor` 只读排查 | daemon 重启 / 人工 |

#### 4.13.2 保留参数与磁盘兜底
- 保留参数均在 `config.json`（§4.11）：`queue.keep_jobs=100`、`queue.keep_profile_samples=10`、
  `recent_peak_count=3`、`daemon_events` 200、迁移备份 3 份；改配置 `daemon reload` 生效。
- `logs/<id>.log` 与 job 行寿命绑定；job 裁剪时同步删；删除失败记日志（不静默吞）。
- `queue.db` 体积很小（job 几百字节 + metrics 若干 KB），WAL auto-checkpoint 足够；不做定时 VACUUM/备份；
  文档给出手动备份方式：停 daemon 后拷贝 `queue.db` + `config.json` + `daemon.env`。
- 报告被 `clean.py` 清后（每 worktree 只留最新 1 份），老 job 的 `status/report` 显示 `report_missing`（DB 历史仍在）。
- 磁盘兜底沿用 `ResourceGuard` 认领前检查 `disk_free ≥ 15G`；运行中写满导致 job 失败会带 error，不自动重试。
- 每分支固定工作区预算默认 4G：`run_parallel.sh` / 直接 `run_uitest.sh` 开跑前调用
  `targets/xhan_helper/workspace.py enforce`，按 tmp → 旧报告 → 后端缓存 → DerivedData 清到预算内；
  仍超则拒绝开跑（rc=3）。`clean.sh --dry-run` 默认不列共享 SourcePackages/CEF/daemon locks 的删除。
- 异常被打断且长期不再使用的 worktree：run 数不会增长（只留 1 份 run_dir），不无限涨；可接受，不跨 worktree 自动删。
- CEF `code_sign_clone`（Chromium CodeSignCloneManager 在 App 启动时创建）必须按实例生命周期清：
  `cleanup_slug` 清该 slug 前缀目录；全局 `clean.py` 只匹配 `xhanx.cn.xHelperMac.dev.*.code_sign_clone`
  并跳过活跃 `--test-instance` 进程；不整删 `$TMPDIR/X`，不碰生产 App/Chrome 克隆（bug 096）。
- 全局清理补充：TMPDIR 残留（`peekaboo-see`、`xh-cef-*-probe`、测试前缀 `chromium_chrome_url_fetcher_*`）
  纳入 `make uitest-clean`；worker `TMPDIR` 指向分支 `.opencode/uitest/tmp/` 并在 run 前/后清空；
  后端二进制单份覆盖（旧 `<key>/` 目录由 clean 清）；报告留最新 1 份并有 `latest` 软链。

### 4.14 上线与回滚（2026-12-15 已拍）

#### 4.14.1 上线顺序（灰度）
1. **实现 + 单测/fake runner 全绿**：不改变现有直接跑行为（守卫/队列只在 daemon 运行时生效）。
2. **TCC 真机探针（前置门）**：launchd 起的 daemon 实跑 AX 点击 + 截图 + System Events Esc；被拒先解决
   helper 授权，不通不继续。
3. **主 worktree 试用**：主 worktree `uitestd daemon install` → 队列跑一单真实 `--fast --wait`，核对
   report/logs/清理。其他 worktree 需先合并含 B12 改动的 main（旧分支缺 `QUEUE_CONTRACT.json` 会被
   submit 拒绝；直接跑会被 daemon 持有的 `gate` 锁挡住——这是预期）。
4. **全 worktree 切 submit**：README/AGENTS 指引 `uitestd submit --worktree . --fast`；
   `run_nightly.sh` 用 `submit --auto --wait`；direct `run_parallel.sh` 仅作 daemon 未装/卸载后的兜底。
5. **观察期**：每天看 `daemon status`/`status --history`/`job_metrics` 校准资源模板与阈值（初期可能偏保守/偏松）；
   flaky 仍按红算。

#### 4.14.2 回滚 / 紧急开关
- **紧急回退**：`uitestd daemon uninstall`（有 running job 默认拒绝，`--force` 先 cancel 再停）→ 删 plist、
  释放 `gate` 锁 → `run_parallel.sh` 立即恢复原行为；`queue.db`/日志/config 默认保留，重装后 queued 继续。
- 不单独加 `daemon stop/start`（`uninstall` + `install` 已覆盖；频繁切换有痛点再加）。
- **schema 升级出问题**：用迁移前 `queue.db.bak-<old>-<ts>` 恢复（回到迁移前状态，保留当时 queued/running）；
  回退旧代码后重新 install。
- **TCC/前置检查失败**：不启动 daemon，保持直接跑模式；`daemon install` 输出明确缺失项。
- **代码回滚**：revert B12 提交/旧 commit；删/忽略 `QUEUE_CONTRACT.json` 与 `uitestd` 入口；不依赖 DB 新表。

#### 4.14.3 上线前验收 Gate
- `make ci` + 新增单测（`queue_store` / `resource_guard` / `uitestd` / `coordinator`）全绿；
  fake runner 集成覆盖串行/取消/超时/抢占/重启恢复/去重/`waiting_user`；
- `daemon install` 前置检查全绿 + TCC 探针通过；launchd 重启/登录后自动拉起；
- 真机 `submit --fast --wait` 通过并产出 report；`logs`/`report`/`status --json` 可用；
- 连提两个 fast：第二个 queued、时间不重叠；`waiting_user` 越过、queued 去重/`--allow-duplicate` 验证；
- 运行中 `cancel`/超时 kill：`--doctor` 无残留，daemon 兜底删 slots + slug 数据根；
- 旧 worktree 缺 `QUEUE_CONTRACT.json` 被 submit 拒绝；`uninstall` 后 direct 跑恢复；重装 queued 继续；
  `--purge` 非空拒绝/`--force` 清空；
- 文档收口：README、`uitestd.md`（本文件）、桌面 HTML；release 时更新 `AGENTS.md` 并跑
  `python3 scripts/check-agents-md.py`。

#### 4.14.4 明确不带
- 不做多 app（已留最小接缝）、不做多机中心调度、不做 Web UI/看板、不自动 submit（守卫 A）、
  不把单条 `run_uitest.sh --dev-server` 调试纳入队列、不自动跨 worktree 清构建缓存。

## 5. 与现有脚本的集成

| 文件 | 改动 |
|---|---|
| `client/xHelper/scripts/uitest/uitestd`（新） | bash 包装：`PYTHONPATH=$SCRIPT_DIR/.. exec python3 -m uitest.drivers.uitestd "$@"` |
| `drivers/queue_store.py`（新） | SQLite 队列仓储：建表 / `PRAGMA user_version` 迁移 / enqueue / claim / update / cancel / list / prune / recover / `job_metrics` / `resource_profiles` 读写；标准 SQL，无 daemon 依赖，可单测 |
| `drivers/resource_guard.py`（新） | 资源模型：mode 模板合并、系统采样（memory_pressure/vm_stat/getloadavg/disk）、profile 估值、`admit()` 准入与 `effective_slots`、迟滞/red 检测；注入 sampler/clock 纯逻辑可单测 |
| `drivers/uitestd.py`（新） | CLI 解析、submit（queued 去重）/status/wait/cancel/daemon 子命令、serve 循环（FIFO + `waiting_user` 越过）、子进程管理、plist 生成/launchctl 调用、日志解析、**环境白名单/`daemon.env`/前置检查/TCC 探针** |
| `client/xHelper/scripts/uitest/QUEUE_CONTRACT.json`（新） | 纯 JSON 清单 `{contract:1, app_id, runner}`；`submit` 校验契约/支持 app/runner 路径（不执行 worktree 代码），并把 `app_id/runner` 快照进 job |
| `run_parallel.sh` | 文件顶部守卫：非队列子进程且 daemon 存活 → 报错退出 2 并给 submit 提示；`--plan-only` 放行 |
| `drivers/coordinator.py` | ① 见 `XHAN_UITEST_QUEUE_JOB` 时跳过 `gate` 获取（锁由 daemon 持有）；② 提前写 `<run_dir>/slugs.json` 与 `<run_dir>/plan.json`；③ 支持 daemon 传入的 `--slots`（effective_slots）；④ SIGTERM 处理器让 `finally` 清理跑完 |
| `run_nightly.sh` | daemon 运行时改为 `exec uitestd submit --worktree "$ROOT" --auto --wait`（保留无人值守日志与退出码）；daemon 未运行保持现状直跑 |
| `run_uitest.sh` | 不改逻辑；daemon 持有 `gate` 时 `--ship/--regress` 自然被现有并发守卫拒绝（提示可补一句指向 uitestd） |

## 6. 安全边界与数据约束

- **本机单用户**：不监听任何端口/socket；状态目录权限 `0700`，`queue.db` 与日志 `0600`；
  只有当前用户可提交。SQLite 文件放本机磁盘（不放网络盘/WAL 不可靠的同步目录）。
- **参数白名单**：`submit` 只接受 §3.1 的 mode 与白名单 flag，写进 `request_json`；
  daemon 用 `subprocess.Popen(argv_list)` 启动（`shell=False`），不拼 shell 字符串。
- **worktree 校验**：`realpath` + 必须存在 `run_parallel.sh`；软链按 realpath 落盘；
  不读环境变量里的任意命令。
- **日志/报告**：`jobs` 表只存路径与 rc，不存 token、不存测试用户密钥；report 仍在 worktree
  内沿用现有清理策略。
- **不修改用户 worktree**：daemon 不 checkout、不 stash、不删文件，只调用该 worktree 的脚本。
- **数据库备份**：单文件易于备份（停 daemon 直接拷贝 `queue.db`，或 SQLite backup API）；
  不把队列数据写进产品 dev/prod 库。

## 7. 实施拆分

1. **队列核心**（`drivers/queue_store.py` + `test_queue_store.py`）：建表与 `user_version`
   迁移、WAL/busy_timeout、FIFO、事务状态转换、取消标记、保留清理、重启恢复；纯 Python
   单测覆盖（含双连接并发 claim）。
2. **资源模型**（`drivers/resource_guard.py` + `test_resource_guard.py`）：mode 模板、采样解析、profile 估值、
   `admit()` 准入公式/档位/迟滞、抢占重排条件；coordinator `plan.json` 与 daemon 进程树/slug RSS 采样
   （用 fake sampler/ps 输出单测）。
3. **CLI + daemon 骨架**（`drivers/uitestd.py` + wrapper + `test_uitestd.py`）：参数解析/校验、
   submit/status/wait/cancel（含 `--mem-hint-mb` 与资源摘要输出）、plist 生成、fake runner 集成测试
   （不用真 App）。
4. **真实执行接入口**：`run_parallel.sh` 守卫 + `coordinator.py` 队列子进程跳过 `gate` +
   `slugs.json`/`plan.json` + SIGTERM 清理；`run_nightly.sh` auto 选档；补 `test_coordinator.py`。
5. **launchd 安装**：`daemon install/uninstall/status`（本机实测 `launchctl bootstrap`）；
   README / `intrusive-tier.md` §5 / `design.md` 变更记录 / `AGENTS.md` release 收口。
6. **收口验证**：先 fake runner 全测；再真机 `daemon install` → `uitestd submit --fast --wait`
   跑一轮真实 fast（约 6 分钟）确认报告与清理；再提交第二个 fast 验证排队位置；`cancel` 一个
   运行中作业验证清理；`daemon uninstall` 后 `run_parallel.sh` 直接跑恢复原行为。

## 8. 测试与验收

**纯逻辑单测**（`tests/xhan_helper/test_queue_store.py` / `test_uitestd.py`，不启动 App）：

- 建表/`user_version` 迁移：v0 空库升到 v1；高于支持版本拒绝打开；
- 入队 FIFO 排序（created_at + id）、`claim` 用两条独立连接并发抢只成功一次；
- `PRAGMA journal_mode=wal`、`busy_timeout` 生效；事务回滚不留半态；
- queued cancel 立即终态；running cancel 写 `cancel_requested=1`；终态不可变；重复 cancel 幂等；
- 保留 100 条裁剪同时删 `job_events`（级联）与日志文件；`queued/running` 不被裁；
- `job_events` 每次状态转换都有记录；`daemon_state` 单行覆盖更新；
- submit 校验非法 worktree / 未知 mode / 未知 flag 退出 2；daemon 未运行时拒绝；
- plist 内容（label、ProgramArguments 绝对路径、日志路径、KeepAlive/RunAtLoad）；
- wait 轮询退出码映射（succeeded=0 / failed=1 / canceled=3 / timeout=124）；
- 失败/超时语义：mode 超时默认表与 `--timeout`/env/config 优先级；超时从 started_at 起算、
  waiting_user/waiting_resource 不计；daemon 重启后 running 标 interrupted 且不自动重排、queued 保留；
  测试失败/构建失败不自动重排；cleanup 失败写事件不改终态；终态 rc 约定（timeout=1/canceled=143/interrupted=3）；
- 轮询/事件循环（注入短 poll 间隔 + fake runner）：空闲 1s 内认领新提交；运行中看到
  `cancel_requested` 后 0.5s 内发信号；总超时按 `started_at` 计（排队时间不计入）；
  空闲时 SIGTERM 立即退出、运行中 SIGTERM 等当前 job 结束后退出；
- ResourceGuard 纯逻辑（fake sampler + fake clock）：green/yellow/red 判定（含 4s 持续条件与
  `<8%` / `>300/s` 极端单次即触发）、迟滞（3 次绿色恢复）、yellow 把 effective_slots 封顶 1、
  red 时不 claim（job 保持 queued）、running 连续 red/极端触发抢占重排（attempts+1、created_at
  不变、清理钩子、job_metrics outcome=preempted、event）、attempts 到 3 转 failed、
  磁盘不足/load block waiting_resource、指标读取失败降级并记录；
- 资源声明/历史 profile（fake metrics + fake ps）：mode 模板生成 resources_json、非法 `--mem-hint-mb`
  拒绝、`max(模板, profile p90, recent_peak, hint)` 估值（worktree+mode → mode → 模板 fallback）、
  槽位缩放公式、`admit()` 从候选 slots 到 effective_slots 的 fit（need/avail/reserve）、
  p90 用最近 10 条 completed；preempted 写 metrics/attempt 行并只进 `recent_peak_mb`；
  单条新高使下一次 est 立即抬高、3 条正常后旧尖峰滚出；取消/超时/中断不写 metrics；
  `job_metrics`/`resource_profiles` 与 `jobs` 保留裁剪互不影响、coordinator `plan.json` 进入 metrics/events；
- 调度策略（fake job/clock/idle）：严格 FIFO 顺序（无优先级/插队）；同 worktree+mode queued 去重
  返回原 id 且不 INSERT、`--allow-duplicate` 新建、running 不去重、不同 worktree/mode 不去重；
  用户在场时 `intrusive/deep` 队头标 `waiting_user` 不 claim，后面的非侵入 job 可跑；用户空闲后
  原队头在下一轮优先；resource red/disk/load 阻塞时不越过；屏幕锁全等；idle 读不到按 warning 放行；
  `waiting_user` 不计超时、状态/事件只写一次；
- fake runner 集成：daemon 串行执行两个 sleep 作业（时间戳不重叠）、取消运行中进程组
  （含 coordinator 的 SIGTERM→finally 清理路径）、job 超时 kill、daemon 重启把 running
  标 interrupted 并保留 queued、第二 daemon 拒绝；
- coordinator：带 `XHAN_UITEST_QUEUE_JOB` 时不抢 `gate`（mock 锁），不带时照旧抢；
  `slugs.json` 写出；SIGTERM 走清理；
- 数据生命周期：job 裁剪同步删日志/events/metrics、profiles 不动、daemon_events 200 条、迁移备份留 3 份；
  daemon 兜底清理同时删 `run_dir/slots` + `adapter.cleanup_slug`；uninstall 默认保留数据、`--purge`
  非空队列拒绝、`--force` 取消清空；worktree 删除后认领 queued job 标 failed rc=3；report_missing；
- 可观测性：`status` 示例字段/`--history`/`--json`、单 job events/cleanup_error 摘要；`logs --tail/--follow`
  读文件、attempt 追加分段、queued 提示、不存在 id 退出 2；`report` 路径/缺失退出 1/`report_missing`；
  子进程被信号杀 → rc=128+sig + `killed_by_signal` + 最后资源样本提示；daemon 心跳/`shutdown_clean`
  检测 unclean_exit、写 `daemon_events`、恢复 running→interrupted；daemon 顶层异常写日志+daemon_error；
  `daemon_events` 200 条裁剪、job 裁剪同步删日志与 metrics；job 日志直写文件不经过 pipe；
- 配置/升级：`config.json` 默认合并/未知 key warning/非法值拒绝与 reload 保留旧值；`apps.<app_id>`
  分组校验但 submit 只放行 `xhanHelper`；submit 快照 `slots`/`retry_failed` 与 `app_id/runner` 进 job 且 daemon 传
  `--slots/--retry`、用 `<worktree>/<runner>` spawn；worktree 优先级；`QUEUE_CONTRACT.json` 缺失/版本不符/未知 app/
  runner 含 `..` 或不存在均退出 2；profile_key 带 app 前缀；`daemon install` 遇 running job 拒绝、`--force`
  先 cancel；schema 迁移前生成备份/失败回滚/高版本拒跑；`uninstall` 默认保留数据、`--purge` 删除。
- `run_parallel.sh` 守卫：daemon 锁存在且非子进程 → 退出 2 且含 `uitestd submit` 提示；
  `--plan-only` 放行。
- 运行环境/前置检查（fake env/命令存在性）：环境白名单只保留允许键、`daemon.env` 拒绝
  `*_API_KEY`/`*_TOKEN*`/`*_PASSWORD*`/`*_SECRET*` 键、PATH 基线包含 `/opt/homebrew/bin` 到
  `agent-desktop`/`node`、preflight 缺 tool/无签名身份/Aqua 会话外/屏幕锁定/磁盘不足的退出码与提示；
  submit 拒绝任意 env 透传；`LC_ALL=C` 传入采样子进程；锁屏时 job 保持 queued `screen_locked`。

**真机验收**（实现完逐条勾）：

- [ ] `uitestd daemon install` 后 `launchctl` 能看到服务，`daemon_state`/锁正常；重启 Mac 后自动起来。
- [ ] `uitestd submit --fast --wait` 真机通过并输出 report 路径；`status` 能看到终态。
- [ ] 同时提交 fast + fast：第二个 `queued`，等前一个结束才 `running`，时间不重叠。
- [ ] 运行中 `cancel`：状态 `canceled`，无残留测试实例（`run_uitest.sh --doctor` 干净）、无残留进程。
- [ ] daemon 运行中直接 `run_parallel.sh --fast` 退出 2 并提示；停止/卸载 daemon 后直接跑恢复可用。
- [ ] `run_nightly.sh` 在 daemon 模式下提交 `--auto`，按 `nightly.decide` 正确选 deep/regress/skip。
- [ ] `status`/`status <id>`/`--history`/`--json` 与 `logs --tail/--follow`、`report [--open]` 真机可用；
      人为 kill -9 子进程/daemon 后，`status`/`daemon status` 分别给出 `killed_by_signal` / `unclean_exit`
      原因、最后心跳与 job 标 interrupted；`logs` 里保留崩溃前输出。
- [ ] 多次迁移后 `.bak-*` 只剩 3 份；强行 kill coordinator 后 daemon 兜底把 `<run_dir>/slots` 和
      数据根/日志根清干净；`uninstall --purge` 在有 queued job 时拒绝、`--force` 正确清空并删 state 目录。
- [ ] `daemon reload` 改 config（如阈值）无需重启生效；`daemon install` 有 running job 时拒绝，
      `--force` 先 cancel；`uninstall` 保留 queue.db，重装后 queued 任务继续；旧 worktree 缺
      `QUEUE_CONTRACT.json` 被 submit 拒绝并提示合并 main；未知 app_id/非法 runner 也被拒绝。
- [ ] 超时按 mode 生效（例如 fast 超 30m 被杀为 timeout/rc=1）；daemon 重启中断的 job 显示
      `interrupted` 且不会自己再跑（queued 后面的照常继续）。
- [ ] 用户在场时提交 `intrusive`/`deep` + 另一个 worktree 的 `fast`：intrusive/deep 显示
      `waiting_user`，fast 先跑；用户离开/空闲后原队头优先执行；同 worktree+mode 重复 submit 返回同一个
      job id，`--allow-duplicate` 可再排一份。
- [ ] `daemon install` 的前置检查在本机全绿（PATH 工具、签名身份、Aqua、屏幕、TCC）；从 launchd 起的
      daemon 实跑一条 AX 点击 + 截图 + System Events Esc 探针确认 TCC 权限归属；锁屏时队列等待解锁；
      手动 `uitestd serve` 与 launchd 启动的 job 环境一致（都能找到 node/go/agent-desktop/peekaboo）。
- [ ] 真机一轮 fast 后 `job_metrics` 有峰值、`resource_profiles` 生成 `xhanHelper:mode:fast`/`xhanHelper:<worktree>:fast`；
      人为压内存（或 `XHAN_UITEST_LOAD_GUARD` 注入低阈值）时 status 能看到 `waiting_resource`
      与数字原因，恢复后自动继续；运行中 red 抢占能写 `outcome=preempted` 指标、排回队头并在
      恢复后用抬高的 `recent_peak_mb` 重试完成。

## 9. 风险与已知限制

1. **队列契约挂在 daemon 代码版本上**：LaunchAgent 指向 install 时的 worktree；`queue_store.py`
   的 schema 迁移需随 daemon 升级（高于支持版本明确报错而非误跑）。
2. **队头阻塞**：head 是 25 分钟的 `--regress` 或正在等用户离场的 exclusive job 时，后面的
   `--fast` 也必须等。先接受 FIFO；需要时可加 `--cancel`/`--priority`，不进 B12 v1。
3. **取消/超时清理依赖信号路径与 `slugs.json`**：强杀后测试 App 由 launchd/`open -n` 起，可能
   不在同一进程组；清理钩子（`adapter.cleanup_slug` + `--test-instance` 兜底）需真机验证。
4. **`run_uitest.sh --dev-server` 单测不经队列**：调试时人工仍可能和设备 job 并发；不属于完整门，
   维持现状（instance 锁隔离）。如果以后要全量串行，再把单测入口也纳入守卫。
5. **LaunchAgent 是用户级服务**：要求登录会话；机器重启未登录不跑队列（符合个人 Mac 使用方式）。
6. **SQLite 单机边界**：不跨机器/不同步盘；以后换 MySQL 需在 `queue_store.py` 一层适配 SQL
   方言与连接（非零成本），且多机场景还要补 daemon API/认证，不在当前设计内。
7. **负载阈值与资源模板是经验初值**：默认 25%/15% 内存、8% 极端线、20/100 pages/s swapout、
   0.8/1.5 load、模板 fixed/slot MB 需要在 8GB 真机跑几轮 fast/ship 后校准；前几次 job 使用保守
   模板，可能比实际多等一会儿；`memory_pressure -Q` 输出依赖系统语言/版本，解析失败要降级不崩。
   构建期已放宽为忽略 swapout（只保留 `mem_free < 8%` 极端抢占），构建并发按内存减半（≤12GB），
   测试期仍按上表全阈值。
8. **峰值采样是近似的**：daemon 每 2s 按进程树 + `--test-instance <slug>` 求和 RSS，峰值可能低估
   短时尖峰；p90+预留余量 + 运行中 ResourceGuard 抢占兜底；以后需要更细可按 phase 上报样本。
9. **抢占重排会丢当前进度**：安全档 job 被 red 抢占后从头重跑；如果 job 自身就把内存压红，
   重试会降为 1 slot，仍失败（3 次）才标 failed；用户如果真的同时开着很重的任务，队列会一直等待
   而不是硬闯。新版本 App 首次变重时准入仍可能先放行一次（历史统计滞后），由运行中 ResourceGuard
   （4s 持续 red / 极端单次 8% 即抢占）兜底，抢占/完成后的观测峰值经 `recent_peak_mb` 立刻影响
   下一次准入；极端瞬间暴涨在 macOS 无 cgroup 硬限下仍不是 100% 零风险。
10. **launchd 环境与 TCC 是首日最大坑**：最小 PATH 缺 node/go/agent-desktop/peekaboo（已用固定 PATH +
    preflight 处理）；TCC 授权归属必须在实现第一步真机探针验证，若被拒需一次性给固定 helper 授
    辅助功能/屏幕录制/自动化，不能假设继承 OpenCode/Terminal 的权限。
11. **崩溃根因不可能总是确定**：power loss / SIGKILL / 内核问题只能靠下次启动的 `unclean_exit` +
    最后心跳/日志/资源样本推断；会如实标注「可能」而不是断言 OOM；daemon 日志轮转/DB 心跳只增加极小写。

## 10. 已拍板

1. **队列存储用 SQLite（2026-12-15）**：单文件 `queue.db` + WAL，不引 MySQL/HTTP/第三方依赖；
   数据层收在 `queue_store.py`，以后需要再评估切 MySQL。
2. **守卫选 A（2026-12-15）**：daemon 运行期间直接跑 `run_parallel.sh` → 0.1s 退出 2，打印
   `uitestd submit --worktree <path> --fast`；不采用 B（自动 `submit --wait` 转发）。
   单实例调试 `run_uitest.sh --dev-server` 仍不挡（已知边界，见 §2.5）。

3. **失败与重试语义（2026-12-15）**：daemon 中断标 `interrupted` 不自动重排；超时按 mode 收紧
   （fast/safe 30m、ship/intrusive 1h、deep/regress 4h，可由配置覆盖）；队列层不自动重跑测试失败。
4. **调度策略（2026-12-15）**：严格 FIFO；queued 同 worktree+mode 去重；`waiting_user` 队头可被
   非侵入任务越过的唯一例外；用户在场语义保持现状。
5. **配置边界与升级（2026-12-15）**：daemon 全局 `config.json`（按 `apps.xhanHelper` 分组；可 reload）
   + worktree `uitest.json` 执行参数（submit 快照 `slots`/`retry_failed`）；升级拒绝 running job
   （`--force` 取消后重启）；schema 迁移先备份、forward-only；worktree 需 `QUEUE_CONTRACT.json` 清单（contract/app_id/runner）；
   `uninstall` 默认保留数据，`--purge` 才删。
6. **可观测性（2026-12-15）**：SQLite 存结构化状态/事件/指标（新增 `daemon_events`、心跳/unclean_exit）；
   文件存原始日志与报告（`logs/<id>.log` 直写、attempt 分段）；`status --history/--json`、`logs --tail/--follow`、
   `report [--open]`；job 不直接写队列 DB；v1 不做通知/看板/Web UI。
7. **数据生命周期与磁盘（2026-12-15）**：B12 只管队列 state 目录与本次 run 直接产物，不跨 worktree 删构建缓存
   （7.3 A，各自 `make uitest-clean`，不加 doctor/gc）；job 留 100/日志同步删/daemon_events 200/迁移备份留 3；
   daemon 兜底删 `run_dir/slots` + `cleanup_slug`；`uninstall --purge` 要求非空队列先 `--force`。
8. **上线与回滚（2026-12-15）**：灰度顺序（单测/fake → TCC 探针 → 主 worktree 试用 → 全 worktree submit →
   观察期）；紧急回滚 `daemon uninstall`（默认保留数据，`--force` 先 cancel）释放 gate 恢复直接跑；
   schema 备份恢复；TCC 不通不启动；验收 Gate 见 §4.14.3。

其余已按推荐值定稿：LaunchAgent 常驻、FIFO 无优先级、daemon 持有 `gate` + 子进程环境变量跳过、
`run_nightly.sh` 用 `--auto`。

## 11. 实现落地记录（2026-12-15）

- **新增文件**：`uitest/uitestd`（wrapper，`serve` 前按 5MB 轮转 launchd 日志）、`uitest/QUEUE_CONTRACT.json`、
  `drivers/queue_store.py`、`drivers/resource_guard.py`、`drivers/uitestd.py`、
  `targets/xhan_helper/uitestd_helper.swift`；单测 `tests/xhan_helper/test_queue_store.py` /
  `test_resource_guard.py` / `test_uitestd.py` 与 `test_coordinator.py` 追加（+40 条）。
- **接入改动**：`run_parallel.sh` 顶部守卫（daemon 活跃且非队列子进程且非 `--plan-only` → 退出 2 提示 submit）；
  `coordinator.py` 在 `XHAN_UITEST_QUEUE_JOB` 下跳过 gate 获取、提前原子写 `slugs.json`/`plan.json`、
  安装 SIGTERM handler（`SystemExit(143)` 走 finally 清理）；`run_nightly.sh` daemon 活跃时转发
  `uitestd submit --<mode> --wait`；`targets/xhan_helper/config.py` 注入队列常量。
- **配置实现补充**：`queue` 增 `keep_daemon_events`(200) / `keep_migration_backups`(3)（迁移前备份裁剪也读它）；
  `resource_guard` 增 `disk_min_gb`(15) / `load_block_seconds`(30)；默认 `mode_templates` 补齐 6 个 mode；
  `config.json` 缺 key 补默认、未知 key warning、非法值启动失败/reload 保留旧值；`daemon install` 也先校验 config。
- **TCC helper（实测结果）**：
  - 2026-12-15 用临时 launchd job 实测探针：直接由 launchd 启动的 wrapper/python 执行 `agent-desktop list-windows`
    被拒（`PERM_DENIED`）、`screencapture` 报 `could not create image from display`、`osascript System Events`
    报不允许发送按键；`peekaboo permissions` 在 launchd 上下文也显示 Not Granted。**确认不能继承宿主权限**。
  - 新增固定 helper `.app`：`~/Library/Application Support/xhanHelper-uitest/helper/xhanHelperUitestd.app`，
    bundle id `cn.xhan.xhanHelper.uitestd`，用 Apple Development 签名；Swift launcher 以父进程身份拉起
    worktree wrapper 并转发 SIGTERM/SIGINT/SIGHUP。`daemon install` 先构建 helper，再用临时 launchd job 启动
    helper 跑 `daemon tcc-probe`（AX 读取 + 截图 + System Events Esc）验证授权归属；失败时打印 helper 路径与
    三个系统设置链接，退出 3，不写/不加载主 LaunchAgent。主 LaunchAgent 的 ProgramArguments 为
    `[helper_bin, <worktree>/uitestd, serve]`。
  - **2026-12-15 真机验收结果**：用户给 helper 授权 辅助功能 / 屏幕录制 / 自动化（System Events）后，
    launchd 探针（AX 读取 list-windows + 截图 + System Events Esc）全绿，`daemon install` 成功；
    `daemon status` 显示 running/launchd loaded/preflight ok/TCC ok/helper 路径。真机验收已完成：
    - `submit --worktree . --fast` 经队列成功（job `job-20261215-120418-bb1b`，slots=2，wall 766s，
      report `.opencode/html/uitest-p0b/20261215-120420-parallel/report.html`，metrics peak 435MB /
      min_mem_free 41% / peak_load 6.66）；`status`/`logs`/`report`/`status --json` 正常；
    - 连续提交：第一个 running 时第二个 queued（时间不重叠）；queued cancel 幂等；
      运行中 UI 阶段 cancel（`job-20261215-121834-7d13`）→ canceled rc=143，`run_uitest.sh --doctor`
      只剩 prod、无残留测试进程、`<run_dir>/slots` 已删；真实 `--timeout 5` → timeout rc=1 并清理；
    - kill -9 daemon → launchd 在 0.5s 内拉起新实例（KeepAlive），下次启动写 `unclean_exit`，
      遗留 running job 标 `interrupted` rc=3 并杀旧 pgid，后面的 queued job 继续跑成功；
    - `daemon reload` 热读 config.json（写 `config_reload`）；旧 worktree 缺 `QUEUE_CONTRACT.json`
      submit 退出 2 提示合并 main；`daemon install` 有 running job 默认拒绝（exit 3）；
      `daemon uninstall --force` 保留 queue.db、重装后 queued 任务继续执行成功；
      `uninstall --purge` 非空队列拒绝（exit 3）。
    - **未执行/未验的真机项**：`uninstall --purge --force` 会删 state 目录与 helper（丢 TCC 授权），
      破坏性路径只用 fake launchctl 单测覆盖，未在真机真实 state 上执行；Mac 重启后自动启动沿用 launchd
      RunAtLoad/KeepAlive，由 kill -9 自动拉起间接验证（未真正 reboot）；`waiting_user` 越过、red 抢占、
      `run_nightly.sh --auto` 真机长任务未额外触发（分别由 fake sampler / fake runner / fake nightly 单测覆盖）。
    - **本地环境注意**：daemon 不继承调用者 shell 环境，`server/.env` 必须包含后端必需的
      `LLM_API_KEY` / `EMBEDDING_API_KEY`（按需 `DOUBAO_VOICE_API_KEY`）；本机这三个键原先只在 shell 环境里，
      已补进被 gitignore 的 `server/.env`（0600），否则自起后端报 `llm.api_key is required`。
- **已知实现细节差异**：`jobs.app_id` / `runner` 列在 schema 中为 `NOT NULL`（无 SQL DEFAULT，所有写入都显式
  填 manifest 快照）；`daemon tcc-probe` 是新增的调试子命令；`resource_profiles` / `job_metrics` / 日志裁剪逻辑与
  §4.8/§4.13 一致。其余设计约定照 §1–§10。

## AGENTS.md 影响（实现完成后 release 收口统一落笔）

- 新增入口：`client/xHelper/scripts/uitest/uitestd`（submit/status/wait/cancel/daemon install）；
- 并行门运行方式：有 daemon 时先提交队列；直接 `run_parallel.sh` 会被守卫拒绝；
- 队列数据库 `~/Library/Application Support/xhanHelper-uitest/queue.db`（WAL，schema `user_version`）、
  `XHAN_UITEST_QUEUE_DIR`、日志 `logs/<job-id>.log`；
- 新增环境变量：`XHAN_UITEST_QUEUE_JOB`（内部）、`XHAN_UITEST_QUEUE_TIMEOUT`、
  `XHAN_UITEST_LOAD_GUARD`（负载保护开关，默认开）、`XHAN_UITEST_QUEUE_MAX_ATTEMPTS`；
- 资源模型：`drivers/resource_guard.py`、`queue.db` 新增 `job_metrics` / `resource_profiles` /
  `jobs.resources_json`；`submit --mem-hint-mb`；`coordinator` 写 `<run_dir>/plan.json`；
  `uitest.json` / `uitest.local.json` 的 `resource_guard` 配置块；
- 运行环境：LaunchAgent 只带白名单 env（固定 PATH 含 `/opt/homebrew/bin`）+ 可选非敏感 `daemon.env`；
  密钥仅 worktree `server/.env`/Keychain；`daemon install` 做 PATH/签名/Aqua/锁屏/TCC 前置检查；
  TCC 授权归属（helper）实现前先真机探针。
- 调度：严格 FIFO；同 worktree+mode queued 去重（`--allow-duplicate` 可绕过）；唯一例外是
  `intrusive/deep` 队头等用户空闲时标 `waiting_user`，后面的非侵入 job 可先跑。
- 失败/超时：中断不自动重排；队列超时按 mode（fast/safe 30m、ship/intrusive 1h、deep/regress 4h）；
- 数据生命周期：job/日志 100、daemon_events 200、迁移备份 3、报告每 worktree 最新 1 份（`latest` 软链）；
  daemon 兜底删 `run_dir/slots`+slug 数据根/日志根/CEF 启动克隆/url_fetcher；每分支工作区默认 4G 预算
  （`uitest.json` `branch_budget_gb` 或 `XHAN_UITEST_BRANCH_BUDGET_GB`）、`uitestd status --disk`；
  `clean.sh` 默认不删共享 SourcePackages/CEF/daemon locks，`--all` 才清 CEF 缓存 + DerivedData；
  `uninstall --purge` 非空队列需 `--force`。
- 可观测性：SQLite `jobs/job_events/job_metrics/daemon_state/daemon_events` + 文件 `logs/<job-id>.log` /
  各 worktree report；`uitestd status [--history/--json]`、`logs [--tail/--follow]`、`report [--open]`；
  daemon 心跳 5s + `shutdown_clean` 检测 unclean_exit；job 不直接写 queue.db。
- 配置：daemon 全局 `~/Library/Application Support/xhanHelper-uitest/config.json`（`apps.xhanHelper`
  分组，`daemon reload` 热读）；worktree `uitest.json` 执行旋钮由 submit 快照；`daemon.env` 仅非敏感 env。
- 升级/兼容：`daemon install` 有 running job 默认拒绝（`--force` 先取消）；schema 迁移前备份、
  forward-only；worktree 需 `QUEUE_CONTRACT.json`（contract/app_id/runner，v1 仅 xhanHelper）；`uninstall` 默认保留数据，`--purge` 才删。
- 维护约定：daemon 代码升级后重新 `uitestd daemon install`；schema 变更走 `user_version` 迁移。
- 磁盘治理（2026-12-17）：每分支固定工作区默认 4G 预算（`branch_budget_gb` /
  `XHAN_UITEST_BRANCH_BUDGET_GB`）、`uitestd status --disk [--json]`；CEF `code_sign_clone`
  按测试实例生命周期由 `cleanup_slug` 清（`XHAN_UITEST_SYSTEM_TMPDIR` 保留真实系统临时根）；
  后端单份缓存 `cache/backend/xhan-helper{,.key}`、报告最新 1 份 + `latest` 软链、worker TMPDIR
  分支 tmp；`clean.sh` 默认不删共享 SourcePackages/CEF/daemon locks。
- 资源守卫与构建（2026-12-19）：构建期（worker `开跑（` 之前）忽略 swapout 抢占、仅
  `mem_free < 8%` 极端不足触发，worker 开跑后恢复全阈值；抢占/准入原因写真实触发阈值与
  mem/swap/load 样本；`terminate_group` 清改 session 的后代进程；`xcodebuild -jobs` 低内存减半
  （`XHAN_UITEST_XCODE_JOBS`）。

## 后续变更

- 2026-12-15：新增 targeted 子集模式（`uitestd submit --new/--only/--base`，队列 mode=`targeted`，
  1 slot / 超时 1800s、独立资源模板、targeted 去重比较选择请求；coordinator 执行时相对 base
  merge-base 的基线 suite.json 选新增 nodeid，跳过整档覆盖校验、不写 fast 标记、报告标子集）。
  共用 `queue_guard.sh` 守卫扩展到 `run_parallel.sh` 与 `run_uitest.sh`（`--ship/--regress`/默认安全档拦，
  `--plan-only`/`--doctor`/`--dev-server`/`--build-only` 与 `XHAN_UITEST_QUEUE_JOB` 放行）。
  详见 [`targeted-subset.md`](targeted-subset.md)。
- 2026-12-17：磁盘治理（bug 096）：`cleanup_slug` 按实例生命周期清 CEF `code_sign_clone` 与
  url_fetcher（等进程退出、活跃跳过）；`clean.py` 只清测试前缀克隆 + TMPDIR 残留，默认保留共享
  SourcePackages/CEF/daemon locks（`--all` 才清 CEF + DerivedData）；后端单份覆盖、报告留最新 1 份 +
  `latest` 软链、worker TMPDIR 归分支 tmp 跑前/跑后清空；每分支 4G 预算（tmp → 旧报告 → 后端缓存 →
  DerivedData）与 `uitestd status --disk`。实现与测试：`adapter.py`/`config.py`/`clean.py`/
  `workspace.py`/`run_uitest.sh`/`run_parallel.sh`/`coordinator.py`/`uitestd.py`、
  `tests/xhan_helper/test_clean.py` 等；详见 `docs/bugs/096-cef-code-sign-clone-disk-leak.md`
  与汇报 HTML `docs/bugs/096-cef-code-sign-clone-disk-leak.html`。
- 2026-12-19（fast 队列问题 / bug 097）：构建期（worker 开跑前）ResourceGuard 忽略 swapout
  抢占、仅 `mem_free < 8%` 极端内存不足判 red；`pressure_reason` 在抢占/准入事件与 `jobs.error`
  写真实触发阈值和 mem/swap/load 样本；`terminate_group` 按 `ps` 进程树清改 pgid/session 的孤儿
  子孙；`build_instance.sh` 调用 `xcodebuild -jobs`（≤12GB 并发减半，`XHAN_UITEST_XCODE_JOBS`）；
  `test_uitestd._env` 清理外层继承的队列/锁/模式标记，`test_targeted_main_manifest_and_env`
  隔离 `ROOT` 防清共享分支 tmp。详见 `docs/bugs/097-uitest-fast-tmpdir-memory-guard.md`。
