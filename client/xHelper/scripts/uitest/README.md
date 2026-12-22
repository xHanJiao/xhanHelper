# 后台 UI 测试（P0a 探针 / P0a.5 多实例 / P0b bridge + CDP / P0c 原生 UI / P1 验收门 / P2 自起后端 / P2.2 基线回归 / 并行门）

> **先看 [`CASES.md`](CASES.md)**：294 个用例函数（收集 320 条）的中文说明、标记和单跑命令。
> 本 README 讲运行方式、安全边界和实现细节。
>
> **所有 UI 门统一走设备队列**：`client/xHelper/scripts/uitest/uitestd submit --worktree . --<档位> --wait`；
> 不要绕过队列直接跑 UI 门。worktree 开发完先跑新增用例（`--new`），合并到 release 分支后再跑完整 `--regress`。

## 目录

```
uitest/
├── run_uitest.sh            # 单实例验收门（CI/构建/起后端），未来独立时留在这里
├── run_parallel.sh          # 并行门入口（协调器）：一次构建 + N 个 App slot
├── queue_guard.sh           # 设备队列守卫（daemon 活跃时拒绝直接跑旧入口）
├── run_nightly.sh           # 睡前手动入口：按白天 fast 结果选档（daemon 活跃时提交队列）
├── uitestd                  # 设备队列 CLI/daemon 薄入口（submit/status/wait/stop/cancel/logs/report/daemon/serve）
├── QUEUE_CONTRACT.json      # worktree 队列契约清单（contract=1 / app_id / runner）
├── uitest.json              # 并行门默认配置（app_slots / fast_app_slots / retry_failed）
├── protocol/                # 桥协议版本与信封校验
├── drivers/                 # 通用驱动：native/bridge/api/locks/artifacts/report/catalog
│                            #   + coordinator（调度）/ nightly（选档）/ inventory / settings
│                            #   + queue_store / resource_guard / uitestd（B12 设备队列）
├── targets/xhan_helper/     # App 专有：常量、构建、克隆、测试用户、种子、假方舟、基线、TCC helper 源
├── tests/xhan_helper/       # 用例
├── CASES.md                 # 用例目录（自动生成）
└── README.md
```

不抢前台、不动鼠标地在 Debug 实例上驱动 xhanHelper（安全档；会碰物理鼠标/键盘/前台
的侵入档见「用户在用电脑时」）：原生控件用 agent-desktop，
CEF 网页走 CDP + Playwright，领域动作走 Debug-only 测试桥。协议与安全边界见
`docs/design/mac-apps/browser-uitest-harness/design.md`。

## P1/P2：验收门 + 真实功能旅程（设备队列）

```bash
UITESTD=client/xHelper/scripts/uitest/uitestd
$UITESTD submit --worktree . --new --wait --json       # worktree 开发完：只跑新增用例
$UITESTD submit --worktree . --only tests/xhan_helper/test_x.py::test_name --wait --json
$UITESTD submit --worktree . --fast --wait --json      # 日常快档
$UITESTD submit --worktree . --ship --wait --json      # 验收门
$UITESTD submit --worktree . --regress --wait --json   # release 分支完整回归
$UITESTD status [JOB_ID] [--history N] [--json]
```

### 并行门（资源类协调器）

并行门把用例拆成作业包，构建一次、多个 App slot 同时跑，侵入用例等 slot 全空后独占，
API 旅程不占 App slot。统一通过队列档位提交：

```bash
# 档位：--safe（默认）/ --fast / --ship / --intrusive / --deep / --regress / --auto（nightly）
client/xHelper/scripts/uitest/uitestd submit --worktree . --fast --wait --json
```

- **slot 数按机器调**：`uitest.json` 的 `app_slots`（默认 2）/ `fast_app_slots`（默认 2）→
  `XHAN_UITEST_APP_SLOTS` / `XHAN_UITEST_FAST_APP_SLOTS` → `--slots N`，后者覆盖前者。
  8GB M1 固定 2 个（3 个 slot 的实测净收益为负，2026-12-13 起不再用 3）。
- **多 worktree 并行**：一台 Mac 同一时刻只跑一个 UI job。3–4 个 worktree 各自起 2 个
  App slot 会打爆内存和物理输入；`--regress` 尤其要进设备队列（nightly / 发布前），
  不要每个 worktree 各跑一遍。
- **fast 不跑代码门**：它只构建 App + 跑 UI；`make ci` / `ci-frontend` / `swift test`
  由 pre-push 钩子或完整 `--regress` 守。
- **夜间选档**：`run_nightly.sh` 立即按最新 `--fast` 标记选档；标记绿且之后源码没改，
  只跑 `--deep`（fast 不跑的侵入 + slow）；fast 红则跳过；没有标记/源码变了
  才跑完整 `--regress`。不装 cron，只有用户明确说“跑夜间回归”时才执行。
- **构建一次**：基准 slug 构建 → `cp -Rc` 克隆到每个 slot → 改 `CFBundleIdentifier` →
  重签 → `--test-instance <slot>` 启动；每个 slot 有独立数据根、后端、SQLite、端口段。
  基准 app 按构建输入指纹（`targets/xhan_helper/config.py::APP_BUILD_INPUTS`：Swift/资源/工程与
  scheme/CEF 版本/构建脚本/本地 SwiftPM 包 + `xcodebuild -version`）缓存：指纹没变且清单与产物
  仍在就**跳过 xcodebuild** 直接复用上次基准 app（`XHAN_UITEST_FORCE_BUILD=1` 强制重建；构建失败
  会清掉缓存）。**`--ship` / `--regress` 不跳过**（每次跑代码门 + 真实构建，避免只凭旧 app 假绿）。
- **失败重跑**：JUnit 里的失败 nodeid 只在一个 slot 里重跑一次（`retry_failed`，`--retry 0`
  可关）。**定向 `--only` / `--new`（targeted）默认 0 不自动重跑**；优先级 `--retry` >
  `XHAN_UITEST_RETRY_FAILED` / `uitest.local.json` 的 `retry_failed` > 模式默认（targeted=0，
  其它取 `uitest.json`；默认 1）。重跑只用于诊断：首跑失败、重跑通过仍记 `flaky`（按失败算），
  JUnit 保留第一次 `<failure>`，门保持红；报告同时展示第一次失败和重跑结果。
- **非 UI 用例不占 App slot**：标 `no_app` 的纯逻辑 / API 契约用例由 `api` worker
  （`--no-app --fake-llm --own-server`）执行。当前 `--safe` / `--ship` api 210 条、
  `--fast` / `--regress` api 219 条（含 8 条 API 旅程）；`test_ui_contracts.py` 1 条
  AX identifier 契约仍留 UI 分片。`--fast` 对 no_app 同样应用 slow 过滤。
