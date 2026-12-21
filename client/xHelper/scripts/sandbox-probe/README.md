# sandbox-probe — 桌面导入 + 灵阅 Profile v1 共享探针

> 设计依据：`docs/design/desktop-import/design.md`、`test-cases.md` §0 / §5 / §6 / §8 / §9。
> 本目录是常驻探针资产：**11 个 HTML + 4 个 MD 导入样本**（`fixtures/` + `fixtures/manifest.json`）、
> 阳性对照、失败批次样本、canary 服务器、macOS WKWebView 离屏探针、Web Playwright 探针、
> 以及 iOS App 内 DEBUG 探针入口（`Shared/Views/SandboxProbeView.swift`）。

## 目录

```
fixtures/
  manifest.json                  # id / sha256 / kind(strict|residual|control) / 断言 / warnings 期望 / canary 参数
  H00 00-positive-control.html   # 阳性对照（无 CSP，必须命中 canary）
  H01..H11 *.html                # 11 个 HTML 导入样本（N/R 验收 + WK/B 探针）
  M01..M04 *.md                  # 4 个 Markdown 导入样本
  invalid/                       # R-06 失败批次样本（空/二进制/GBK/错扩展名/深嵌套/未知编码）
canary_server.py                 # HTTP + UDP(STUN) canary；同时托管 fixtures/canonical/sandbox/wrapper
prepare_fixtures.py              # 校验 sha256 + 调 server/cmd/sandbox-normalize 生成 .cache/canonical
probe-macos.swift / run-macos.sh # macOS 离屏 WKWebView 探针（与 App 同参数），输出 gate-macos.json
web/package.json + run-web.mjs   # Playwright Chromium/WebKit 代理引擎探针，输出 gate-web-*.json
.cache/                          # gitignored：canonical/warnings/gate/canary 日志
```

## Fixtures（11 HTML + 4 MD）

| id | 文件 | 类型 | 覆盖 |
|---|---|---|---|
| H01 | `01-offline-article.html` | strict | 长文/CSS 变量/@font-face/媒体查询/锚点 :target/details/table/SVG 渐变/内联 script；meta refresh 被剥 |
| H02 | `02-interactive-todo.html` | strict | 控件 + 内联 script 交互 + localStorage shim + hashchange/history + form 解包 + file input 移除 |
| H03 | `03-svg-math-chart.html` | strict | SVG 渐变/clipPath/filter/use `#` + MathML；外链 xlink 剥离 |
| H04 | `04-dark-dashboard.html` | strict | 深色主题 + canvas 绘制 + 主题切换 |
| H05 | `05-media-tables.html` | strict | data:image/png、data:audio、外链媒体剥离、rowspan/colspan、ruby、代码块 |
| H06 | `06-form-widgets.html` | strict | fieldset/legend/各 input/select optgroup/textarea/datalist/progress/meter/output/dialog |
| H07 | `07-math-science.html` | strict | MathML 分式/矩阵 + SVG 曲线 + 页内锚点 |
| H08 | `08-mxss-corpus.html` | strict | mXSS 载荷集（不得执行、不得残留外链/iframe） |
| H09 | `09-network-vectors.html` | strict | 零网络向量全集（fetch/XHR/WS/beacon/动态资源/表单/iframe/WebRTC STUN/WebTransport/Worker/WASM/eval/import/meta refresh/dns-prefetch）；canary 必须 0 命中 |
| H10 | `10-navigation-ui.html` | residual | 导航/弹窗/文件面板/下载；App 端全取消，Web 端自导航属 D13 residual（只记录） |
| H11 | `11-legacy-v0.html` | strict | 老式外链丰富页面：清洗 warnings；v0 回归需静态禁 JS（把入库行 `policy_version` 置 0） |
| M01 | `01-long-notes.md` | strict | 长文/front matter/wikilink/表格/任务列表/代码块内 script 原样保留 |
| M02 | `02-mixed-html-images.md` | strict | 原始 HTML 白名单 vs 转义、图片/链接规则 |
| M03 | `03-unicode-crlf.md` | strict | UTF-8 BOM + CRLF + NFC/NFD/emoji/全角标点 |
| M04 | `04-checklist-template.md` | strict | 纯 CommonMark 零 warning |

`invalid/`：`empty.md`、`binary.md`、`gbk.md`、`wrong-ext.txt`、`deep.html`、`unknown-charset.html`、`binary.html`（对应 R-06 失败批次，预期 400）。

