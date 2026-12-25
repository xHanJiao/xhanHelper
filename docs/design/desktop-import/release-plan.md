# 桌面导入 + 灵阅安全 HTML Profile v1 · 上线方案

> 状态：已按 reviewer 第一轮意见修订（2026-12-21）
> 依据：`design.md`（v2）、`test-cases.md`（v2）、`verification.md`
> 已验证功能基线：`main` 的 `e603eb7d`（功能合并）+ `5ce424ad`（常驻探针 / B-11 桌面 Chrome / WK 自定义 scheme 导航响应修复）。上线前以当时 `main` HEAD 为准，并把 SHA 记进部署日志。
> 执行边界：本文档所有生产命令由你执行；agent 不部署、不重启生产、不写生产库。文档不写密钥、服务器 IP、真实 token。

## 0. 一句话方案

**先装 nginx（content 新站 + helper 脱敏）→ 再部署 `allow_scripts=false` 的兼容底座**（后端 + 前端 + DB 新列）→ 完成旧页/分享/日志/客户端回归 → **最后按决策门打开 kill switch** 验收新页交互。任一阶段失败按 §6 回滚；最快止血路径是把 `artifact.allow_scripts` 改回 `false` 并重启。

顺序理由：新后端 + 新前端的 Web 灵阅详情与分享 wrapper 会立即把 iframe 指向 `content.xhanx.cn`；若 content nginx 后装，旧分享和 Web 灵阅会有一段必然打不开的窗口。先装 content nginx 时旧后端对 `/a`、`/s` 返回 404（无人使用，无害），随后 `make deploy` 完成即无缝可用。

不变量：

- 老产物 `policy_version=0` 永远静态、无 JS；新产物/导入为 v1，但 v1 只有在 `allow_scripts=true` 时才执行内联脚本。
- 内容端点安全头由 Go 下发，nginx 不得覆盖或补 `X-Frame-Options`；token 只在 query，日志和错误日志不得落 token。
- 下载 / PDF / 老客户端始终静态（`?inline=1` / `?static=1`）。
- 上线过程不删老数据；DB 仅由 AutoMigrate 增加 `artifacts.policy_version` 列（默认 0）。

## 1. 上线范围

### 1.1 本次包含

| 层 | 变化 | 上线动作 |
|---|---|---|
| 后端 | 新端点 `/api/documents/import`、`/api/artifacts/import`、`/api/artifacts/:id/render-url`、`/a/:id`、`/s`；`policy_version` / `effective_js` 字段；`artifact.allow_scripts`（默认 false，重启生效）；`server.content_origin` / `web_origin` release 必填；Cookie 跨源 Origin 校验；分享页改 wrapper + 内容域 iframe | **先装 nginx**，再 `make deploy` 部署新二进制 |
| DB | `artifacts` 表新增 `policy_version int not null default 0`；老行保持 0 | 启动时 AutoMigrate；部署前全量备份 |
| 前端 | 分享页 / 灵阅 Web 查看走 `render-url` 内容域 iframe；无新导入 UI（导入仅 macOS） | `make deploy` 同时构建并切换 `front-end/dist` |
| macOS 客户端 | 文档/灵阅面板导入按钮 + 拖拽、批量导入结果面板；灵阅 v1 沙箱 WKWebView；下载/PDF 静态；修复 WK 自定义 scheme 导航响应判断（原先会白屏） | 你在 Xcode 重新构建安装，做真实导入 / 静态导出 / 开启后交互冒烟 |
| 运维 | 新增 `server/nginx-content.conf`（content.xhanx.cn）；`server/nginx-helper.conf` 更新：share token 访问日志打码（含未知多段路径兜底）、**80 跳转块关闭访问日志**、`error_log crit`；Go RequestLogger 同步覆盖 `/api/share/*` 多段兜底 | 手动安装两个 nginx 站点并 reload；先扩证书 SAN |
| iOS | 仅新增 DEBUG-only `SandboxProbeView`；正常构建不含探针 UI，行为随 API `effective_js` | 不跑 iOS 探针（按你拍板，见 §1.2） |

### 1.2 明确不做 / 已接受残余

- **B-11 真实浏览器只做了桌面 Chrome**（macOS + Google Chrome 159，8/8 PASS）。桌面 Safari、Android Chrome、iOS Safari、iOS 探针真机/模拟器运行按你拍板不做不验（“iOS 不用管”）。
- **既有门禁仍要求 iOS 探针通过才可线上开 JS**（`design.md:289`、`test-cases.md:5/:27/:150`、`verification.md:4/:29`）。`allow_scripts` 是服务端全局开关：**开了之后 iOS 客户端打开 v1 页面也会真正执行内联脚本**，不是保持静态。若本次就要在线上打开，这是一个需要你明确接受的残余风险（见 §7 D1）；选 A 时必须按仓库规则在设计/测试/验证文档追加「后续变更」推翻旧门禁并记录残余。
- macOS App 的导入 UI 与 WK-11/12/13 PDF 真机交互此前只做 typecheck/单测与真实 Chrome 验收；本次上线窗口内必须补做客户端冒烟（§4 Phase 2/3），未做则列为已知残余。
- Web / 分享 D13 残余接受：iframe 脚本可自导航 / 带页自身内容外发 / 泄露访客 IP；不得读取宿主 Cookie 或其它数据。
- 可信 HTTPS canary + 本地 CA 预装、真实 11 HTML + 4 MD 全量导入的线上复跑不做（dev 已按 manifest 验收）。
- 不换独立注册域（D10）；不做旧数据迁移 / 回填；不做 iOS / Web 导入入口；不自动部署。

## 2. 变更与依赖要点（容易踩的坑）

