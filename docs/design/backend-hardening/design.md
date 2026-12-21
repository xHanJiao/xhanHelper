# 后端生产就绪加固 · 设计

> 估算（开工）：4 面 / 2 缝（1 条需先建探针：守护权限）/ 2 次真机往返 / 1 个待拍决定；批次 1–3 约 10–16 小时。
> 估算（定稿）：同上；AutoMigrate 那条缝已拍板「本次不换框架，只加快照」，守护已拍板 systemd（B）。

## 要解决什么

后端代码本身可用，生产风险集中在「出事没人拉、发布坏了不能退、改动没有护栏」：

1. 线上没有进程守护：systemd 只是 init，没有 `xhan-helper` unit，也没有 supervisor；进程是 nohup 启动，崩溃后不会自动拉起。
2. 部署没有健康门禁和回滚：上传后直接替换旧二进制、重启、`sleep 2` 查 PID；新进程是否真的健康没人验，旧二进制也没留。
3. 缺少自动化护栏：没有 CI、没有 pre-push；warmup 里有 `log.Fatalf` 会拖垮启动；两处吞 DB 错误；MySQL 连接池没设上限。

## 不做什么

- 不换 AutoMigrate 框架，不做 baseline；只加部署前后 schema 快照。
- 不接 Prometheus / Grafana，不做 `slog` 全量迁移，不收紧 CORS `*`。
- 不清理全部 `_ =`，只修影响错误契约的三处。
- 不做自动部署，不接 macOS runner，不恢复已停用的 `make test`。
- 不在生产做破坏性回滚演练；回滚逻辑在本地用假二进制演练。

## 批次 1 · 本地护栏 + 代码小修（不动生产）

### CI 入口

- `make ci`：`go build ./... && go vet ./... && go test ./... -count=1`。
- `make ci-frontend`：`cd ../front-end && npm test && npm run build`。
- `.githooks/pre-push`：依次跑上面两个目标；`make hooks` 把它复制到当前 Git hooks 目录（不覆盖本机已有的 `pre-commit`，例如 gitleaks/gofmt）。
- `.github/workflows/ci.yml`：两个 Linux job（Go / 前端），push 与 PR 触发，不部署、不接 macOS。Free 私有库不能把 check 设为 required，所以 pre-push 是硬门禁，Actions 负责自动跑和留记录。**新 clone 首次必须跑 `make hooks`**，否则 hook 不生效。

### 错误路径

- `internal/agent/retrieval/history_source.go`：warmup 列 embedding 失败时不再 `log.Fatalf`，记录后停止加载历史向量，服务继续启动；历史检索降级为空。
- `internal/agent/subagent.go`：`task_id` 续跑时，`FindByID` 的真实 DB 错误要返回明确失败；`GetExtra` 失败同样返回失败，不再按「不可复用」静默放过。
- `internal/agent/retrieval/entity_source.go`：`BatchGetByParentIDs` 失败时记录并跳过本页 chunk 回填，embedding 继续；不把查询失败当成「没有 chunk」而重复建 chunk。

### 连接池

`internal/service/db.go` 只对 MySQL 设置：最大连接 20、空闲 10、连接生命周期 30 分钟。SQLite 不动，避免影响本地版。

### 日志

- `/api/chat`、`/api/chat/tool-result` 只记请求体长度，不记对话内容。
- 每个请求生成 `X-Request-ID`，回写响应头并写进访问日志；CORS 的 `AllowHeaders` / `ExposeHeaders` 补上它。
- 现有登录/注册/改密的 body 打码保持不变。

### 验收

`make ci`、`make ci-frontend` 全绿；新增日志测试覆盖「聊天 body 不落内容」「request id 回写」。

## 批次 2 · 部署健康门禁 + 自动回滚（重启 1 次）

### 结构

- `scripts/deploy-remote.sh`：本地入口，负责上传并调用远端激活脚本；`deploy` / `deploy-backend` / `deploy-only` 共用。
- `scripts/activate-release.sh`：远端激活，负责锁、schema 快照、备份、替换、重启、健康检查、失败回滚；可单独手动执行。
- `scripts/test-activate-release.sh`：本地假二进制 + 假健康端点，验证成功与失败回滚两条路径。

### 流程

1. 本地 `scp` 二进制为 `xhan-helper.tmp`，同时上传配置、控制脚本、迁移文件。
2. 远端 `flock` 部署锁，避免两个部署同时替换二进制。
3. 部署前 `dump-db.sh --schema-only`（保留 10 份）。
4. 新二进制 `-check-config`；失败则还原旧配置、不动旧进程。
5. activity 门禁：`xhan-helper -activity-status` 报 `running=true` 时拒绝重启、保留旧进程；确认要打断重建时用 `FORCE_DEPLOY=1` 越过。
6. 备份当前 `xhan-helper` 为 `xhan-helper.prev`、旧配置为 `conf/*.yaml.prev`，替换并重启。
7. 健康检查：`http://127.0.0.1:<port>/api/health`，端口从 `conf/config.prod.yaml` 解析；默认 600 秒内连续两次 200（可用 `HEALTH_TIMEOUT` 覆盖），接受 `starting` / `ready`，避免 AutoMigrate 期间误杀。
8. 成功：记录时间 + git SHA，部署后再做一次 schema 快照；`.prev` 保留供手动回滚。前端先上传到 `front-end/dist.new`，后端成功后才切换。
9. 失败：还原旧配置、恢复 `.prev`、重启、再验健康；仍失败则明确报错，交人工处理。

### schema 快照

