# 035 · 云端 ECS「TCP NON_ESTABLISHED」告警（nginx 无上游 keepalive）

## 问题表现

- 阿里云 **ECS 云监控（主机监控）** 反复报 `TCP 连接数 · NON_ESTABLISHED`。
- macOS 客户端**大量调用工具**时触发，其中**调用客户端工具（浏览器 / fs / shell 连做很多动作）时最明显**。
- 不像是被攻击：同一时间服务本身没有异常、请求都正常返回。

## 根因

**NON_ESTABLISHED = `ESTABLISHED` 以外所有 TCP 状态之和**（TIME_WAIT / CLOSE_WAIT /
FIN_WAIT / SYN_SENT …）。云监控靠 ECS 上的 netstat 采集，**loopback 连接也计入统计** —— 这一条是
后面所有误判的根源。

1. **真凶：nginx 没有上游连接池**。线上 `/etc/nginx/sites-enabled/helper.xhanx.cn` 是
   `proxy_pass http://127.0.0.1:8088;` 直连、**没有 `upstream { keepalive }` 块**。
   nginx 默认对**每个**被代理的请求新建一条到后端的 TCP 连接，响应完立刻关闭
   → `127.0.0.1` ↔ `127.0.0.1:8088` 这对地址持续产 TIME_WAIT（存活 60 秒），
   在 60 秒窗口里叠加。
2. **为什么"客户端工具"最明显**：客户端工具是唯一需要额外向上回传的路径
   （`POST /api/chat/tool-result`，`server/internal/controller/chat.go`），
   服务端工具没有这条上行链路。浏览器自动化一秒钟连做几十个动作 = 几十条 POST
   = 几十条新建/关闭的 loopback 连接。
3. 与 SSE **无关**（排查时先怀疑过，已排除，见下）。

## 排查时排除的项（记下来，下次别重查）

- **SSE 长连接不是元凶**：一个会话只有一条 `/api/chat` 长连，整轮跑完才关，全程 ESTABLISHED，
  不贡献 NON_ESTABLISHED。
- **不是"SSE 静默被代理掐断"**：客户端工具等待期有 15 秒心跳
  （`server/internal/agent/client_tools.go:62` `clientToolHeartbeatInterval`），
  长工具执行不会静默；SSEClient 侧 `timeoutIntervalForRequest = 300`，nginx 侧
  `proxy_read_timeout 600s`，都留了余量。
- **CLOSE_WAIT 残留是次要因素**：`chat.go` 在客户端断开后（`clientGone`）**不结束 handler**，
  继续把整轮事件消费完以保证消息完整入库，这段 socket 停在 CLOSE_WAIT 直到本轮结束；
  客户端工具预算最长 240s，所以残留能挂几分钟。但本次现象是"连做动作时触发"，
  不是"点过停止之后触发"，故**本次不动**（改动会牵连 SSE 收尾逻辑，风险不对等）。

## 最终方案

（2026-10-12）

线上 nginx（`/etc/nginx/sites-enabled/helper.xhanx.cn`）三处改动：

1. 文件顶层（`server {}` 之外，因为本文件被 `http {}` 包含）新增：

   ```nginx
   upstream xhan_helper_backend {
       server 127.0.0.1:8088;
       keepalive 32;
       keepalive_timeout 60s;
   }
   ```

   `keepalive 32` 是**每个 worker 各自的空闲连接缓存上限**（不是连接数上限，并发高时照样按需多开）；
   `keepalive_timeout 60s` 让空闲连接定期退休，避开"后端重启后 nginx 拿死连接发请求 → 偶发 502"。

2. `location /api/`：`proxy_pass` 改指 `http://xhan_helper_backend`，并新增
   `proxy_set_header Connection "";`。**这一行是上游 keepalive 的硬性前提，漏了整件事白改**
   （nginx 只要还向上游发 `Connection: close`，就不会复用连接）。

3. `location /images/`：同样改指 `http://xhan_helper_backend`（顺手，图片读取也不必每次新建连接）。

改后 `sudo nginx -t && sudo systemctl reload nginx`（`reload` 不断连接；SSE 那条长连会被切一次，重发消息即可）。

## 当次踩到的连带坑：`conflicting server name ... ignored`

reload 后 `nginx -t` 报：

```
[warn] conflicting server name "helper.xhanx.cn" on 0.0.0.0:80, ignored
[warn] conflicting server name "helper.xhanx.cn" on 0.0.0.0:443, ignored
```