1. **`make deploy` 会覆盖远端配置**：`deploy-remote.sh` 上传仓库的 `conf/config.yaml` 与 `conf/config.prod.yaml`（先备份 `.prev`）。任何只在远端手改过的配置（包括提前加的 `artifact.allow_scripts: true`）都会被覆盖。部署前必须先 diff 远端配置；Phase 3 改开关也要记住下一次部署会覆盖（见 §5/D1）。
2. **仓库 prod 配置现状**：`conf/config.prod.yaml` 已有 `content_origin: https://content.xhanx.cn`、`web_origin: https://helper.xhanx.cn`；无 `artifact.allow_scripts`，继承 base 的 `false`。`allowed_users: [your-username]` 是仓库现状（`registration_enabled: false`，不影响老用户登录）；若远端与此不同，按 §3/Phase 0 对账后再决定。
3. **证书不是通配符**：`design.md` §八 已实测现有 SAN 为 `xhanx.cn` / `helper.xhanx.cn` / `blog.xhanx.cn` / `buildings.xhanx.cn`（4 个精确域名）。必须用 certbot `--expand` 把 `content.xhanx.cn` 加进原 lineage：先装好 content 的 80/443 server 块（`certbot --nginx` 需要匹配的 server 块），再按**当前实际 SAN**逐字拼 `-d`（不要漏原有域名），扩前备份证书/续期配置，扩后核对 SAN + `certbot renew --dry-run`（O-08）。
4. **`nginx-helper.conf` 不在 git**：它被根 `.gitignore:44` 忽略（不是 `server/.gitignore`），是线上 helper 站点的本地版本化副本。`make deploy` 只会把它归档上传到 `$DEPLOY_PATH/nginx-helper.conf`，**不会自动安装到 `/etc/nginx/`**。部署前确认本地这份含 `xhan_helper_log_uri` / `xhan_helper_redacted` / `~^/api/share/([^/]+).*$` 兜底 / 80 块 `access_log off` / `error_log … crit`（本轮评审已同步修本地文件与 tracked 模板 `server/nginx-helper.conf.example`）。
5. **两个 nginx 都要动**：content 域用仓库模板 `server/nginx-content.conf`（域名/证书路径是占位符，需替换）；helper 域手动覆盖为本地新版。content 域**不能**有 `X-Frame-Options`，不能开访问日志（80 块也要关）；helper 的 80 跳转块原配置会落默认日志，已改为 `access_log off`。
6. **nginx 备份不要放 `sites-enabled/`**：该目录被 include，留 `.bak` 会多加载一份旧 server 块（`conflicting server name`，含 map 时甚至 `duplicate map`）。备份放到 `/root/xhan-nginx-backup/` 等 include 之外。
7. **配置只在进程启动时读取**：改 `artifact.allow_scripts` 后必须重启 `xhan-helper`；重启后健康检查从 `starting` 到 `ready`，部署脚本最多等 600 秒（连续两次 200 才算健康）。
8. **回滚是成套的**：旧二进制没有 `render-url` 等新端点，回滚后端必须同步恢复旧前端 `front-end/dist`；旧 `conf/*.yaml.prev` 没有 `content_origin`/`web_origin`，不能配新二进制重启（release 校验会失败，systemd `ExecStartPre` 失败直接停服）。详见 §6。
9. **前端回滚没有自动 `.prev`**：后端有 `xhan-helper.prev` 与 `conf/*.yaml.prev`；前端 `dist.old` 切换成功后会被删除，需要回滚靠部署前备份或旧 commit 重构建。前端 `dist.new` 切换失败时 deploy-remote 会尝试还原 `dist.old` 但不会回滚后端。
10. **历史日志已有旧 token 风险**：本次上线前的 helper nginx 默认格式可能已把旧 share token 记进日志；上线前先评估 `/var/log/nginx/` 历史日志，必要时轮转/截断并撤销重建受影响分享（§6）。
11. **API 契约版本未变**（仍为 1）：旧 App / 旧分享链接走旧兼容路径；新 App 下载/PDF 用 `?static=1`，旧 App 走 `?inline=1` 恒静态。
12. **dev 配置**：`server/conf/config.dev.yaml:36` 已提交 `allow_scripts: true`（仅本地验收用，不影响 base/prod）；上线收尾记录去留。

## 3. 前置条件与门禁（进生产前逐项确认）

- [ ] 仓库状态与提交：当前在分支 `feat/desktop-import-release-plan`，包含 `release-plan.md` 与本轮评审修复（`server/nginx-helper.conf.example`、`server/internal/middleware/logging.go` 及其测试）；工作区另有既有未提交的 `AGENTS.md`（与本功能无关，勿混入）。部署前把**需要的改动**经你同意提交并切回/合入 `main`，记录最终 `git rev-parse --short HEAD`。`server/nginx-helper.conf` 保持 gitignore，不入库。
- [ ] 功能验证基线 `5ce424ad`；若 HEAD 之后还有代码改动：重跑 `make ci`、`make ci-frontend`、`swift test`、`scripts/check-reader-html.sh`；若触及 `internal/util/htmlpolicy` / guard 脚本 / 前端 artifactFrame / Swift 沙箱渲染，按 `test-cases.md` L4 重跑 sandbox probe（macOS + Playwright web）与 B-11 桌面 Chrome。
- [ ] 已有 dev 证据：`.opencode/html/desktop-import-probes/20261221-1/`（本机 gitignore；含 B-11 桌面 Chrome gate、canary 日志、截图）与 `verification.md` 记录；证据不随部署上传。
- [ ] `server/.env` 已配 `DEPLOY_USER` / `DEPLOY_HOST` / `DEPLOY_PATH`，本机能 ssh 通；远端 `$DEPLOY_PATH/.env.prod` 存在且权限 600；确认 `xhan-helper.service` 由 systemd 托管（`systemctl is-active xhan-helper`），当前无别的部署在跑。
- [ ] 已做**部署前全量 DB 备份**并确认文件非空、`chmod 600`、另存到 `backups/` 避免被下次 dump 保留策略删掉（§4 Phase 0）。
- [ ] 已备份远端 `conf/`、`front-end/dist`、helper nginx 原文件（备份目录不在 nginx include 路径内、权限收紧）。
- [ ] 远端 `conf/config.yaml`、`conf/config.prod.yaml` 与仓库 diff 已对账；差异（远端独有值）有明确处理方案，不能默默被覆盖。
- [ ] DNS：`content.xhanx.cn` A/AAAA 指向服务器；已核对现有证书 SAN 并备份 renewal/archive/live（Phase 1 装完 content vhost 后再 `--expand`，扩后 SAN 含全部原域名 + `content.xhanx.cn`、`certbot renew --dry-run` 通过）。
- [ ] 本地 `server/nginx-helper.conf` 已确认含脱敏配置与 80 块 `access_log off`；本地已生成并检查 content nginx 配置（§4 Phase 0）。
- [ ] 已评估历史 `/var/log/nginx/` 是否含旧 share token 并决定轮转/失效策略。
- [ ] 维护窗口：用户在线，预计后端重启有短暂不可用；部署脚本失败会自动回滚，但 `.prev` 只保留一版。
- [ ] 已约定验收用的临时 v1 测试页面/分享，以及上线后清理责任人（不留测试数据）。