- **超时安全网**：单测 180s（`--regress` / `--deep` / `--targeted` / `--ship` /
  `--intrusive` 300s，`XHAN_UITEST_TEST_TIMEOUT` 可覆盖）由 `pytest-timeout` 兜底；
  超时按失败算、不重跑，JUnit 保留 `<failure>`，报告标 `timeout`。
  作业级 30 分钟硬上限（`--job-timeout`，默认 1800s）由协调器杀整个进程组，覆盖插件管不了的
  C 层/测试外卡死；作业超时 rc=1、同样不重跑。
- **状态基线（Phase B：自动归位 + 闸）**：每条 UI 用例 setup 后 / call 结束各拍一次
  `bridge.state()`，把归一化后的 UI 状态 diff 写进 `<run>/state/leaks.jsonl`，报告出
  “状态残留用例（归位后，按失败算）”卡片。teardown 按**会话基线**归位（PiP → 标签 →
  窗口 → 侧栏宽度 → 开合 → 引擎偏好），只对真改过的用例发命令；派生字段
  （`min_width` / `content_min_width`）只验「store == AppKit」+ 稳定。归位后仍有
  `must_restore` 残留（派生字段除外）或归位失败 → 按失败算，走重跑 / flaky；
  `XHAN_UITEST_STATE_GATE=0` 关闸，`XHAN_UITEST_STATE_PROBE=0` 整体关闭。语义与字段政策见
  `docs/design/mac-apps/browser-uitest-harness/state-map.md`。
- **磁盘与构建缓存**：分支固定工作区（每分支默认 **4G 预算**，`uitest.json`/`uitest.local.json`
  的 `branch_budget_gb` 或环境变量 `XHAN_UITEST_BRANCH_BUDGET_GB` 可改；`uitestd status --disk`
  查看各 worktree 占用/预算/分项）：
  - 基准 app 构建缓存 `.opencode/uitest/cache/base-build.json` 记输入指纹（清单与工具链在
    `targets/xhan_helper/config.py`）；命中且实例清单/app 可执行文件/资源完好时跳过 xcodebuild
    （`--ship`/`--regress` 仍每次跑代码门 + 构建；`XHAN_UITEST_FORCE_BUILD=1` 强制重建，构建失败先清缓存）；
  - 后端二进制固定单份覆盖 `.opencode/uitest/cache/backend/xhan-helper`（`xhan-helper.key` 记源码
    key，源码变了才重编；旧的多份 `<key>/` 目录由 clean 清掉，不再按 key 堆多份）；
  - App DerivedData 固定 `.opencode/uitest/DerivedData`（原地增量复用）；`xcodebuild -jobs`
    在 ≤12GB 机器自动减半（`XHAN_UITEST_XCODE_JOBS` 可覆盖）；报告
    `.opencode/html/uitest-p0b/` 默认只留最新 1 份（`latest` 软链指向它），`slots/` /
    `backend-data/` 自动清；worker `TMPDIR` 指向 `.opencode/uitest/tmp/`（跑前/跑后清空），
    真实系统临时根保留在 `XHAN_UITEST_SYSTEM_TMPDIR`；
  - 每个测试实例的 CEF 启动克隆（`$TMPDIR/../X/xhanx.cn.xHelperMac.dev.<slug>.code_sign_clone`）、
    `chromium_chrome_url_fetcher_*`、数据根/日志根在实例结束（正常/取消/超时/daemon 恢复）由
    `cleanup_slug` 收掉（先确认实例进程退出；仍在运行的实例跳过克隆删除；`--keep` 保留实例数据根）；
  - 每次完整门前按 `tmp → 旧报告 → 后端缓存 → DerivedData` 顺序清到预算内，仍超则拒绝开跑；
    可用空间低于 15G 也拒绝（`XHAN_UITEST_MIN_FREE_GB` 可调）；
  - 清理入口 `make uitest-clean`（先看删什么用 `clean.sh --dry-run`）：默认清理旧 run/旧多份后端缓存/
    测试数据根/测试前缀 CEF 克隆/TMPDIR 残留（`peekaboo-see`、`xh-cef-*-probe`、测试前缀
    `chromium_chrome_url_fetcher_*`）/分支 tmp；**默认不再删共享** `~/Library/Caches/xhanHelper-uitest`
    （SourcePackages/settings/locks）和 CEF 共享缓存；`--all` 显式才额外清 CEF 缓存与当前
    worktree DerivedData（daemon locks 始终保留）。
- **并发守卫**：完整门持有全局 `gate` 锁；协调器运行期间手动 `--ship/--regress` 会直接拒绝。
- **一次性**：协调器跑完就退出；跨进程只靠 `jobs/` 目录 + flock，不是 daemon。

### 设备队列 uitestd（B12：单机唯一设备队列）

一台 Mac 上多 worktree / agent / nightly 都只提交作业，由唯一常驻 daemon 串行执行完整门（`run_parallel.sh`
与 `run_nightly.sh`）；队列持久、FIFO、可查/等待/取消，避免并发撞车和 8GB 内存打爆。设计见
[`docs/design/mac-apps/browser-uitest-harness/uitestd.md`](../../../../docs/design/mac-apps/browser-uitest-harness/uitestd.md)。

```bash
UITESTD=client/xHelper/scripts/uitest/uitestd

$UITESTD daemon install              # 安装/更新 LaunchAgent（先跑 preflight + launchd TCC 探针）
$UITESTD submit --worktree . --new --wait --json    # worktree 新增用例（相对 main merge-base 的 suite.json 基线）
$UITESTD submit --worktree . --only NODEID --wait --json  # 显式指定用例（可重复 --only）
$UITESTD submit --worktree . --fast  # 提交整档作业，立刻打印 job id（同 worktree+mode queued 默认去重）
$UITESTD submit --worktree . --fast --wait --json
$UITESTD status [JOB_ID] [--history N] [--json]
$UITESTD wait JOB_ID [--timeout SEC] [--json]
$UITESTD stop [--force]              # 取消当前运行中的 job（不用查 id）
$UITESTD cancel JOB_ID [--force]
$UITESTD logs JOB_ID [--tail N] [--follow]
$UITESTD report JOB_ID [--open]
$UITESTD daemon status [--json] | reload | tcc-probe
$UITESTD daemon uninstall [--force] [--purge]
```

- **状态与配置**（跨 worktree 可见；`XHAN_UITEST_QUEUE_DIR` 可覆盖）：
  `~/Library/Application Support/xhanHelper-uitest/`
  - `queue.db`（SQLite WAL，`PRAGMA user_version` 迁移，state dir 0700 / db 0600）：jobs / job_events /
    job_metrics / resource_profiles / daemon_state / daemon_events；终态 job 留 100 条、daemon_events 200 条，
    `logs/<job-id>.log` 0600 随 job 裁剪；迁移前备份 `queue.db.bak-<old>-<ts>` 只留最近 3 份；
  - `config.json`：全局配置（`version` / `queue` 共享 / `apps.xhanHelper` 超时与 `resource_guard` 模板）；
    修改后 `$UITESTD daemon reload`（或 SIGHUP）热读，非法配置保留旧值并写 `config_reload_error`；
  - `daemon.env`（可选，0600）：只放非敏感环境（额外 PATH、代理、`DEVELOPER_DIR`）；含
    `*_API_KEY`/`*_TOKEN*`/`*_PASSWORD*`/`*_SECRET*` 键会被拒绝；密钥仍只在 worktree `server/.env`/Keychain
    （daemon 不继承调用者 shell 环境；**新 worktree 若没有自己的 `server/.env`，先从主 worktree 复制一份**
    （已 gitignore）；自起后端需要的 `LLM_API_KEY` / `EMBEDDING_API_KEY` 等必须写在 worktree `server/.env`，
    缺失会报 `llm.api_key is required`）；
  - `helper/xhanHelperUitestd.app`：固定 TCC 身份 helper（bundle id `cn.xhan.xhanHelper.uitestd`，Apple Development 签名）。