**这是警告不是错误，但很危险**：`/etc/nginx/sites-enabled/` 里存在**第二份**同名 server 块
（典型来源是编辑 conf 时留下的 `.bak` / `.save` 备份文件，被 `include /etc/nginx/sites-enabled/*`
的 `*` 一并加载）。nginx 静默丢弃**后**加载的那份，**生效的是先加载的那份** ——
于是可能出现"新配置已上传但线上跑的是旧配置"的假象，让人误判成"改了没用"。

定位（`nginx -T` 会把实际生效的完整配置打出来，每段标注来源文件）：

```bash
sudo nginx -T 2>&1 | grep -E "^# configuration file|server_name helper"
ls -la /etc/nginx/sites-enabled/ /etc/nginx/conf.d/
```

确认多余的那份后移出 `sites-enabled`（移到别处而不是删）：

```bash
sudo mv /etc/nginx/sites-enabled/<多余文件> /root/
sudo nginx -t && sudo systemctl reload nginx
```

`conflicting server name` 警告消失 = 干净。

## 验证

一边跑、一边让 Mac 打一轮客户端工具密集的任务：

```bash
watch -n1 'ss -tan state time-wait | grep -c "127.0.0.1:8088"'
```

改前会冲到几十上百并随动作数增长；改后应稳定在个位数（只剩刚关闭、未满 60 秒的尾巴）。
辅助量级：`cat /proc/net/sockstat`（`TCP: ... tw N` 就是 TIME_WAIT 总数）。

> 本次**未回填实测值**（改后没跑监控确认）：判定依据是配置层面的根因已消除
> （每请求新建连接 → 复用连接池），而非观测到曲线下降。

分对端定位（下次如果有类似告警，先跑这个再决定改哪里）：

```bash
ss -tan | awk 'NR>1{print $1}' | sort | uniq -c | sort -rn
ss -tan state time-wait | awk '{print $4}' | sed 's/:[0-9]*$//' | sort | uniq -c | sort -rn | head
```

- 大头是 `127.0.0.1`（8088 那侧）→ nginx 上游连接池（本次就是这个）。
- 大头是 `127.0.0.1:3306` → MySQL 连接池（见下"仍未处理"）。
- 大头是公网 IP（DeepSeek / Ark 的地址）→ LLM 出站连接。
- 状态里 CLOSE_WAIT 占比显著 → SSE 断连残留（见上"排查时排除的项"）。

## 防复发

- 改 nginx 行为时**同一 PR 更新 `server/nginx-helper.conf`**，并记得手动装到线上（同 `docs/bugs/031`）。
- `sites-enabled/` 里**不要留 `.bak` / `.save` / `.old`**：`include .../sites-enabled/*` 会把它们一起加载。
- 看到云监控 NON_ESTABLISHED 告警，**先按"对端 + 状态"分类再动手**，不要当攻击查——
  loopback 上的 TIME_WAIT 也会计入这个指标。

## 仍未处理（留观，本次刻意不动）

- `server/internal/service/db.go:24` `gorm.Open` 后**未设置连接池**，默认 `MaxIdleConns=2` /
  `ConnMaxLifetime=0`：并发超过 2 时连接"用完即关"，`127.0.0.1:3306` 也会产 loopback TIME_WAIT。
- LLM 客户端用默认 Transport（`&http.Client{Timeout: ...}`，无自定义 Transport）
  → `MaxIdleConnsPerHost=2`，主循环 + subagent + 后台 worker 同时打同一个 host 时超出的连接会被关掉重建。

两者都与"**只**在客户端工具密集时明显"对不上（服务端工具的 DB / LLM 调用量相当），
故本次不动；若分对端统计显示它们占比显著，再补（MySQL 侧 3 行 `SetMaxIdleConns` / `SetConnMaxLifetime` 即可）。

## 后续变更（2026-11-30）：第二次触发，这次是外部扫描

### 问题表现

11/29 22:00–23:40 反复报 `NON_ESTABLISHED`，三档全响。与 2026-10-12 那次不同：
这次不是 loopback，是**公网入站的 TIME_WAIT**。

### 根因（两条叠加）

1. **默认 vhost 对任何 Host/SNI 都回 200**：`sites-enabled/default` 的 80 默认块
   `try_files` 回落到 nginx 欢迎页（612B）；443 没有 catch-all，`xhanx.cn` 那个块被当成默认站，
   于是**任意 SNI** 也回 200。扫描器一探一个「活站点」，越扫越起劲。