## 4. 分阶段执行

> 约定：
> - 本地命令在 `server/` 目录执行，先 `set -a; . ./.env; set +a`，设 `REMOTE="$DEPLOY_USER@$DEPLOY_HOST"`、`RP="$DEPLOY_PATH"`。
> - 标「服务器」的命令是 `ssh "$REMOTE"` 登录后的交互 shell；**登录后先 `export RP=<实际部署路径>`**（`$DEPLOY_PATH` 只存在于本地 `.env`/Makefile，远端交互 shell 默认没有）。
> - 远端 `sudo` 不保证 NOPASSWD（`install-systemd.sh` 只放行 `systemctl restart/status`）：需要 `sudo` 的命令在交互 shell 执行，或本地用 `ssh -t "$REMOTE" "..."`，不要塞进非交互 `ssh`。
> - 所有 `<...>` 替换为实际值，真实值不进 git。

### Phase 0 · 本地准备、备份与对账（不改线上行为）

1. 本地基线：
   ```bash
   cd server
   git -C .. status --short && git -C .. log --oneline -1
   grep -nE 'xhan_helper_redacted|xhan_helper_log_uri|api/share/|error_log .* crit' nginx-helper.conf
   awk '/HTTP 重定向到 HTTPS/,0' nginx-helper.conf | grep -n 'access_log off'
   ```
   若 `nginx-helper.conf` 缺失或旧版，先补齐（本轮已更新，需确认部署所用工作区文件是最新）。

2. 全量备份远端 DB（`dump-db.sh` 默认全量仅保留 3 份，下次会删旧备份）：
   ```bash
   ssh "$REMOTE" "cd '$RP' && bash scripts/dump-db.sh"
   ```
   记下输出文件路径，确认 `.sql.gz` 非空并 `chmod 600`；把部署前这一份另拷到 `$RP/backups/`（`chmod 600`），避免被保留策略清掉。注意 `dump-db.sh` 通过命令行传 DB 密码，只在维护窗口、可信主机执行。

3. 备份远端配置、前端与 helper nginx：
   ```bash
   ssh "$REMOTE" "cd '$RP' && mkdir -p backups && tar czf backups/pre-release-\$(date +%F-%H%M%S).tgz conf/config.yaml conf/config.prod.yaml front-end/dist && chmod 600 backups/pre-release-*.tgz"
   ```
   服务器上（`ssh "$REMOTE"` 后）：
   ```bash
   export RP=<部署路径>
   sudo mkdir -p /root/xhan-nginx-backup
   HELPER_NGINX=$(sudo readlink -f /etc/nginx/sites-enabled/helper.xhanx.cn)
   sudo cp -pL "$HELPER_NGINX" "/root/xhan-nginx-backup/helper.xhanx.cn.$(date +%F-%H%M%S).bak"
   echo "$HELPER_NGINX"   # 记下实际路径，回滚用
   ```

4. 配置对账（重要）：
   ```bash
   ssh "$REMOTE" "cat '$RP/conf/config.prod.yaml'" > /tmp/prod-config.remote.yaml
   ssh "$REMOTE" "cat '$RP/conf/config.yaml'" > /tmp/config.remote.yaml
   diff -u /tmp/prod-config.remote.yaml conf/config.prod.yaml || true
   diff -u /tmp/config.remote.yaml conf/config.yaml || true
   ```
   远端独有且仍需要的值先合回本地仓库再部署，或记录部署后需回填；不要带密钥进 git。**部署前不要只在远端改 `allow_scripts`**，会被覆盖。

5. DNS / 证书现状核对与备份（O-01 / O-08；**扩张放到 Phase 1 装好 content vhost 之后**，`certbot --nginx` 需要匹配的 server 块）：
   ```bash
   dig +short content.xhanx.cn
   ```
   服务器上（交互 shell）：
   ```bash
   sudo openssl x509 -in /etc/letsencrypt/live/xhanx.cn-0001/fullchain.pem -noout -ext subjectAltName
   # 记录当前实际 SAN 集合（设计文档记录为 4 个：xhanx.cn / helper.xhanx.cn / blog.xhanx.cn / buildings.xhanx.cn）
   # 若实际集合与此不同（多/少域名），先停下：Phase 1 --expand 的 -d 必须按这里输出的实际 SAN 逐字拼，否则会重写 SAN 丢掉其它域名
   sudo tar czf /root/xhan-nginx-backup/letsencrypt-xhanx-$(date +%F-%H%M%S).tgz \
     /etc/letsencrypt/renewal/xhanx.cn-0001.conf \
     /etc/letsencrypt/archive/xhanx.cn-0001 /etc/letsencrypt/live/xhanx.cn-0001
   sudo chmod 600 /root/xhan-nginx-backup/letsencrypt-xhanx-*.tgz
   ```
   注意证书备份含私钥，绝不入 git、不拷出服务器。