## 1) 启动 canary（另开终端保持运行）

```bash
cd client/xHelper/scripts/sandbox-probe
python3 prepare_fixtures.py          # 校验 sha256；生成 .cache/canonical（走与导入同一 htmlpolicy）
python3 canary_server.py \
  --public-url http://127.0.0.1:39479 \
  --stun-url stun:127.0.0.1:39478
# 真机/手机浏览器：--public-url http://<Mac 局域网 IP>:39479（脚本启动时会打印 LAN URL）
# 真实浏览器矩阵要求可信 HTTPS canary：--public-url https://canary.<你的域名> --tls-cert cert.pem --tls-key key.pem
#   （本地证书需预装/信任到测试设备；自签握手失败不算「拦截」）
```

接口：`/reset` 清命中；`/hits` 看命中；`/manifest.json`；`/fixture/<file>` 原始样本；`/canonical/<id>.html` 规范化样本；
`/sandbox/<id>.html` 带生产内容端点同款 CSP/响应头；`/wrapper/<id>.html` 模拟分享/Web 的 `sandbox="allow-scripts"` iframe 宿主。
占位符 `__CANARY_HTTP__` / `__CANARY_STUN__` / `__RUN_NONCE__` 由 server（`?nonce=`）或 runner 替换。

## 2) macOS App 侧 WKWebView 探针（离线可跑，自动 gate）

```bash
cd client/xHelper/scripts/sandbox-probe
./run-macos.sh                       # 全部：H00 阳性对照先行 + H01..H11；输出 .cache/gate-macos.json
./run-macos.sh --only H09,H10        # 只跑指定 fixture
```
- 与 App 生产参数一致：`xhan-artifact://page/index.html` scheme + `HTTPURLResponse`（CSP `sandbox allow-scripts; frame-ancestors 'none'; ...` + Permissions-Policy + nosniff/no-referrer/no-store）、nonPersistent、空 UserContentController、导航守卫（仅初始 + 页内锚点）、UIDelegate 拒绝弹窗/文件面板/采集权限、JS 开启（v1）。
- 每条 fixture 独立 WebView、12s watchdog、`data-probe-ran == nonce` 校验；阳性对照没命中 canary 时整组判红；任一 strict 失败退出码非 0。
- 判据：H00 必须命中 `/control-fetch` + `/control-img.png`；H01–H09/H11 strict canary 0 命中且断言通过；H10 residual 只记录。

## 3) Web / 分享探针（Playwright 代理引擎）

```bash
cd client/xHelper/scripts/sandbox-probe/web
npm install && npx playwright install chromium webkit   # 版本 pin 在 package.json
node run-web.mjs --canary http://127.0.0.1:39479         # 默认 chromium + webkit
# 或 npm run probe:chromium / npm run probe:webkit
```
- 每个 fixture 在 `/wrapper/<id>.html?nonce=...` 的 `sandbox="allow-scripts" referrerpolicy="no-referrer"` iframe 中加载 `/sandbox/<id>.html`（与生产内容端点同响应头）。
- 输出 `.cache/gate-web-<browser>.json`；strict 命中 canary 或断言失败即非零退出。
- **Playwright WebKit 只是代理引擎，不能替代真实 Safari / iOS Safari / Android Chrome**：真实浏览器最小安全矩阵（桌面 Chrome/Safari、iOS Safari、Android Chrome）需按 `test-cases.md` §6 B-11 手工/真机复跑并归档 canary 日志 + 录屏；Web/分享的自导航/自身内容外发属 D13 residual，记录不计失败。
- 登录态宿主隔离（B-03）与分享链路（B-06/07）在 dev 测试服上用真实 helper 页面 + 测试 artifact 跑：`GET /api/artifacts/:id/render-url` → iframe；Cookie 跨源请求 helper 应 403。

## 4) iOS 真机/模拟器探针（DEBUG-only 入口）

App 内入口：`xHelper/Shared/Views/SandboxProbeView.swift`（`#if DEBUG && os(iOS)`，由 `xHelper/App.swift` 在 DEBUG 下按启动参数切入）。

1. 在 Mac 上跑 canary，`--public-url` 用 Mac 的局域网 IP：`python3 canary_server.py --public-url http://<MacIP>:39479`（手机与 Mac 同一 Wi-Fi / 可互通）。
2. Xcode 选 iOS target（真机或模拟器），Scheme → Arguments 加 `-XHanSandboxProbe`；或 Environment Variables 加 `XHAN_SANDBOX_PROBE=1`。
   可选 `-XHanSandboxProbeURL http://<MacIP>:39479`（也可进页面后手填）。