- **运行环境与 TCC 授权**：LaunchAgent 不继承终端/IDE 权限，daemon 只带白名单环境（固定 PATH 含
  `/opt/homebrew/bin`，有 node/npm/go/agent-desktop/peekaboo）并通过固定 helper 启动。首次 `daemon install`
  会构建 helper 并通过 launchd 实跑 TCC 探针（AX 读取 list-windows、截图、System Events Esc）；被拒时命令会
  打印 helper 路径与系统设置链接：在「系统设置 → 隐私与安全性」给该 helper 一次性授予 **辅助功能**、
  **屏幕录制**，并在首次自动化弹窗/「自动化」里允许 **System Events**，然后重跑 `daemon install`。
  锁屏时队列等待 `waiting_resource: screen_locked`；每 job 由 `run_uitest.sh` 自起 `caffeinate`。
- **调度/资源**：daemon 持 `daemon`+`gate` 锁；严格 FIFO（没有用户空闲门/跳过队头）；
  要中止当前运行作业用 `uitestd stop`；ResourceGuard 每 2s 采样
  `memory_pressure -Q` / `vm_stat` swapout / load / disk，green/yellow/red 档位 + 历史 p90/recent_peak 做内存
  fit、yellow 降 1 slot、运行中 red 抢占重排（最多 3 次；抢占/准入原因写触发阈值与 mem/swap/load 样本）；
  构建期（worker 开跑前）忽略 swapout 抢占、仅 `mem_free < 8%` 极端不足判 red，worker 开跑后恢复全阈值；
  屏幕锁/磁盘 <15G/load 高会等待。抢占按进程树清理整组及改 session 的子进程。
- **构建并发**：`build_instance.sh` 给 `xcodebuild` 加 `-jobs`（≤12GB 自动减半，`XHAN_UITEST_XCODE_JOBS` 覆盖）。
- **守卫与兼容**：daemon 活跃时绕过队列直接执行旧入口会在顶部退出 2 并提示
  `client/xHelper/scripts/uitest/uitestd submit --worktree <path> --<mode>`
  （`--plan-only`/`--doctor`/`--build-only`、带 pytest 过滤参数的 `--dev-server` 与队列子进程
  `XHAN_UITEST_QUEUE_JOB` 放行）；队列子进程带 `XHAN_UITEST_QUEUE_JOB`（跳过 `gate` 获取，
  coordinator 提前写 `slugs.json`/`plan.json`，SIGTERM 走清理）。`run_nightly.sh` 在 daemon 活跃时转发
  `client/xHelper/scripts/uitest/uitestd submit --auto --wait`（轮到执行时才按该 worktree 的 fast 标记选 deep/regress/skip）。
  targeted job 是独立 mode，不写 fast 标记、不影响 nightly 选档。
- **worktree 契约**：`submit` 只接受含 `client/xHelper/scripts/uitest/QUEUE_CONTRACT.json`
  （`contract=1`、`app_id=xhanHelper`、无 `..` 的相对 `runner`）的 worktree；旧分支先合并 main。
  submit 用 worktree 的 `uitest.json`/`uitest.local.json` 快照 `slots`/`retry_failed` 进 job，daemon 用
  `--slots <effective>`/`--retry <snapshot>`；排队的 `auto` 在认领前解析。
- **失败/超时/清理**：超时按 mode（fast/safe/targeted 30m、ship/intrusive 1h、deep/regress 4h；`--timeout` > env
  `XHAN_UITEST_QUEUE_TIMEOUT` > config > 默认，从认领起算，排队不计）；daemon 重启遗留 running 标
  `interrupted` 不自动重排，queued 保留；清理钩子删 `<run_dir>/slots` + `adapter.cleanup_slug`
  （数据根/日志根/CEF 启动克隆/url_fetcher 临时目录），失败写 `cleanup_error` 不改终态；
  `wait` 退出码 0/1/3/124；子进程被信号杀 `rc=128+sig` + `killed_by_signal`。
  `uitestd status --disk [--json]` 显示各 worktree 分支工作区占用与预算。
- **生命周期/回滚**：B12 只管 state 目录与本次 run 直接产物，不跨 worktree 删构建缓存（各自
  `make uitest-clean`）；`daemon uninstall` 默认保留 queue.db/日志/config（queued 保留，重装继续），
  `--purge` 需队列为空或 `--force` 才清空删除；回滚到直接跑 = `daemon uninstall` 释放 gate；
  schema 迁移只 forward-only，降级用 `queue.db.bak-*` 恢复。daemon 代码升级后重新 `daemon install`
  （有 running job 默认拒绝，`--force` 先 cancel）；LaunchAgent 指向安装时的 worktree，worktree 移动后需重装。
- **纯逻辑单测**（无需 App）：`test_queue_store.py` / `test_resource_guard.py` / `test_uitestd.py`
  覆盖建表迁移、FIFO/去重/并发 claim、取消/抢占/profile 裁剪、资源档位/准入、CLI/daemon fake runner 集成、
  重启恢复、sleep/timeout/cancel、cleanup、config/env/preflight/plist/uninstall 等。

### 什么时候跑哪一档

- **worktree 开发完成（agent 自动选相关子集，不跑全量）**：按本次 diff 的文件/功能从 `CASES.md`
  和测试源码挑相关 `--only <nodeid>`（可重复；`--new` 只自动选相对 `main` 新增、不含修改后的旧用例），
  连同本次新增/修改的测试一起跑；targeted 只支持 `--slots 1`。选子集是 agent 的责任，不要求用户拍板。
  改到共享核心（启动、聊天 SSE、主布局、协议、队列等）或无法确定覆盖时，agent 自动跑非侵入的
  `--fast` 兜底；`--regress` / `--ship` 不自动跑，只在用户明确要求或 release/nightly 时使用。
  合并到 release 分支后再做总体回归（即使只有一个 worktree 也先跑子集）；交付时说明已跑/未跑及风险。