6. 生成并检查 content nginx 配置（本地临时文件，上传到服务器后再装）：
   ```bash
   sed -e 's/content\.example\.com/content.xhanx.cn/g' \
       -e 's#/etc/letsencrypt/live/example\.com/#/etc/letsencrypt/live/xhanx.cn-0001/#g' \
       nginx-content.conf > /tmp/nginx-content.xhanx.cn.conf
   grep -nE 'listen|server_name|ssl_certificate|access_log|error_log|add_header' /tmp/nginx-content.xhanx.cn.conf
   grep -n 'add_header X-Frame-Options' /tmp/nginx-content.xhanx.cn.conf   # 必须无输出
   ```
   确认 443 + 80 两段都 `access_log off`、`error_log … crit`、无 `X-Frame-Options`、只反代 `/a/<id>` 与 `/s`。

7. 历史日志评估（服务器上，交互 shell）：
   ```bash
   sudo ls -lh /var/log/nginx/
   sudo grep -rl 'api/share' /var/log/nginx/ 2>/dev/null || true
   sudo sh -c "zgrep -l 'api/share' /var/log/nginx/*.gz 2>/dev/null || true"   # 覆盖轮转 .gz，避免 glob 权限失败假绿
   ```
   若确认历史日志已含真实旧 share token：决定轮转/截断旧日志，并通知需撤销重建的旧分享（`DELETE /api/artifacts/:id/share` 后重新生成）。

### Phase 1 · 先装 nginx（content 新站 + helper 脱敏）

> 此时旧后端还没有 `/a`、`/s` 路由，content 域会返回 404（无害）；旧分享仍由 helper 正常服务。

1. 上传 content 配置与本轮更新后的 helper 配置（本地；此时尚未 `make deploy`，不要依赖 `$RP/nginx-helper.conf` 是旧归档）：
   ```bash
   scp /tmp/nginx-content.xhanx.cn.conf nginx-helper.conf "$REMOTE:$RP/"
   ```

2. 服务器上（交互 shell，`export RP=<部署路径>`）安装 helper 更新 + content 新站：
   ```bash
   HELPER_NGINX=$(sudo readlink -f /etc/nginx/sites-enabled/helper.xhanx.cn)
   sudo cp -p "$RP/nginx-helper.conf" "$HELPER_NGINX"   # Phase 1 第 1 步刚上传的新版
   # 确认 sites-enabled 下没有遗留 .bak（防止被 include 成第二份 site）
   sudo ls -la /etc/nginx/sites-enabled/
   sudo cp "$RP/nginx-content.xhanx.cn.conf" /etc/nginx/sites-available/content.xhanx.cn
   sudo ln -sf /etc/nginx/sites-available/content.xhanx.cn /etc/nginx/sites-enabled/content.xhanx.cn
   sudo nginx -t
   # 通过后再执行：
   sudo systemctl reload nginx
   sudo nginx -T | grep -c 'server_name helper.xhanx.cn;'   # 期望 2（443 + 80 各一行；多出说明有重复 site）
   sudo nginx -T | grep -c 'server_name content.xhanx.cn;'  # 期望 2（443 + 80）
   ```
   `nginx -t` 失败不要 reload：删除 content 启用链接、用 `/root/xhan-nginx-backup/` 备份还原 helper，复查 `nginx -t`。

3. 证书扩张（服务器上，交互 shell；此时 content vhost 已安装，`--nginx` 才能找到匹配的 server 块）：
   ```bash
   # 按 Phase 0 输出的当前实际 SAN 逐字拼 -d；若实际集合不是这 4 个，先停下核对，别漏域名
   sudo certbot certonly --nginx --cert-name xhanx.cn-0001 --expand \
     -d xhanx.cn -d helper.xhanx.cn -d blog.xhanx.cn -d buildings.xhanx.cn -d content.xhanx.cn
   sudo openssl x509 -in /etc/letsencrypt/live/xhanx.cn-0001/fullchain.pem -noout -ext subjectAltName
   # 必须含全部原有 SAN + content.xhanx.cn；原 lineage 路径 /etc/letsencrypt/live/xhanx.cn-0001/ 不变
   sudo systemctl reload nginx
   sudo certbot renew --dry-run
   ```
   `--expand` 行为需真跑确认（设计已列为风险）：若 certbot 仍报找不到匹配 server 块，检查 content 配置 80/443 的 `server_name content.xhanx.cn;` 与 `nginx -T`（不要跳过；可先加 `.well-known/acme-challenge` 的 80 块或改 `--webroot`）。失败或 SAN 缺项时不要进入 Phase 2：用 Phase 0 的备份恢复 renewal/archive/live（root-only）后 `nginx -t && reload`，必要时移除 content 启用链接。

4. Phase 1 验收（新后端部署前；不用假 token 打 API，避免旧 Go 日志未脱敏）：
   - 本地：`curl -sSI http://content.xhanx.cn/s?t=faketoken` → **301** 到 https；`curl -sS -D - -o /dev/null https://content.xhanx.cn/` → **404**；`https://content.xhanx.cn/api/health` → **404**；`POST https://content.xhanx.cn/s` → **405**。
   - 服务器（交互 shell）：检查 301 未落访问日志：`sudo grep -R faketoken /var/log/nginx/ 2>/dev/null` 应无输出（content 两段 access_log off；helper 80 块本轮已关）。
   - 本地：helper 域无回归：`curl -fsS https://helper.xhanx.cn/api/health` 200；Web 静态、`/images/`、旧分享页正常。
   - 服务器（交互 shell）：确认 helper access log 新格式已生效（看新请求行是否为 `GET /api/health HTTP/1.1` 带脱敏 `$uri`；具体路径按配置）。