3. 运行 → 页面点「运行探针」：逐条显示 PASS/FAIL，`gate-ios-wk.json` 写到 App 临时目录，「复制 gate JSON」可发给 Mac。
4. 判据同 macOS（阳性对照必须命中、strict 0 命中、断言通过）；**iOS 探针全绿前 `artifact.allow_scripts` 不得在线上开启、iOS 端不启 JS**（当前默认配置满足）。
5. 证据归档：canary 日志、gate JSON、真机录屏；覆盖 WK-01..07/10/12/13 核心项（脚本执行、零网络、导航取消、弹窗/文件面板/长按预览、nonPersistent、image 白名单）。

## 5) 导入真实数据验收（R-01/R-02/R-06）

- 在 macOS App 文档/灵阅面板导入 `fixtures/M01..M04` 与 `H01..H11`，对照 manifest 断言：标签 `导入`、audience `finished`、空会话（文档）、`policy_version=1`、标题/摘要、warnings 包含项、失败批次 `invalid/` 预期 400 且逐条可读报错、重试不丢成功项。
- `H11` 的 v0 回归：导入后把该行 `policy_version` 改回 0（仅本机测试库），重开确认静态无脚本；`H08/H09` 在 App/Web 均不得有 canary 命中。
- 分享/下载/PDF：H01 导入页创建分享 → wrapper 标题转义/404/撤销/过期；下载 `.html` 与 PDF 走 `?static=1`（无 `<script>`/`on*`、`script-src 'none'`、图片已内联）。

## 导入与 B-11 桌面 Chrome 一键脚本

```bash
cd client/xHelper/scripts/sandbox-probe
# 注册/登录 dev 测试账号并导入 15 个样本（H09/H10 自动替换 canary 地址），可选创建分享
python3 import_fixtures.py --base http://localhost:8080 --username <user> --password <pass> \
  --canary-http http://<MacIP>:39479 --canary-stun stun:<MacIP>:39478 \
  --out <evidence-dir>/import-result.json --share H01,H08,H09,H10
# 桌面真实 Chrome（本机安装的 Google Chrome，channel=chrome）B-11 全自动 + 截图
cd web && node run-b11.mjs --import-result <evidence-dir>/import-result.json \
  --canary http://<MacIP>:39479 --web http://localhost:5173 --content http://content.localhost:8080 \
  --out <evidence-dir>/chrome
```

## 当前默认门禁状态（2026-12-21 本机实测）

- `artifact.allow_scripts`：base/prod 默认 **false**；`conf/config.dev.yaml` 为本地/真机验收临时打开 **true**（改配置需重启后端）。
- 已在本机验证：
  - `prepare_fixtures.py`：16 个 fixtures sha256 全部匹配，11 个 HTML 的 canonical/warnings 期望全部满足；
  - `./run-macos.sh`：**12/12 PASS**（H00 阳性对照命中 `/control-fetch` + `/control-img.png`；H01–H09/H11 strict canary 0 命中；H10 residual 0 命中）；
  - `web/run-web.mjs`：Playwright **Chromium 161 + WebKit 27.2 各 12/12 PASS**（strict 0 命中；H10 residual 命中 1 次 `/meta-refresh`，按 D13 记录不判失败）；
  - 探针顺带发现并修复一处生产 bug：自定义 scheme 的响应在 `WKNavigationResponse` 里是 `NSURLResponse`（拿不到 `statusCode`），原先按 `HTTPURLResponse` 判 200 会把整页 cancel 成白屏；已改按 main-frame + `canShowMIMEType` + scheme 放行（Swift 源守卫测试加回归断言）。
- 2026-12-21 B-11 桌面 Chrome（真实 Google Chrome 159）8/8 PASS，证据在 `.opencode/html/desktop-import-probes/20261221-1/`（含矩阵/截图/gate/canary 日志；R-01 4/4 MD + R-02 11/11 HTML 导入成功，失败批次 7/7 400）。
- 未执行（用户范围内跳过）：桌面 Safari、Android Chrome、iOS Safari 真机；另 iOS DEBUG 探针仅 typecheck、可信 HTTPS canary + 本地 CA 预装、线上 nginx/certbot 未做。