- **日常 / 提交前**：`--fast`（约 5–6 分钟，安全档，不碰鼠标/前台，可边用电脑边跑）。
- **需要侵入证据**：用户明确移交电脑后 `--intrusive`（约 15 分钟）；中途要停用 `uitestd stop`。
- **夜间补差**：`run_nightly.sh` 在 fast 绿后跑 `--deep`（侵入 + slow，实测约 16–17 分钟）。
- **完整回归**：只在发布/B10 前、夜间 `run_nightly.sh` / `--regress`（约 25 分钟）；
  它是**设备任务**，进队列串行跑，不是每个 worktree 的日常门。不要把完整门当调试循环，
  修失败先跑受影响分片。
- **侵入档准入/复审**：只收 safe 测不了的物理输入/系统 UI；新增用例必须回答
  “safe 为什么测不了”，写成 `@pytest.mark.intrusive("…")`（`catalog --check` 强制，
  缺理由跑不了），并定期 review 有没有能移回 safe 的。清单、收益账和待执行批次见
  [`docs/design/mac-apps/browser-uitest-harness/intrusive-tier.md`](../../../../docs/design/mac-apps/browser-uitest-harness/intrusive-tier.md)。
**agent 不得自行发起侵入档/完整门**；用户没明确移交电脑时只跑安全档、`--fast` 或 `--only` 相关分片；
`--regress` / `--ship` 仅在用户明确要求或 release/nightly 使用。
- **显式中止**：测试不再检测用户活动、不会自动暂停/跳过/重跑；跑中要停就执行
  `client/xHelper/scripts/uitest/uitestd stop`（取消当前 running job，SIGTERM 进程组并清理实例/后端）。

- `--ship` 从**当前 worktree** `go build` 并自起后端（独立 SQLite 测试库：`APP_ENV=test` +
  `XHAN_LOCAL_DATA_ROOT=<报告目录>/backend-data`，`XHAN_DISABLE_BACKGROUND_TASKS=1`）；
  主 worktree 的 `make dev` 可以同时跑，互不影响。端口优先 8080–8089 的空闲段，全占才用
  内核端口；启动后核对监听 PID 是自己（抢不到就 exit 3，不静默验别人的后端）。后端日志在
  报告目录的 `dev-server.log`，pid 在 `dev-server.pid`（跑完自动停）。自起同时拉一个本地
  假方舟（`fake_ark.py`，端口写 `fake-ark.port`、日志 `fake-ark.log`、请求形状写
  `fake-ark.requests.jsonl`），生图旅程用。
- 启动用 `server/.env`：当前 worktree 优先；没有就只读借用主 worktree 的（`git worktree list`
  第一项）。两处都没有 → exit 3。
- `--dev-server` 优先复用**本 worktree** 的 :8080（按监听进程 cwd 判断），否则也自起
  （同样用独立 SQLite）。复用 `make dev` 时写的是它自己的 dev MySQL——外部服务器不换库。
- `--dev-server` 可用显式 `XHAN_UITEST_DEV_SERVER` 连外部服务器，默认校验归属；连别的
  worktree / 远程服务器要加 `--allow-foreign-server`（只改客户端时用）。`--ship` 忽略该变量，
  始终从当前 worktree 自起（防止环境里残留变量让门验到旧进程）。
- `--ship` 顺序：`make -C server ci` → `ci-frontend` → `swift test` → 准备后端 + 注册测试用户 →
  构建测试实例（`--test-remote-server`，连上述服务器，不起自带后端）→ pytest → CDP 自检 →
  报告。任何一项失败 exit 1；后端/测试用户准备失败 exit 3（UI 未验，不算失败）。
- 每次运行注册 **独立测试用户** `uitest-<slug>-<时间戳>`（dev/test 都开了注册），token 只写进
  测试实例自己的偏好域 `xhanx.cn.xHelperMac.dev.<slug>`；不碰正常 dev/prod App 的登录态。
  跑完（非 `--keep`）清掉这些键；自起后端的数据跟报告一起留在 `backend-data/`（复用
  `make dev` 时才进 dev 库）。
- 真实旅程在 `tests/xhan_helper/test_journeys.py`（7 条；只有远程模式才跑，普通 `run_uitest.sh` 会 skip）：
  - `journey_01`：输入框 → 发送键 → 真实 SSE/LLM → 气泡出现回复 → API 里消息已落库。
  - `journey_03`：聊天触发 `image_gen.generate_image` → 本地假方舟返回 PNG → Swift 卡片渲染 →
    消息 `image_cards` 落库 → 私有原图带 token 200、裸链 401。只在自起后端时跑
    （`--ship` 或 `--dev-server` 自起；复用 `make dev` 会打真实 Ark，自动 skip）。
  - `journey_05`：账单/记忆卡片真实写库 → 两张分栏卡文案 → 点账单开列表、点记忆开详情（`--regress`）。
  - `journey_06`：卡片尺寸一致、叠卡层数与物理点卡展开（`--regress` + `intrusive`）。
  - `journey_08`：同会话两轮（每轮两张：文档+灵阅 / 账单+记忆）四类 push_card 字段/只读/点击打开 + 重载后卡片仍在（`--regress`）。
  - `journey_09`：`task(content)` worker 出 push 卡、plan 模式只读出卡且不写库（`--regress`）。
  - `journey_10`：普通查询不刷卡、推不存在 id 失败不出卡、日志无 panic/越权（`--regress`）。
- **API 旅程默认假 LLM**：`--fake-llm`（需 `--own-server` 或 `--ship`）起本地脚本化 LLM，
  注入 `XHAN_LLM_BASE_URL` / `XHAN_EMBEDDING_*`；`test_agent_journeys.py` 的 8 条按提示词
  回放 `expose_tools → 目标工具 → 收尾`，全跑约 0.2 秒（真实模型约 14 分钟）。并行门只对
  API worker 开启；UI 旅程（`test_journeys.py`）仍用真实模型守供应商契约。plan 模式的写
  工具仍由服务端拦截，假 LLM 绕不过去。
- 失败现场：pytest 钩子自动落 `artifacts/<用例>/`（窗口截图、AX 树、bridge 状态/日志、
  测试实例日志、后端日志、测试用户名）。报告 `report.html` 里有验收门表和失败现场。
- `--keep -- -k journey_01` 可单跑一条并留着实例手工点；其他 pytest 参数同理放 `--` 后面。
- 归属校验用 `lsof` 的监听进程 cwd；**合并回 main 不能替代校验**——门验的是正在跑的进程，
  不是 git HEAD。

### 基线契约与面板薄片（A）

- `seed.py`：每轮注册新测试用户后，用 `POST /api/bills/import` 写一条固定账单
  （`UITEST基线午餐`）；文档/灵阅没有创建 API，面板薄片按「有数据断言行、无数据断言空态」。
  图片有上传接口，`tests/xhan_helper/test_images.py` 用它造网格布局夹具。
- `targets/xhan_helper/fixtures.py`：测试数据工厂，只写自起测试 SQLite
  （`XHAN_UITEST_OUT/backend-data/xhan_helper.db`）和测试实例书架
  （`xhanHelper-dev-uitest-*/Books`）；路径不含 `uitest` 直接拒绝。文档/灵阅/账单/备忘/会话
  都带 `UITEST` 标记，`test_panels.py` 已改为直写夹具，不再为了列表调真实 LLM。
  `test_home.py` / `test_books.py` 的首页行与书架书同样来自这里（书籍模块级种、模块级清）。