`dump-db.sh` 新增 `--schema-only`，输出到 `mysqldumps/schema/`，保留 10 份；每日 03:00 全量 dump 保持不变。快照只用于审阅与回滚参考，不是数据回滚。

### 验收

- 本地自测：成功路径 `.prev` 存在、退出 0；失败路径恢复旧二进制、退出 1；activity 重建中拒绝重启、`FORCE_DEPLOY=1` 可越过。
- 真机：先做一次 no-op 部署（同版本二进制），确认 `.prev`、健康门禁、部署日志；再发布批次 1。

## 批次 3 · systemd 守护（重启 1 次）

### 方案

- `deploy/systemd/xhan-helper.service`：`Type=simple`，`Restart=always`，`RestartSec=2`，`StartLimitBurst=5/60s`，`LimitNOFILE=65535`；`EnvironmentFile` 注入生产变量；`ExecStartPre` 跑 `-check-config`。
- `deploy/systemd/xhan-helper-health.service` + `.timer`：每分钟探一次 `/api/health`，处理「进程在但卡死」；启动宽限 600 秒（`STARTUP_GRACE`），避免 AutoMigrate 期间误杀；锁放 `/run/xhan-helper/`，不跟手动停服抢。
- `scripts/install-systemd.sh`：root 一次性安装 unit、timer、健康脚本、sudoers 最小规则；从 `.env.prod` 读变量，缺失则拒绝安装。
- `scripts/control-xhan-helper.sh`：检测到 unit 时改走 `sudo -n systemctl restart xhan-helper`，否则保持 nohup。
- `scripts/dump-db.sh` / `control-xhan-helper.sh` 会优先加载 `.env.prod`，systemd 迁移后每日 dump 和 nohup 回退都不依赖 shell profile。

### 资源影响

同一个 Go 二进制，内存基本不变；systemd 是 PID 1，不是额外常驻进程。日志走 journald，不额外落文件；不设 `MemoryMax`，避免 OOM 杀。

### 验收

- `systemctl status xhan-helper` 为 active；`systemctl restart` 后在健康门禁窗口内恢复 ready（默认 600 秒）。
- 手动 `kill` 主进程，2 秒级自动拉起。
- 模拟卡死（`kill -STOP`）后，健康 timer 在一个周期内重启。
- 部署脚本走 systemd 重启路径成功。

### 切换命令（由用户在服务器执行）

```bash
# 1. 准备环境变量文件（权限 600，属主为部署用户；值从现有 shell profile 迁移）
#    逐行写成 KEY=VALUE，不要写 export（systemd 不认 export 前缀）
cd "$DEPLOY_PATH"
cp deploy/systemd.env.example .env.prod
$EDITOR .env.prod
chmod 600 .env.prod
chown "$(id -un):$(id -gn)" .env.prod

# 2. 一次性安装（root）
sudo bash scripts/install-systemd.sh

# 3. 验证
systemctl status --no-pager xhan-helper
curl -s http://127.0.0.1:8088/api/health
journalctl -u xhan-helper -n 50 --no-pager

# 4. 回滚到 nohup（仅 systemd 出问题时）
sudo systemctl disable --now xhan-helper xhan-helper-health.timer
sudo rm -f /etc/systemd/system/xhan-helper.service /etc/systemd/system/xhan-helper-health.* \
  /etc/sudoers.d/xhan-helper /usr/local/bin/xhan-helper-health-check
sudo systemctl daemon-reload
cd "$DEPLOY_PATH" && bash scripts/control-xhan-helper.sh
```

> `main` 已包含 image-refs Release B。若线上还没上过 Release B，部署前必须先跑
> `document-image-refs` 回填（见 `docs/design/document-image-refs/design.md` §六）；
> 已上线则跳过——回填应已在 Release B 之前完成。no-op 部署不受影响。

## 统一验收

| 批次 | 验证 | 通过标准 |
|---|---|---|
| 1 | `make ci`、`make ci-frontend` | 全绿；新增测试通过 |
| 2 | 本地回滚自测 + 真机 no-op 部署 | `.prev` 存在；健康 200；失败能自动回滚；聊天/工具调用正常 |
| 3 | systemd 启停、kill、STOP | 自动拉起；健康恢复；部署走 systemd 成功 |
| 未验 | 压测、MySQL 参数核查、N+1 全量扫描、完整恢复演练 | 本次不做，留作下一轮 |

## 风险与边界

- health 接口有意不探数据库；DB 挂了进程仍可能返回 200，这是现有语义，不在本次改。
- schema 快照不是数据回滚；数据兜底仍是每日全量 dump。
- systemd 切换需要一次性 root，并迁移 7 个环境变量；漏一个服务起不来，靠 `-check-config` 拦住。
- `.prev` 只保留一份；连续两次坏发布时，回滚目标是上一次发布的版本，不是更早版本。

## 后续变更

- 2026-11-30：方案定稿，批次 1–3 实施；守护选 systemd（B），AutoMigrate 不换框架。
- 2026-11-30：合入 `main` 后发现其已含 image-refs Release B，上线顺序补充为「回填 → 部署 → 再回填」；`make hooks` 改为复制到默认 hooks 目录，保留本机已有 `pre-commit`。
- 2026-11-30：`activate-release.sh` 增加 activity 重建门禁（`-activity-status`）；activity 重算改为墙钟夜间窗口，见 `docs/bugs/079-activity-recompute-restart-storm.md`。
- 2026-12-21：`X-Request-ID` 生成位置从 `RequestLogger` 迁到 `RequestMetaMiddleware`（`middleware/meta.go`），仍服务端生成、回写响应头并进访问日志，对外行为不变；详见 `docs/design/api-versioning/design.md`。