### Phase 2 · 部署兼容底座（`allow_scripts` 保持 false）

1. 部署（前端构建 + Linux 交叉编译 + 上传 + 激活；后端先替换，健康后切前端）：
   ```bash
   cd server && make deploy
   ```
   关注输出：`已备份当前版本 → xhan-helper.prev`、`部署成功 sha=<HEAD>`、`✅ 部署完成！`；失败时脚本会打印远端 `logs/deploy.log` 末尾并自动尝试回滚。若后端成功但「前端切换失败」，后端已新、脚本不会自动回滚后端（见 §6）。

2. 健康与部署日志：
   ```bash
   curl -fsS https://helper.xhanx.cn/api/health
   ssh "$REMOTE" "cd '$RP' && tail -30 logs/deploy.log && systemctl is-active xhan-helper"
   ```
   健康先可能是 `starting`（后台向量预热），最终应为 `ready`。

3. DB 只读核对（服务器上，先 `export RP=<部署路径>`）：
   ```bash
   cd "$RP" && set -a && . ./.env.prod && set +a
   mysql -h 127.0.0.1 -u xhan_helper_user -p"$XHAN_HELPER_DB_PASSWORD" xhan_helper_cloud \
     -e "SHOW COLUMNS FROM artifacts LIKE 'policy_version'; SELECT policy_version, COUNT(*) AS n FROM artifacts GROUP BY policy_version;"
   ```
   期望：列存在、`default 0`；存量行全部 `policy_version=0`（新导入/新页面为 1）。只做只读查询。

4. 配置门禁（O-05，服务器上，交互 shell）：
   ```bash
   cd "$RP" && set -a && . ./.env.prod && set +a && APP_ENV=prod ./xhan-helper -check-config
   ```
   确认 base/prod `artifact.allow_scripts` 为 false（base config + 无 prod override / grep 核对）。release 缺 origin / 同 host / 非 https / 带路径由 `server/internal/config` 单测覆盖（`artifact_policy_test.go`），上线前已随 `make ci` 通过。

5. 准备一个临时 v1 测试页并做全链路验收（结束时清理）：
   - 方式 A：用现有 `html` 工具/聊天生成一个含内联脚本的 v1 测试页；方式 B：用新 macOS 客户端导入小文件（§ Phase 2 第 6 步）。**不要直接导入原始 fixtures**（含 `__CANARY_*__` / `__RUN_NONCE__` 占位符）；如需 fixture 请先 `prepare_fixtures.py` / `import_fixtures.py` 物化替换，或自备无占位符小文件。
   - 通过 `POST /api/artifacts/:id/share` 取 `<shareToken>`；通过 `GET /api/artifacts/:id/render-url` 取 `<renderURL>`（60s 有效）。

6. 兼容与运维验收（此阶段 `allow_scripts=false`，新 v1 也应为静态）：
   - **老产物 v0**：Web 打开正常、静态无脚本、分享 wrapper 正常（iframe 指向 `content.xhanx.cn/s?t=...`）；老客户端/旧分享路径 `/api/share/artifacts/<token>` 正常；`GET /api/artifacts/:id` 老页 `policy_version=0`、`effective_js=false`。
   - **新 v1 + O-02/O-03/O-06 头检查**：
     ```bash
     curl -sS -D - -o /dev/null "https://content.xhanx.cn/s?t=<shareToken>"
     curl -sS -D - -o /dev/null "<renderURL 的 https://content.xhanx.cn/a/...>"
     curl -sS -D - -o /dev/null "https://helper.xhanx.cn/api/share/artifacts/<shareToken>"
     ```
     内容端点（v1 但开关关）：`Content-Security-Policy: sandbox; … script-src 'none';`、`frame-ancestors https://helper.xhanx.cn`、`Permissions-Policy` 全禁、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Cache-Control: no-store`；无 `Set-Cookie`、无 `X-Frame-Options`。
     helper wrapper：`Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; frame-src https://content.xhanx.cn; base-uri 'none'; form-action 'none'`、nosniff/no-referrer/no-store；`X-Frame-Options: SAMEORIGIN` 仅来自 helper 站点级头（wrapper 顶层打开，不冲突）。
     内容域路径隔离与 `/a/x?t=bad`、`/s?t=bad` 均 404；`POST /s` 405。
   - **O-04 日志脱敏**（新后端已上线后执行；用唯一假 token `faketoken-$(date +%s)`，先确认能读到 journal）：
     ```bash
     # 本地：https + http 都打一遍
     curl -s "https://content.xhanx.cn/s?t=faketoken-<ts>" >/dev/null
     curl -s "https://content.xhanx.cn/a/00000000-0000-0000-0000-000000000000?t=faketoken-<ts>" >/dev/null
     curl -s "https://helper.xhanx.cn/api/share/artifacts/faketoken-<ts>" >/dev/null
     curl -s "https://helper.xhanx.cn/api/share/extra/faketoken-<ts>" >/dev/null   # 本轮新增未知多段兜底，线上正则可实测
     curl -sI "http://helper.xhanx.cn/api/share/artifacts/faketoken-<ts>" >/dev/null
     curl -sI "http://content.xhanx.cn/s?t=faketoken-<ts>" >/dev/null
     # 服务器：
     sudo journalctl -u xhan-helper -n 1 --no-pager >/dev/null   # 先确认 journal 可读，避免假绿
     sudo grep -R "faketoken-<ts>" /var/log/nginx/ "$RP/logs/" 2>/dev/null
     sudo journalctl -u xhan-helper --since "10 min ago" --no-pager | grep "faketoken-<ts>"
     ```
     **全部搜不到**才通过；同时确认 helper access log 中 `/api/share/artifacts/<redacted>` 已打码、content 无访问日志。
   - **新 macOS 客户端冒烟（D1 前置）**：
     1. 在 Xcode 重新构建安装新客户端；确认 App 启动、老灵阅页静态无脚本、Web 分享/直链静态。
     2. 导入一个临时 Markdown + 一个含内联脚本的 HTML（自备小文件；勿直接导入未物化 fixture）：成功、标签 `导入`、warnings 符合预期；再导入 `fixtures/invalid/` 中一个文件应 400 且中文报错；此时新导入 HTML 因 `allow_scripts=false` 应静态无交互。
     3. 新导入 v1 页创建分享、桌面 Chrome 打开：wrapper 标题转义、iframe 指向 content 域、无脚本执行；撤销/过期 404；下载 `.html` 与 PDF 静态无脚本；老产物 `?inline=1` 静态。
     4. 可选但建议：用本地 canary + `fixtures/09-network-vectors.html`（经 `import_fixtures.py` 物化）验证 App 打开无网络请求（dev WK 12/12 已有证据；线上不做则作为已知残余记录）。