- `targets/xhan_helper/fault_proxy.py`：`--regress` 时 App 连接本地故障代理（测试 API 仍直连
  自起后端）。默认透传；控制口 `POST /__fault` 可按路径注入 500 / 延迟 / 401，`DELETE /__fault`
  清空。SSE 走流式透传，不整包缓冲。种子/故障失败 → exit 3（UI 未验）。
- `tests/xhan_helper/test_contracts.py`（`no_app`，非 App worker）：9 个热点 GET 的顶层字段
  （`targets/xhan_helper/baseline/api-shapes.json`）、无 token 401、未知路由 404。
- `tests/xhan_helper/test_ui_contracts.py`（需要 App，留在 UI 分片）：主窗稳定 identifier
  （`targets/xhan_helper/baseline/ax.json`，只拦缺失，新增不拦；桥状态字段并入 `test_browser_bridge::test_01`）。
- `tests/xhan_helper/test_surfaces.py`：书架原生面板薄片 1 条（有书断卡片/无书断空态）；账单/文档/灵阅/图片的行渲染由各自域用例覆盖，全空态不再单独占 UI 槽。
- `tests/xhan_helper/test_images.py`（5 条）：图片网格同一行的卡片顶边对齐（有描述 / 无描述混排，守护 docs/bugs/090）；
  来源筛选「全部 / AI 生成 / 上传」只显示对应来源（服务端过滤），并覆盖分桶空态 +「显示全部」；
  灯箱开关→关闭回网格与未引用图单删合并为同条（删除后接口也不再返回）。
- `server/internal/controller/routes_test.go`：把 `r.Routes()` 快照进
  `testdata/routes.golden`（99 条）；改路由必须显式更新：
  `cd server && go test ./internal/controller -run TestRouteInventory -update-routes`。
- 覆盖边界与未覆盖项见 `targets/xhan_helper/baseline/coverage.md`（后台流水线、Web 前端、admin/分享、语音/MCP
  不在本门内）。

### 完整回归（B，`--regress`）

- `tests/xhan_helper/test_agent_journeys.py` 8 条 API/SSE 旅程：记账、文档、提醒、记忆、灵阅、检索、
  子任务（retrieval worker）、plan 只读安全。每条只断言 `tool_calls_json` 含目标工具 +
  对应 DB 行/效果，不看模型措辞；不点原生 UI，避免鼠标/焦点假红。
- `--regress` = `--ship` + 上述 9 条（含清单检查），约 10–15 分钟。
  `--ship` 带 `-m "not regress"`；`--dev-server` 只跑安全档（`not regress and not intrusive`），
  不碰物理鼠标/键盘/前台。
- 用例清单：`targets/xhan_helper/baseline/suite.json` + `tests/xhan_helper/test_manifest.py`；删/改名测试会让 `--regress`
  红（过滤运行 `-k`/`-m` 时自动跳过）。
- `files` / `browser` worker 需要客户端工具回传，API 层请求没有 `client_tools`，
  仍走手工联调；`task.run` 的接线由 retrieval worker 覆盖。

## P0b：一条命令跑自动用例

```bash
# 前置：python3 -m pip install --user pytest pytest-timeout==2.4.0；node + 全局 playwright
client/xHelper/scripts/uitest/run_uitest.sh uitest-probe
```

它会构建/启动实例（带 `--test-bridge --test-cdp`）、跑 pytest、跑 Playwright CDP 自检，
生成 `.opencode/html/uitest-p0b/<时间戳>-<slug>/report.html`（离线、浅/深色、字号切换），
结束时停掉实例与后端。要留着手工点：`XHAN_KEEP_INSTANCE=1 run_uitest.sh ...`。

分开跑（多 worktree 并行时自己套 `locks.py run instance:<slug> -- ...`）：

```bash
client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh uitest-probe --launch --bridge
cd client/xHelper/scripts/uitest
export XHAN_UITEST_LOCK_DIR="$HOME/Library/Caches/xhanHelper-uitest/locks"   # 与 run_uitest 共用 focus 锁
XHAN_UITEST_SLUG=uitest-probe python3 -m pytest tests/xhan_helper -q
node targets/xhan_helper/cef_check.cjs uitest-probe
```

测试桥只绑 `127.0.0.1`，端口由内核分配；端口/token 写在
`~/Library/Application Support/xhanHelper-dev-<slug>/test-bridge.json`（0600），
`--test-bridge` + 测试实例才启动，空闲 30 分钟自动停止。命令：
`state / open_url / open_file / open_file_panel / clear_data / set_engine / select_tab /
reset_engine_preferences / close_all_tabs / refresh_active_panel / refresh_conversations / reload_conversation / resize_window / show_launch_tip / simulate_launch / logs / quit`；
`reload_conversation` 等价 scene 激活刷新（当前会话从服务端 + 本地卡片存储重载）；
`open_file_panel` / `show_launch_tip` / `simulate_launch` 只给测试用（前者打开原生文件面板、面板内仍走原生交互；
后两者分别按需唤起小贴士卡、按真实启动时序重放引导/小贴士，测试实例平时不自动弹）；不做任意 JS eval，WK 不接。

CEF 的 CDP 端口由 `TestInstance` 派生（`XHAN_UITEST_CDP_PORT`），`--test-cdp` 时才开；
Playwright 必须用 `browser.contexts()[0].pages()` 里的现存页面，不能 `new_page()`
（会丢 profile/登录态）。

## P0c：macOS 原生 UI 用例

`tests/xhan_helper/test_native_ui.py` 共 7 条（其中 3 条——文件面板 `native_05` 与两条全屏——标了 `--regress`，不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑））；`tests/xhan_helper/test_deep_probe.py` 另加 2 条深度探针（浏览器历史/刷新走 `browser_tool` + `select_tab` 的桥/CDP 导航，safe；帮助与重看引导，intrusive）。
`tests/xhan_helper/test_contracts.py` 21 条 API 契约（`no_app`，非 App worker）；`test_ui_contracts.py` 1 条 UI 契约（AX identifier；桥状态字段并入 `test_browser_bridge::test_01`）；`tests/xhan_helper/test_surfaces.py` 1 条书架面板薄片；
`tests/xhan_helper/test_images.py` 5 条图片网格（布局、来源筛选、灯箱+单删、多选批删、分页）；
`tests/xhan_helper/test_documents.py` 5 条文档面板、`test_artifacts.py` 3 条灵阅面板（数据工厂直写测试 SQLite）、
`test_browser_surfaces.py` 4 条浏览器真实界面（起始页/地址栏建议/收藏夹/历史与下载面板）。
`--ship` 一起跑（53 条安全 App 分片 + 13 条侵入独占 + 210 条非 App worker，共 **276** 条），约 8–10 分钟（2 个安全 slot + 独占档）。
默认（无 flag）和 `--dev-server` 只跑安全档：53 条 App 分片 + 210 条非 App worker，
共 **263** 条（本地隔离模式下其中 2 条旅程 skip）。
`--fast` 跑所有非侵入、非 slow 用例，共 **287** 条（66 App + 219 非 App + 2 meta skip），目标 6 分钟内；
`--intrusive` 只跑 **24** 条侵入，`--deep` 跑 fast 的差集 **33** 条（24 侵入 + 9 slow）。
`--regress` 再跑 `regress` 标记的用例（API 工具旅程、右栏面板第二次点击、输入栏停止、
文件面板与两条全屏、窗口快捷键、拖拽、面板状态矩阵、文档/灵阅搜索、破坏性操作、设置、a11y、
窗口缩放压力、会话/安全等；另含 B12 设备队列与 targeted 子集等纯逻辑单测），共 **320** 条（294 个测试函数：75 App 分片 + 24 侵入独占 + 219 非 App + 2 meta skip），约 20–25 分钟；
同时启动故障代理。