2. **有人在按天扫**：`149.129.193.153`（阿里云新加坡段）11/29 23:26–23:37 打了 2433 次，
   11/30 00:xx 再打 2453 次；轮换假 UA（Googlebot / python-requests / 多种浏览器），
   探 `/.env`、`/.ssh/id_rsa.*`、`/wp-admin/install.php`、PHP 后门文件。全部 404/403，无落地文件。

量级参考：主站 11/29 共 5855 请求（平时 1.6k–4k），11/16 更狠（9506 请求、单秒 241）；
11/29 当天独立 IP 430 个。这是常态背景噪音，不是针对个人的攻击。

### 方案（用户拍板）

1. **nginx catch-all 444**：80 默认块插 `return 444;`；新增
   `/etc/nginx/conf.d/00-default-444.conf`（`listen 443 ssl default_server` + 现有证书 + `return 444`）。
   未知 Host/SNI 直接断连，不返回任何指纹。
2. **内核限速**（治连接数的那层，nginx 层做不到）：
   ```bash
   iptables -I INPUT 1 -p tcp --syn -m multiport --dports 80,443 \
     -m connlimit --connlimit-above 30 --connlimit-mask 32 -j DROP
   iptables -I INPUT 1 -p tcp --syn -m multiport --dports 80,443 \
     -m hashlimit --hashlimit-name www --hashlimit-mode srcip \
     --hashlimit-above 20/sec --hashlimit-burst 40 -j DROP
   netfilter-persistent save   # apt install iptables-persistent
   ```
   只丢 SYN，不影响已建连接；`444` 本身仍会产 TIME_WAIT，所以 nginx 那层只降噪，内核这层才压曲线。
3. **下线不用的站点**：`blog.xhanx.cn`（Hugo，内容停在 2025-05-01）与
   `buildings.xhanx.cn`（8082 静态 + 8080 `sales-backend`）。做法：把
   `sites-enabled/xhanblog.conf` 软链移出（`sites-available` 原文件保留，`ln -s` 即可恢复）；
   `sales-backend` 是 8/27 手工 `./sales-backend` 起的，无 systemd / @reboot cron，`kill` 后不会自启。
4. **云监控阈值**：`NON_ESTABLISHED` 原为 Info≥40 / Warn≥80 / Critical≥100（连续 3 周期平均），
   而正常基线就是 20–30 → 改为 **120 / 200 / 300**，与 `ESTABLISHED` 的 Critical 300 对齐。
5. 顺手：`xhanblog.conf` 的 `error_log ... debug` 改回 `warn`（一天 2MB 噪音）。

### 验证

- 本机与公网：乱 Host（80）= `000`、乱 SNI（443）= `000`、IP 直连 = `000`；
  helper 80 = 301、443 = 200，blog/buildings = `000`。
- 限速实测：单 IP 同时挂 100 个连接 → 67 连上 / 33 被丢（客户端 timeout）。
- 现状基线：`TCP_TOTAL` 37–43、`NON_ESTABLISHED` 20–27、负载 0.02。
- 8080/8082 无监听，公网扫 8080/8082/8088/3306 全部不可达（安全组只放 22/80/443）。

### 影响文件（线上，不在本仓库）

`/etc/nginx/sites-available/default`、`/etc/nginx/conf.d/00-default-444.conf`（新增）、
`/etc/nginx/sites-enabled/xhanblog.conf`（移出）、`/etc/nginx/sites-available/xhanblog.conf`、
`/etc/iptables/rules.v4`；改动前备份在 `/root/netfix-20261130/`。
`server/nginx-helper.conf` 未受影响（本次没动 helper 的 vhost）。

### 遗留

- `blog.xhanx.cn` / `buildings.xhanx.cn` 的 A 记录**故意没删**（用户留着以后可能恢复），
  现在命中 catch-all，浏览器看到的是连接重置。
- 没加 SSH 限速：实测 22 端口 TIME_WAIT 只有 1（约 1 次/分钟），密钥登录下价值很低。
- 仍读不到 `auth.log`（`work` 不在 `adm` 组），SSH 爆破量靠间接指标判断。
- 服务端文件全部保留（`/home/work/sales-backend`、`/home/work/xhanBlog`、`/var/www/html/dist`），确认一周无人使用后再清。