### Phase 3 · 开启 `artifact.allow_scripts`（决策门 D1 通过后）

1. 决策门 D1 由你确认（§7）：是否按“只验桌面 Chrome、iOS/Safari/Android 跳过”的范围开启生产 JS。确认后，先备份当前配置（服务器上）：
   ```bash
   cd "$RP" && cp -p conf/config.prod.yaml conf/config.prod.yaml.pre-allow-scripts.bak && chmod 600 conf/config.prod.yaml.pre-allow-scripts.bak
   ```
   编辑 `$RP/conf/config.prod.yaml` 增加：
   ```yaml
   artifact:
     allow_scripts: true
   ```
   注意：不要只改本地仓库后再部署（会覆盖其它配置）；若想让下次 `make deploy` 保留，按 §5 把开关决策合回仓库版本并提交。

2. 预检 + 重启（服务器上）：
   ```bash
   cd "$RP" && set -a && . ./.env.prod && set +a
   APP_ENV=prod ./xhan-helper -check-config
   sudo -n systemctl restart xhan-helper   # 或本地 make restart
   curl -fsS http://127.0.0.1:8088/api/health
   ```
   观察日志无启动报错、健康回到 `ready`；记录重启前后时间。

3. 开启后验收（O-07 前半，桌面 Chrome + macOS App）：
   - API：新 v1 测试页 `GET /api/artifacts/:id` / `render-url` 返回 `effective_js=true`、`policy_version=1`；老 v0 页仍 `effective_js=false`。记录 **v1 与老 v0** 的 ETag（`GET /api/artifacts/:id/html` 响应头/详情）：v1 应变化，老 v0 应不变。
   - 内容端点响应头：v1 `Content-Security-Policy: sandbox allow-scripts; … script-src 'unsafe-inline'; …`；老 v0 仍 `sandbox; … script-src 'none'`。
   - 桌面 Chrome：新导入交互 HTML 按钮/脚本正常；分享页正常；下载 `.html`/PDF 静态；老 v0 静态；D13 残余只记录不判失败。
   - macOS App：新 v1 交互页正常执行脚本；下载 `.html`/PDF 静态；老 v0 静态；若 App 交互异常立即按 §6 关开关（`allow_scripts: false` 重启）并排查。
   - 老 App/旧客户端：老 App 静态打开正常（v0 静态；v1 以服务端 `effective_js` 为准；旧 App 下载 `?inline=1` 静态）。

4. Kill switch 演练（O-07 后半；D2 决定是否做；建议做完整一轮，涉及 2 次额外重启）：
   - 记下当前 v1 与老 v0 ETag；把远端 `allow_scripts` 改回 `false` → `-check-config` → 重启 → 验证：API v1 `effective_js=false`、v1 ETag 变化；老 v0 ETag 不变；内容 CSP `script-src 'none'`；App/Web/分享重开或离线缓存页回到静态；下载/PDF 静态；新 v1 无交互。
   - 改回 `true` → `-check-config` → 重启 → 确认恢复交互；最终状态与 D1 一致（或按你决定保持 `false`）。
   - 把开关状态、ETag 前后值、重启时间记入 `verification.md`。

5. 清理测试数据：删除临时测试文档/灵阅/分享（`DELETE /api/artifacts/:id/share` + 删除页面/文档），不要留测试导入记录；确认没有临时 `/tmp` 文件留在服务器。

## 5. 上线后观察与收尾

- 观察窗口建议不少于 30 分钟：`/api/health` 持续 200/ready；`sudo journalctl -u xhan-helper -p err` / `logs/deploy.log` / nginx `helper-error.log`、`content-error.log` 无异常；抽查聊天、老灵阅、分享、导入各一次。
- **开关决策落回**：若 Phase 3 在远端改了 `artifact.allow_scripts: true`（D1=A），决定并执行其一：① 把 `server/conf/config.prod.yaml` 的 `artifact.allow_scripts: true` 提交到仓库（需你同意，下次 `make deploy` 才不会被覆盖回 false）；② 明确接受只在远端当前进程生效并在 `verification.md` 记录「下次部署前需重新评估」。dev 的 `allow_scripts: true` 去留也在此记录（建议仅保留在 dev 验收环境，base/prod 默认 false）。
- 更新文档（`docs/design/desktop-import/verification.md` 记录上线日期、部署 SHA、D1 结论、O-01..O-08 结果与证据位置、残余；`design.md` / `test-cases.md` 尾部追加「后续变更」：探针现状（macOS WK 12/12、B-11 桌面 Chrome 8/8、iOS/Safari/Android 跳过）、D1 若推翻旧 iOS 门禁则记录新决定与残余、`design.md:289-290` 旧「未验」表述同步修正；相关 `html-artifact/design.md` 如行为有变同步）。
- 按仓库 release 收口规则跑 `python3 scripts/check-agents-md.py`；需要时补 AGENTS.md 内容域/配置行为描述后单独提交（提交前经你同意；不要混入无关 AGENTS.md 改动）。
- 备份保留：上线稳定前不要删除远端 `xhan-helper.prev`、`conf/*.yaml.prev`、`backups/`、`/root/xhan-nginx-backup/`；旧日志按决定轮转/保留。
- 确认最终工作树只包含应提交的改动并提交上线记录（提交前经你同意）。