### 用户在用电脑时：安全档 / 侵入档

大部分用例走桥状态注入 + AX 语义点击，不移动光标、不抢前台（安全档），可以边用电脑边跑。
标了 `@pytest.mark.intrusive` 的有 24 条：

- **agent 不得自行发起侵入档/完整门**：`--ship` / `--regress` 含侵入，必须等用户明确信号；
  用户在场或没给信号时只跑安全档，或按 `-k` / nodeid 跑受影响分片。
- 修失败先跑受影响分片验证，不要每修一条就重跑完整门（一轮 `--regress` 约 25 分钟）。

- `native_04` / `native_05`：溢出菜单 + 清除数据确认框、文件面板；`native_05` 不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）
- `native_06`：页面 HTML5 全屏进入原生全屏 Space，再发真实 Esc 退出；不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）
- `native_07`：真实键盘 ↑/↓ 召回发送历史（输入框需前台焦点）
- `native_08`：红 X 关窗 → 点 Dock 唤回（两轮 + 已可见再点一次守双开），再点黄/红验证唤回后红绿灯仍可用
- `native_10`：绿钮原生全屏 → 菜单「退出全屏幕」→ 回原尺寸；不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）
- `deep_05`：⇧⌘/ 打开帮助、7 步轮播（圆形箭头/左右方向键/跳步）、更多页 7 项、小贴士分区（开关 + 三组文案、删掉的说明行不再出现）、Esc 关帮助；测试桥唤起小贴士卡（单条静态、整窗居中、Esc/点卡片外/✕ 直接关闭）；模拟启动断自动弹出（引导优先互斥、逐条不重复出满即止）；重看引导浮层（自动前进/点卡片外退出/Esc 退出/退出提示）；真实键盘 + 布局几何断言
- `test_bug_resize_seam_drag`：物理拖拽
- `test_document_delete_confirm` / `test_artifact_delete_confirm` / `test_book_delete_confirm`：卡片菜单与确认框（菜单会抢前台）
- `test_font_scale_shortcuts`：Cmd+= / Cmd+- 真实键盘
- `test_image_lightbox_escape_closes` / `test_confirm_sheet_buttons_and_escape`：灯箱/确认框全局 Esc
- `test_chrome_close_tab_shortcut`：真实 ⌘⇧B 开合右栏 + ⌘W 关右栏当前 tab
- `test_input_enter_send_and_newline`：真实 Enter 发送 / Shift+Enter 换行
- `test_conversation_dropdown_switches`：点下拉行会抢前台（`--headed` 点击）
- `test_conversation_archive_on_hover`：真实指针悬停出归档键
- `test_conversation_new_chat_shortcut`：真实 ⌘N

- 默认（无 flag）和 `--dev-server` 用 `-m "not regress and not intrusive"`，完全不碰这些。
- `--fast` 用 `-m "not regress and not intrusive and not slow"`，再显式带上除 slow 外的
  regress UI；它不跑侵入、不弹蒙版，可边用电脑边跑。
- `--intrusive` 只跑这 24 条；`--deep` 跑侵入 + slow；`--ship` / `--regress` 带侵入段。
  侵入用例会直接跑，不再检测用户活动/自动等待/跳过/暂停重跑；要中止运行中的作业执行
  `client/xHelper/scripts/uitest/uitestd stop`（取消后清理实例与后端）。
- 侵入用例期间会显示全屏提示蒙版（「独占鼠标与键盘 · 中止：终端运行 uitestd stop」），
  不抢焦点、忽略鼠标；非侵入用例一开始就撤掉，不挡你用电脑。`XHAN_UITEST_NOTICE=0` 关闭。

### 布局几何（P0d）

`tests/xhan_helper/test_layout.py` 覆盖 `docs/bugs/033/014/034/025/032/085` 与右栏分隔线拖拽。rect 不存 golden：
桥的 `state.layout` 给 frame（`LayoutProbe` 在根坐标空间量），`state.layout_constants` 给
`LayoutConstants.swift` 的同一份常量；断言只做包含 / 不重叠 / 宽度跟随。

- `set_sidebar_width`、`set_pip` 是 DEBUG 桥命令，用来把宽度/PiP 状态设到断点，不靠拖拽；
  034 只看「功能按钮簇」的 rect，DEV 徽标是 debug chrome，不参与压卡片判定。
- `test_bug_resize_seam_drag` 用 `native.drag_xy` 物理拖拽，标 `@pytest.mark.intrusive` +
  `@pytest.mark.regress`；只有 `--ship`/`--regress` 才会跑。
- `targets/xhan_helper/baseline/layout-bugs.json` + `test_layout_manifest.py`：每条带 `<!-- layout -->` 的 bug 文档
  必须有样例（自动 / 脚本 / 手工原因），automated 样例必须真的被收集。

| 用例 | 验证 |
|---|---|
| `native_02` | 顶栏 5 个入口开 panel tab → `browser.closeAll` 回首页；后台点 tab 关闭；前台 App / 鼠标坐标不变 |
| `native_04` | 窄窗 `⋯` 菜单（Peekaboo 后台打开，断言菜单项，Escape 关闭，前台/鼠标不变）→ 清数据确认框（focus 锁下打开、点「取消」、前台恢复） |
| `native_05` | 打开文件面板；不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）：先激活实例，bridge 领域命令开面板；agent-desktop 按窗口 id 找 `local.html` 并 AXOpen，面板关闭后才回桥断言 `file://` + compat tab |
| `native_06` | 页面全屏；不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）：CDP 点击触发 `requestFullscreen` → 窗口铺满屏幕 → 真实 Esc（Peekaboo `--foreground` 全局按键，全屏窗在 AX 里不可见）退出并回原尺寸、页面 `fullscreenElement` 清空（087/088） |
| `native_07` | 发送一条唯一标记 → 清空 → 真键盘 ↑ 召回 → ↓ 回空草稿（发送历史） |
| `native_08` | 有 CEF 停车窗时红 X 关窗 → **真实点 Dock 图标**唤回（`open -a` / `open -b` / `NSRunningApplication.activate` 都不触发 `applicationShouldHandleReopen`）；两轮 + 已可见再点一次守双开；唤回后黄灯最小化→Dock 恢复、红灯仍可用（092） |
| `native_10` | 绿钮原生全屏；不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）：窗口铺满屏幕 → 菜单「显示 > 退出全屏幕」→ 回原尺寸；Esc / Ctrl+Cmd+F 会被 CEF 吃掉；往返后停车窗仍在（092） |

深度探针（`tests/xhan_helper/test_deep_probe.py`，同样只用测试实例）：

| 用例 | 验证 |
|---|---|
| `deep_04` | 桥/CDP 点链接导航（`browser_tool` + `select_tab`）→ 顶栏后退/前进 → 点击 `#reload` → 刷新（sessionStorage 计数证明真的重载，safe） |
| `deep_05` | ⇧⌘/ 打开帮助 → 快速上手 7 步轮播（圆形箭头/左右方向键/点进度）→ 更多页 7 项且无监控看板/诊断日志 → 小贴士分区（开关 + 语音/界面/内容、删掉的说明行不再出现）→ Esc 关帮助 → 测试桥唤起小贴士卡（单条静态、整窗居中、Esc/点卡片外/✕ 直接关闭）→ 模拟启动：引导优先互斥、逐条不重复且出满即止、出满后不再弹 → 重看引导浮层（20 秒自动前进、点卡片外/Esc 退出、退出提示）→ 卡片在 1379×870 / 1180×800 / 900×400 都不横向溢出 |

- 原生驱动在 `native.py`：agent-desktop 主、Peekaboo 兜底；窗口按实例 `pid` 选，不按坐标猜。
  **不允许按应用名定位**：同名 dev/prod 同时在跑时 `--app` 可能只返回另一个进程；所有
  `find` / `press` / `screenshot` 只带 `--window-id`，`agent()` 会直接拒绝 `--app`，
  `test_ownership.py` 另有一道全仓扫描。窗口在别的 Space 时会先按 pid/window-id 拉回
  当前 Space 一次（随后立刻还原用户前台），不会误判成「窗口不存在」。
  `activate()` 会把测试主窗带回当前 Space 并聚焦——多实例/跨 Space 时只 `open -b` 激活 App
  不够，物理拖拽会落到别的窗口上。
- Dock 唤回用例（`native_08`）用 System Events 点 Dock 图标；首次运行若弹
  「自动化」权限，允许终端 / OpenCode 控制 System Events。Dock 项定位走
  `dock_items.swift`（AXURL + 是否运行），同一 app 路径的 dev / 测试实例不会点错。
- 菜单/确认框/文件面板走 `focus` 锁；交互走 AX/键盘，结束后把前台还给原 App。
  后台用例 `native_02` 不抢前台、不动鼠标并断言前台/鼠标不变；`native_04` 的菜单段也是
  后台打开、断言前台/鼠标不变，随后的确认框属于侵入档（见上）；跑中要停用 `uitestd stop`。
- 文件面板是 app-modal：打开期间 bridge 会被 `runModal` 阻塞，所以面板打开前先激活实例，
  面板期间只用 agent-desktop 按窗口 id 交互，面板关闭后才回桥断言。默认目录固定为
  `<dataRoot>/uitest-open`（`LocalPaths.testOpenDirectory`），测试把 `local.html` 放进去，
  不碰用户文件；正常实例仍用系统默认目录。

## 前置

- xhanHelper 已在运行，**右侧栏浏览器已打开**，当前是 http(s) 页面（引擎切换按钮才可用）。
- 如果同时开了 release + Debug（同名 App），用 `--pid` 指定目标；探针不会猜实例。
- 宿主进程（Terminal / OpenCode）已有 **辅助功能** 与 **屏幕录制** 权限。
- 安装两个工具：
  ```bash
  npm install -g agent-desktop
  npm install -g @steipete/peekaboo
  ```
  Peekaboo 也可以走 `brew install openclaw/tap/peekaboo`（本机 GitHub 不通时 npm 更快）。

## 运行

```bash
# 仓库根目录
python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --dry-run   # 只检查环境
python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py            # 双工具对比
python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --pid 74136 # 指定 Debug 实例
python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --tool peekaboo
python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --include-menu  # 会抢前台
python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --self-test     # 纯逻辑自检
```

输出默认在 `.opencode/html/uitest-probe/<时间戳>/`（已 gitignore）：

- `report.html` — 带浅/深色与字号切换的阅读报告（截图已内嵌）
- `report.md` / `report.json` — 同一份数据
- `*-window.png`、`menu-open.png` — 证据截图
- `*-click.json` — 工具的原始 click 载荷（排查用）

## 多实例（P0a.5）

一个 worktree = 一个实例：Debug bundle id 后缀、数据根、端口、CEF 缓存、偏好域都独立。

```bash
# 构建 + 后台启动；首次会复制共享 SwiftPM 缓存
client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh uitest-probe --launch
# 需要 bridge + CDP 时再加 --bridge
client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh uitest-probe --launch --bridge
```

- 实测（本机 8GB M1）：冷 DerivedData 89s、no-op 7s、改 Swift 21–26s、改 `.mm` 12s、
  后端打包 10s。构建加 `-disableAutomaticPackageResolution` + 共享 `SourcePackages`，
  本机 GitHub 不通也能离线构建。
- 后端产物缺失/过期才重打；缺 `front-end/node_modules` 会明确报错并给 symlink / `npm ci` 提示。
- 实例清单：`.opencode/uitest/instances/<slug>.json`（commit、app、bundle id、实际 pid/端口）。
- `Local.override.xcconfig` 由 `override_state.py` 管：只备份用户手写文件；SIGKILL 留下的脚本残留
  不会被下一次运行当成用户文件，下一次运行会还原/清理（见 design.md §12）。
- 归属自检：conftest 在每条用例前核对桥的 pid/bundle/slug 与 `instance.json`、主窗属于该 pid；
  不一致直接失败，不继续点。`--doctor` 可随时人工核对整机进程。
- 数据：`~/Library/Application Support/xhanHelper-dev-<slug>`（DB/CEF/图片/埋点）；
  日志：`~/Library/Logs/xhanHelper-dev-<slug>`；偏好：`xhanx.cn.xHelperMac.dev.<slug>`。
- 测试实例默认强制走自己的本地后端；`--remote-server`（验收门/`--dev-server`）例外：
  连自起后端（独立 SQLite）或显式外部 dev 服务器，不起内嵌后端。不读 Keychain（token/密钥用测试值），CEF 加
  `--use-mock-keychain` —— 不会弹「Chromium Safe Storage」系统授权框。
- 后台 `open -n` 可能先只起进程、不建窗（SwiftUI Window 场景延后创建）：脚本会再按
  bundle id 激活一次并等窗口出现，随后把前台还原成原 App。启动瞬间会闪一次前台。