## 6. 回滚方案

| 场景 | 回滚动作 | 验证 |
|---|---|---|
| 部署脚本健康检查失败 | 自动回滚已执行（恢复 `xhan-helper.prev` + `conf/*.yaml.prev`，重启并再验健康） | 看 `$RP/logs/deploy.log` 与 `/api/health`；仍失败按人工步骤 |
| 新二进制/后端异常（含新前端不兼容旧后端） | **成套回滚**（服务器上 `cd "$RP"`）：`TGZ=$(ls -t backups/pre-release-*.tgz | head -1)`；恢复 `xhan-helper.prev`（原子 `cp` 到临时文件再 `mv`，不要覆盖运行中可执行文件，Linux 会 `ETXTBSY`） + 恢复 `conf/*.yaml.prev` + `rm -rf front-end/dist && tar xzf "$TGZ" front-end/dist`，`APP_ENV=prod ./xhan-helper -check-config` 通过后 `sudo -n systemctl restart xhan-helper` | `/api/health` 200/ready；`systemctl is-active`；旧前端加载、老分享与 Web 灵阅正常 |
| Phase 3 配置写错 / 开关引起问题 | 最快止血：把 `artifact.allow_scripts: false` 写回 `conf/config.prod.yaml`（或恢复 `conf/config.prod.yaml.pre-allow-scripts.bak`）→ `-check-config` → 重启；**不要把部署前的 `conf/*.yaml.prev` 配新二进制重启**（旧配置没有 `content_origin`/`web_origin`，release 校验失败会让 `ExecStartPre` 拦下并停服）；`.prev` 只在同时回滚旧二进制时使用 | API `effective_js=false`、内容 CSP `script-src 'none'`、老页面正常、新 v1 静态 |
| 新前端异常 / `dist.new` 切换失败 | 部署脚本失败已尝试还原 `dist.old`；若仍缺，`TGZ=$(ls -t backups/pre-release-*.tgz | head -1)`，`rm -rf front-end/dist && tar xzf "$TGZ" front-end/dist`（或从上一 commit 重构建）；后端保持新版本时旧前端仍可兼容（新 API 为增量），或按上一行整套回滚后端 | 首页/静态资源加载；登录、灵阅、分享页正常 |
| content nginx 异常（或证书 NO） | 先 `sudo nginx -t` 定位；紧急回滚：`sudo rm /etc/nginx/sites-enabled/content.xhanx.cn`，如 helper 也改过则用 `/root/xhan-nginx-backup/helper.xhanx.cn.*.bak` 还原实际路径（确保 `sites-enabled` 无 `.bak`）→ `sudo nginx -t && sudo systemctl reload nginx`；证书问题用 `/root/xhan-nginx-backup/letsencrypt-xhanx-*.tgz` 恢复原 renewal/archive/live（root-only）后 reload | helper `/api/health`、Web、`/images/` 正常；content 域停用；如后端已上新且 content 回滚，需同步回滚新后端/前端，避免新分享 404 |
| helper nginx 异常 | 用 `/root/xhan-nginx-backup/helper.xhanx.cn.*.bak` 还原 `readlink -f` 的实际路径 → 删除任何误放 `sites-enabled` 的备份文件 → `sudo nginx -t && sudo systemctl reload nginx` | helper `/api/health`、Web、`/images/`、旧分享正常；`nginx -T` 中 helper server_name 行数正常（2 行/份）且无 conflicting |
| 证书扩张失败 / SAN 缺项 | 未安装 content nginx 则不动；已装则移除 content 启用链接，必要时恢复证书备份（旧 4 SAN）后 `nginx -t && reload`；确认原 lineage 路径不变 | 原 helper/blog/buildings HTTPS 正常；`openssl x509 ... subjectAltName` 核对 |
| 日志出现 token 泄漏 / 历史日志含旧 token | 立即确认 content `access_log off`、helper 443 用脱敏格式 + 80 块 `access_log off`、`error_log crit`、Go 已脱敏；**撤销并重建受影响分享**（`DELETE /api/artifacts/:id/share` 后重新创建新 token，旧链接立刻 404）；按保留策略清理/截断受影响日志并限制权限；回滚到旧 helper nginx 会重新引入泄漏，只能作为最后手段并先关日志 | 用唯一 `faketoken-<ts>` 在 https/http 各路径再测，grep 所有 nginx/Go 日志无命中；旧分享 404；日志权限收紧 |
| DB/数据 | `policy_version` 为增量列，老二进制忽略，不删列、不做 schema 回滚；数据恢复用部署前全量备份（需人工确认，会影响新写入） | 老版本启动、老数据可读；`artifacts` 行数与列正常 |
| 客户端新版本问题 | 用户可继续用旧 App 打开页面（v0/静态；v1 在服务端 `effective_js` 控制下）；必要时关闭 `allow_scripts` 让所有端回到静态 | 老 App 打开老/新页面正常；桌面 Chrome 静态 |

回滚完成后记录时间线、触发原因、git SHA 与影响面到 bug/verification 文档；未确认根因前不重新上线。

## 7. 待你拍板的决定

- **D1 · 是否在本次上线后开启生产 `artifact.allow_scripts`**
  - A. 按你此前范围（只验桌面 Chrome，iOS/Safari/Android 不验）：完成 Phase 1–2 与 macOS 客户端冒烟后，Phase 3 开启；**明确知道开启后 iOS 客户端 v1 也会执行内联脚本**，且 iOS/Safari/Android 无真机证据；按仓库规则在设计/测试/验证文档追加「后续变更」记录该决定与已知残余。
  - B. 暂不开启：先保持 `allow_scripts=false`（全端静态、功能不会执行脚本），等 iOS DEBUG 探针真机 + 真实 Safari/Android 矩阵补齐后再单独开启。
  - 默认：本文档不替你选；Phase 1–2 不需要 D1 结论，**Phase 3 前必须拍板**。