跨 worktree 锁（stdlib `fcntl`，无第三方依赖）：

```bash
# 手工跑锁必须和 run_uitest/build_instance 共用同一目录，否则拦不住并发构建
export XHAN_UITEST_LOCK_DIR="$HOME/Library/Caches/xhanHelper-uitest/locks"
python3 client/xHelper/scripts/uitest/drivers/locks.py run build -- xcodebuild ...
python3 client/xHelper/scripts/uitest/drivers/locks.py run focus -- <菜单/对话框用例>
python3 client/xHelper/scripts/uitest/drivers/locks.py sem 2 -- pytest -n 2
python3 client/xHelper/scripts/uitest/drivers/locks.py self-test
```

锁目录 `~/Library/Caches/xhanHelper-uitest/locks`；命名约定 `build` / `instance:<slug>` /
`focus` / `mouse`。已知：CEF 面板刚打开时 agent-desktop 的全局窗口清单可能短暂不稳定
（`TIMEOUT`，`global_window_inventory_unstable`），等 2–3s 重试一次即可。

## 它做什么

默认只做一组 **可逆** 动作，每个工具各跑一遍：

1. 读 AX 树，找到引擎切换按钮（help 文案以 `当前：` 开头）。
2. 后台点一下（CEF ↔ WK）。App 会**新开并激活**一个 tab，原 tab 不动。
3. 等新 tab 的 help 文案变化；状态一变化就记下这颗 tab 关闭按钮的坐标（Peekaboo 再叠加标题）。
4. 只关掉**刚新开的那个 tab**：之后只关坐标 ±2 且标题匹配的唯一一颗，找不到/多个/关不掉都停手，
   绝不按“最右侧”猜。关后核对这颗已消失。agent 点在窗口边缘被裁掉的按钮会失败，
   脚本用 Peekaboo 兜底收尾（报告里标 `cleanup_fallback`）。
5. 记录前台 App、鼠标位置、进程数 / RSS / CPU，再截一张窗口图（清理后的状态；
   切换证据在 `report.json` 的 click / wait_samples 里）。
6. 每跑完一个工具就恢复一次站点引擎偏好；全部结束再兜底恢复一次。

`--include-menu` 额外把窗口缩到 980pt 宽，让顶栏出现 `⋯`：

- agent-desktop：点 `⋯` 预期 `POLICY_DENIED`（headless 不允许打开菜单）。
- Peekaboo：实测可以后台打开菜单，且**前台仍是原 App**（Debug 复跑，OpenCode 未变）。
  关闭优先用后台 Escape，被拒才前台 Escape，之后把原前台 App 还回去。
- 菜单证据用 `screencapture -l <window>`，因为 `peekaboo see --path` 的窗口截图不含 popup。

## 安全边界

- **不启动 App**；只操作已在运行的实例。
- 引擎切换会按 App 既有逻辑写站点引擎偏好。脚本在开跑前快照 `xhan_engine_preferences_{prod,dev}`，
  结束时用 `defaults write/delete` 恢复并回读校验。
- 每次点击都由脚本自己触发；不启动 App、不杀进程、不改数据库。
- 菜单测试会打开真实菜单，可能抢前台；默认关闭。
- 如果测试期间有人动电脑，前台/鼠标检查记为 ⚠️（warn），不误判成工具问题。

## 已知限制（实测）

- **agent-desktop 拒绝后台键盘**：`press cmd+w` 报 `ACTION_FAILED`（窗口不持有键盘焦点，
  需要 `--headed`）。所以后台关 tab / 按 Escape 只能靠点按钮。
- **agent-desktop 拒绝会弹菜单的控件**：`⋯` 直接 `POLICY_DENIED`。这是它的安全策略，不是 bug。
- **agent-desktop 的 snapshot 不带 `help`**：引擎状态只能靠按钮的 `name`
  （`地球仪键` = CEF，`Safari浏览器` = compat），无法按 tooltip 区分两个地球仪按钮。
- **agent-desktop 在窗口边缘点不到被裁掉的控件**：Debug 窗口 1379pt 时曾出现新 tab 关闭按钮
  x=1391.5 被裁、agent 点击无效；脚本用 Peekaboo 兜底关掉（`cleanup_fallback=peekaboo`）。
  无人干扰复测时 agent 自己关成功，说明与窗口宽度/裁切有关，兜底仍保留。
- **Peekaboo 的 AXPress 可能「返回成功但没执行」**：脚本会记录 click 载荷、等待状态变化；
  失败时把原始载荷留在 `*-click.json` 里，方便对照。首轮曾把「兼容模式的 help 也含主引擎」
  误判成 CEF，已修（按 `当前：` 前缀判断）；Debug 复跑两个工具都 PASS。
- 偏好是走 `defaults` 改文件 + 回读校验；运行中的 App 走 cfprefsd，理论上仍可能晚一步
  覆盖。真发现恢复失败，用测试桥 `reset_engine_preferences`（或
  `defaults delete <测试实例域> xhan_engine_preferences_<env>`）兜底，再重启 App。
- 屏幕锁定 / 显示器休眠时，AX 与窗口截图都会失效（`CGSSessionScreenIsLocked=true`）。
  `run_uitest.sh` 开跑前检查锁屏（锁着直接 exit 3），并在运行期间自动起 `caffeinate -dims`
  防空闲睡眠；**手动锁屏**它挡不住，跑之前别锁。
- 菜单是否真的打开，以 `screencapture -l` 的 `menu-open.png` 为主证据（能拍到 popup）；
  脚本另外对比 `agent-desktop snapshot --surface menu|popover` 的前后差异（`menu_surfaces`），
  但 popup 不一定出现在这两个 surface 里，所以该对比是 info，不作为门槛。
- P0b 的 `state` 能读侧栏/tab/窗口/modal 窗口；P0c 的菜单项断言走 Peekaboo `see`
  （agent-desktop 读不到这个 SwiftUI Menu popup）。WK 的 `file:` 链接拦截也没纳入（WK 未来会移除）。
- `test_window_chrome.py` 的 1 条用真实键盘（⌘⇧B / ⌘W），属于侵入档，不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）。
- `native_04` / `native_05` / `native_07` 是 focus 用例：会短暂抢前台（键盘/AX 交互，不动鼠标），属于
  侵入档；只断言前台恢复。`native_02` 与 `native_04` 的菜单段后台打开且不抢前台；`native_04` 随后的确认框会短暂抢前台，整体属于侵入档。
- `native_06` 会切到全屏 Space 并发真实 Esc，不进 `--ship`（`--regress`、`--deep`、`--intrusive` 会跑）；失败时用 `close_all_tabs`
  兜底退全屏，实例是 disposable 的。
- `native_08` 会关窗 / 最小化并点 Dock 唤回（真实系统窗口操作）；`native_10`
  进原生全屏 Space 后走菜单退出（Esc / Ctrl+Cmd+F 会被 CEF 消费，不能用来收尾）；失败时
  实例可能留在全屏 Space，重跑 `build_instance.sh` 即可。