- **D2 · 是否在本次窗口做完整 kill switch 关闭→开启演练**（两次额外重启；不做则只验证开启后状态，离线/开关回退依赖已有单测与 dev 记录，O-07 记部分验证）。
- **D3 · D1=A 时是否把 `artifact.allow_scripts: true` 合回仓库 `config.prod.yaml`**（避免下次 `make deploy` 静默覆盖回 false；需你同意提交）。

## 8. 风险与缓解

| 风险 | 影响 | 缓解 |
|---|---|---|
| iOS/Safari/Android 未验就开启 JS（与旧文档门禁冲突） | 这些端可能绕出目标沙箱能力（仍受 CSP/sandbox/导航守卫约束，但无真机证据）；iOS 会真的执行 JS | 见 D1；默认可保持 `allow_scripts=false`；随时改回 false + 重启止血；选 A 时按规则更新文档记录残余 |
| `make deploy` 覆盖远端独有配置 / 远端开关 | 线上配置丢失（比如 `allow_scripts` 或 allowlist），下次部署静默回 false | Phase 0 diff + 备份；部署前不在远端单改；§5 把 D1 决定合回仓库并核对 |
| 证书 SAN 漏域名 / certbot --expand 失败 | helper/blog/buildings 丢 HTTPS 或 content 不可用 | 先装 content vhost 再 `--nginx` 扩张；扩前备份 renewal/archive/live（root-only）并按当前实际 SAN 逐字拼 `-d`；扩后核对 SAN + `renew --dry-run`；失败即恢复备份/不进入 Phase 2 |
| DNS/证书/nginx 配置错 | content 域 404/证书不匹配，新分享不可用 | 先查 DNS/SAN；`nginx -t` 通过才 reload；备份放 include 之外；失败即移除 content 启用链接并还原 helper |
| token 进日志/错误日志（含 80 跳转、未知多段路径） | 分享 token / 内容 token 泄漏；旧分享仍有效 | content access_log off；helper 443 脱敏 + 80 块 access_log off；Go 对 `/a` `/s` 不记 query、`/api/share/*` 打码并补多段兜底；唯一假 token 正向 grep；发现泄漏撤销重建分享 + 清理日志 |
| 历史日志已有旧 share token | 旧 token 持续泄漏 | 上线前评估历史日志，按决定轮转/截断并撤销重建受影响分享；回滚旧 nginx 会恢复泄漏 |
| DB AutoMigrate 加列 | 启动失败/表锁风险（小表增量列，老数据不受改） | 部署前全量 dump（600 + 另存 backups/）+ schema 快照；失败自动回滚；上线后只读核对行数据 |
| macOS 客户端导入 UI / WK 交互 / PDF 未真机跑 | 新 App 可能异常 | Phase 2 重新构建做静态/导入/下载/PDF 冒烟；Phase 3 再验交互 + 下载/PDF；异常立即关开关并用旧 App |
| 前端无法自动回滚 / 切换失败 | Web 打不开或新前端配旧后端 404 | 部署前 tar 备份 `front-end/dist`；失败按 §6 恢复；整套回滚不拆开 |
| 回滚配置与二进制错配 | `conf/*.yaml.prev` 无 origin 让新二进制 `ExecStartPre` 失败停服 | §6 明确配对回滚；每次重启前 `-check-config` |
| 知情残余 D13 | Web/分享 iframe 自导航/自身内容外发/钓鱼 | 设计已接受并记录；下载/PDF 静态；kill switch 可关；不宣称 Web 零外发 |

## 9. 上线完成标准（Definition of Done）

1. Phase 1–3 每一步验收通过，或回滚到可接受状态；最终 `artifact.allow_scripts` 状态与 D1 一致且已决定是否落回仓库。
2. 线上健康 `/api/health` 200、`ready`；老灵阅 v0、老分享、老客户端下载静态均正常；新 v1 页面按开关状态静态/可交互；新 macOS 客户端导入/导出/交互冒烟完成。
3. L5 运维检查全部有线上记录：
   - O-01 证书 SAN 含 `content.xhanx.cn`（且原 SAN 未丢）、原 lineage 路径不变、80→443、`nginx -t` 通过；
   - O-02 内容端点响应头精确；O-03 内容域路径隔离（`/`、`/api/`、bad token 404，POST 405）；O-06 helper wrapper CSP/安全头符合；
   - O-04 唯一假 token 在 https/http、内容/帮助/Go/nginx access+error 日志中均搜不到；
   - O-05 prod `-check-config` 通过、默认 `allow_scripts=false` 核对（fail-fast 单测绿）；
   - O-07 kill switch 演练（按 D2）含 v1/v0 ETag、CSP、App/Web/分享静态/离线缓存、下载/PDF 静态；
   - O-08 `certbot renew --dry-run` 与证书备份/回滚路径已记录。
4. 临时测试文档/灵阅/分享/导入记录已清理；备份保留、权限 600；无遗留临时文件/进程。
5. `verification.md` 回填上线记录；`design.md`/`test-cases.md` 尾部「后续变更」同步（含 D1 若推翻旧门禁、旧探针状态更新）；release 收口 `check-agents-md.py` 通过；应提交改动经你同意后提交。

## 10. 后续变更

- 2026-12-25：Go `RequestLogger` 增补 `/s/<token>`、`/s/messages/<token>` 路径打码并清空 query，`/api/admin/users` 请求体脱敏；`server/nginx-helper.conf.example` 补 `/s/...` 规则（线上 `nginx-helper.conf` 需手工同步安装并 reload）；服务端日志迁 `uber-go/zap`（详见 `docs/design/server-logging/design.md`）。
