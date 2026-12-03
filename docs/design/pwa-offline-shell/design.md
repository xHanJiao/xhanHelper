# 手机 PWA：离线壳、重复打开加速与更新提示

> 日期：2026-12-02 · 分支 `feat/pwa-offline-shell`
> 方案全文（含选型对比、Service Worker 人话解释、兼容性矩阵）：`~/.opencode/plan/service-worker-explainer.html`
> 关联：`docs/design/mobile-web-parity/01-m1-shell-mobile.md` 第八节（原「不加 service worker」已在此更新）

**估算（开工）：** 4 面 / 2 缝（1 条需真机探针）/ 2 次真机往返 / 3 个待拍决定 · ~4–6h
**估算（定稿）：** 4 面 / 2 缝（nginx 生效、iOS 缓存回收）/ 2 次真机往返 · ~3.5–5h

## 一、要解决什么

iPhone 主屏 PWA 两个痛点：

1. **断网/弱网打开纯白屏**：没有 Service Worker，连 HTML 壳都拿不到。
2. **每次打开慢**：线上 nginx 1.18 未开 gzip（入口 JS 119KB 原样传）、`/assets/*` 无 `Cache-Control`（每次逐文件回源校验）、HTTP/1.1（并发 6 连接排队）。

## 二、不做什么

- 不缓存 API / 用户数据，不做离线读写（只保证壳不白屏）。
- 不用 Push / Background Sync / Periodic Sync。
- 不自写 `sw.js`（用 Workbox + vite-plugin-pwa 生成）。
- 不自动刷新页面打断输入。
- macOS 客户端内嵌 WebView 不注册 SW。

## 三、决策

| 决策 | 结论 |
|---|---|
| 更新策略 | **C**：打开先显示缓存壳 → 后台检查 → 发现新版弹底部横幅 → 用户点「刷新」才切换，「稍后」继续用旧版 |
| 实现 | `vite-plugin-pwa@2`（`generateSW`）+ Workbox 7.4；`registerType: 'prompt'`、`injectRegister: null`、`manifest: false` |
| 预缓存范围 | 全部 `dist` 构建产物（约 2 MB）；文件名带 hash，天然可长缓存 |
| 更新提示 | 底部通知条（AppShell 内、底部 Tab 上方，不遮聊天输入卡；登录/分享页浮底），不用弹窗 |
| 离线提示 | 断网时同位置显示「离线中 · 数据可能不是最新」 |
| AdminView | 不排除（简单稳妥，离线也能开后台） |
| 降级 | 无 SW 的浏览器 / 开发环境 / 内嵌 WebView：不注册，行为与接入前完全一致；首次访问 SW 管不到，靠 nginx + 静态壳 |

## 四、实现（三层）

### L1 nginx（`server/nginx-helper.conf.example`，线上需 root 手动安装）

- `listen 443 ssl http2;`（nginx 1.18 写法）
- `gzip on` + `gzip_types`（js/css/json/manifest/svg；`text/event-stream` 不在其中，SSE 不受影响）
- `location /assets/ { expires 1y; }`（文件名带 hash）
- `location = /sw.js { expires -1; }`（`Cache-Control: no-cache`，否则永远发现不了新版本）
- `index.html` 保持 `expires -1`；用 `expires` 而不是 `add_header`，避免顶掉 server 级三条安全头

### L2 静态启动壳（`front-end/index.html`）

`#boot`（在 `#app` 外）内联主题底色 + 图标 + 波浪线 + 字标（浅色 `#F9F5EC` / 深色 `#1E1F21`，与 `--bottom-chrome` 一致），不依赖任何 JS/CSS 文件。品牌块整组略高于屏幕中心（图标中心约 45.5%），和 iOS 启动图里的布局一致：iPhone 主屏 PWA 的视口不含顶部状态栏，head 脚本按 `(screen.height - innerHeight) / 2` 设置 `--boot-lift` 把启动壳抬回屏幕坐标，接上时不跳、不闪；只对 iPhone/iPod 竖屏且差值 <80px 应用（iPad 没有启动图，不做像素对齐）。Android 没有对应的系统启动图可对齐，启动壳按通用位置显示（只保证 iOS 同心）。启动壳只在手机主屏 PWA 显示（iOS `navigator.standalone` + `maxTouchPoints > 0` / 移动端 `display-mode: standalone`），桌面（含台式机安装型 PWA、macOS Safari 添加到程序坞）/普通浏览器不出现。启动壳本身是静态的，只有加载超过 1s 时波浪线才开始轻微呼吸；主屏 PWA 要等首屏会话消息渲染并贴底、且至少展示 1s（4s 兜底）才加 `.is-done` 淡出 220ms 移除。

#### iOS 启动图（`front-end/public/splash/`）

`apple-touch-startup-image` 共 22 张（11 种 iPhone 竖屏尺寸 × 浅/深色），用和启动壳同一套布局（图标 + 波浪 + 字标）合成到启动壳底色，静态图。浅色链接兜底，深色带 `prefers-color-scheme` 覆盖（不支持时退回浅色）。图片不进 SW 预缓存（`globIgnores: ['**/splash/**']`），由 iOS 在启动时自己取。生成时必须按「逻辑尺寸 × DPR」用 CDP 设视口截图（如 393×852 @3x）；不要用无头 Chrome 的 `--window-size`——macOS 下有 500px 最小窗口宽度，会把品牌块横向带偏约 50pt。启动壳现在只在 head 脚本打上 `boot-standalone` 时显示（手机主屏 PWA；桌面安装型 PWA 不算），CDP 模拟不了这个判定，生成时要临时给 `.boot` 加 `display:block!important`，否则截出空图。

### L3 Service Worker

| 文件 | 改动 |
|---|---|
| `front-end/vite.config.js` | `VitePWA`：prompt、`navigateFallback: '/index.html'`、`navigateFallbackDenylist: [/^\/api\//, /^\/images\//]`、`cleanupOutdatedCaches`、dev 禁用 |
| `front-end/src/utils/pwaGuard.js` | 纯函数 `shouldRegisterPWA`（线上 && 支持 SW && 非内嵌 WebView） |
| `front-end/src/pwa.js` | `registerSW({ immediate: true })`；`onNeedRefresh` 置横幅；每小时 `registration.update()` + 回前台补检查；点「刷新」先收横幅，等 `registration.waiting` 清空后 reload（最多 2s）；在线/离线事件维护状态 |
| `front-end/src/main.js` | 挂载后 `initPWA()` |
| `front-end/src/components/PwaNotice.vue` | 「新版本已就绪 / 刷新 / 稍后」与「离线中」通知条 |
| `front-end/src/layouts/AppShell.vue` | 通知条插在底部 Tab 上方，不遮聊天输入卡 |
| `front-end/src/App.vue` | 登录/分享等裸路由浮底显示通知条 |

构建产物：`dist/sw.js` + `dist/workbox-*.js`，随 `make deploy-frontend` 一起上传；部署流程不变。

## 五、验收

- `cd front-end && npm test`（含 `pwaGuard.test.js`）、`npm run build` 通过；`dist/sw.js` 存在，预缓存清单含 `index.html`、manifest、图标与全部 assets。
- 本机 `vite preview`：首次打开 SW 安装并填充缓存；二次打开由 SW 控制；停掉静态服务后刷新仍能渲染壳与登录页；`registration.update()` 能弹出「新版本已就绪」，点「刷新」先收横幅并兜底重载，新 SW 接管。启动壳在浅/深色下都按设计渲染；手机主屏 PWA 至少展示 1s 再淡出，桌面（含桌面安装 PWA）/普通浏览器不显示启动壳。
- 本机 LAN（`vite preview --host` + mkcert 证书，手机同 Wi-Fi）：主屏 PWA 冷启动先看到系统启动图，接上启动壳时颜色与图标位置连续，品牌画面停留 ≥1s 后淡出到上次会话、停在最新消息；浅色/深色各一次。注：iOS 会缓存启动图，换图后要删掉主屏图标重加才一定生效；重加会清掉登录态，需先登录一次。
- 线上（nginx 与前端已于 2026-12-02 部署；iPhone 真机待验）：
  - 第二次打开明显更快；飞行模式从主屏打开不白屏，出现「离线中」。
  - 部署新版本后打开出现更新横幅；点「刷新」进入新版；点「稍后」不打断输入。
  - 登录过期仍走 401 → 登录页；分享页 `/s/...`、文档、图片正常。
  - macOS 客户端内嵌页未注册 SW（`navigator.serviceWorker.controller` 为 null）。

## 六、风险与回滚

- **旧版本驻留**：用户不点「刷新」就一直用旧版。缓解：每小时 + 回前台检查、横幅常驻；下次冷启动会激活等待中的 SW。
- **iOS 更新应用兜底（2026-12-03）**：workbox 的 `updateSW(true)` 依赖 `controllerchange` 才 reload，iOS 主屏 PWA 可能不派发，表现为点「刷新」无反应。现在点击先收横幅，`updateSW(true)` 后等 `registration.waiting` 清空再 reload（最多 2s）；详见 `docs/bugs/082-pwa-update-refresh-noop.md`。
- **多标签页**：一个标签点刷新切到新 SW，其他旧标签的懒加载 chunk 可能 404。手机 PWA 单标签；桌面多标签属于已知边界（全局 chunk 加载失败兜底不在本方案内）。
- **iOS 缓存回收**：系统存储紧张时可能清掉 Cache Storage，退回首次加载，功能不受影响。
- **部署后第一次打开**：新 hash 资源必须下载，SW 救不了；靠 L1 gzip/HTTP2 兜住。
- **回滚 nginx**：恢复备份 → `nginx -t && systemctl reload nginx`，前端不依赖新指令。
- **回滚 SW**：`selfDestroying: true` 构建一次并部署（注销 SW + 清缓存），再移除注册代码与插件；或直接部署上一版 dist。
- 本方案不改后端、不改 schema，无数据回滚。

## 七、上线记录（2026-12-02）

- **nginx**：线上 `/etc/nginx/sites-available/helper.xhanx.cn` 由 `server/nginx-helper.conf` 替换（备份 `helper.xhanx.cn.bak-2026-12-02-*`）；`nginx -t` + `systemctl reload nginx` 通过。验证：`ALPN protocol: h2`、入口 JS `content-encoding: gzip`、`/assets/` `max-age=31536000`、`/index.html` `no-cache` + 三条安全头。
- **前端**：`make deploy-frontend` 部署 commit `7e1aebc3`；线上 `/sw.js` 返回 HTTP/2 200 + `no-cache` + `application/javascript`；生产 Chrome 中 SW `activated`、预缓存 107 条。
- **待验**：iPhone 主屏 PWA 的二次打开、飞行模式、弱网、登录过期、分享页/文档/图片；更新横幅需等下一次部署（首次从「无 SW」到「有 SW」不会弹横幅）。
- **遗留 P3**（未修，记在 `docs/code-review/pwa-offline-shell/2026-12-02.md`）：无底部 Tab 时通知条缺安全区 padding；`.composer-reopen` / 文档页 `.mobile-bar` 与通知条重叠。

## 八、启动画面与开机动画（2026-12-03）

- **冷启动探针**：iPhone 深色模式下点主屏图标，第一帧是系统默认黑屏（没有转圈），确认 iOS 不会自动生成图标启动图，需要自己做 `apple-touch-startup-image`。
- **L2 启动壳**：spinner 换成「图标 + 波浪线 + 字标」静态品牌页；和 iOS 启动图同一套布局、品牌块整组略高于屏幕中心（图标中心约 45.5%）；iPhone 主屏 PWA 按 `(screen.height - innerHeight) / 2` 抬回屏幕坐标（仅竖屏、iPhone/iPod、差值 <80px），接上不跳不闪；只在手机主屏 PWA 显示（iOS `navigator.standalone` + `maxTouchPoints > 0` / 移动端 `display-mode: standalone`），桌面（含台式机安装型 PWA、macOS Safari 添加到程序坞）/普通浏览器不出现。加载超过 1s 时波浪线才开始轻微呼吸（快开时看不到这层动画）；首屏就绪后淡出 220ms。`prefers-reduced-motion` 下波浪不动。
- **撤场时机**：`main.js` 不再挂载即淡出。主屏 PWA（head 脚本判定的 `boot-standalone`）由聊天页在首屏消息渲染并贴底后通过 `boot.js` 发一次就绪信号；信号与 1s 最短展示同时满足才开始淡出，4s 兜底防接口挂住。普通浏览器和桌面安装版 PWA 不显示启动壳。登录页/其它路由在 `router.afterEach` 落地即放行。
- **启动图标**：启动壳图标由 512px（293KB）换成 336px（29KB，3x 屏正好等于启动图里的 336px），避免慢网首帧图标还没到、画面上空一块。
- **启动图重生成**：第一版启动图用无头 Chrome 的 `--window-size` 生成，macOS 下受 500px 最小窗口宽度影响，品牌块偏右约 50pt；改为 CDP 按逻辑视口（393×852 等）+ DPR 重生成 22 张，与启动壳同一位置。
- **iOS 启动图**：`public/splash/` 22 张（11 种竖屏尺寸 × 浅/深），与启动壳同布局（图标 + 波浪 + 字标）；浅色兜底、深色用 `prefers-color-scheme` 覆盖；不进 SW 预缓存。
- **真机第一轮**：深色/浅色启动图都生效；但启动图（只有图标）和启动壳（图标+浪+字标、有入场动画）不一致，整个开机画面一闪而过时显得打扰，于是统一成两边同布局、启动壳去掉入场动画。
- **真机第二轮**：统一布局后图标仍是一闪而过（页面几百毫秒就能画完），决定给启动壳加「首屏就绪才撤 + 主屏 PWA 至少 1s」，让图标看清、撤场时对话已经贴底。注：删掉主屏图标重加会清掉该 origin 的登录态，重加后要先登录一次再测冷启动。
- **真机第三轮**：反馈图标整体偏下、桌面端也显示启动壳。→ 品牌块改为整组居中并上移 10px（图标中心约 45.5%），22 张启动图同步重生成；启动壳只在手机主屏 PWA 显示（移动端 `display-mode: standalone` / iOS `navigator.standalone` + `maxTouchPoints > 0`），桌面（含台式机安装型 PWA、macOS Safari 添加到程序坞）/普通浏览器不出现。评审进一步发现 iPhone 主屏 PWA 视口不含顶部状态栏（约短 60pt），启动壳会比启动图低约 30pt；head 脚本按 `(screen.height - innerHeight) / 2` 设置 `--boot-lift` 抬回屏幕坐标（iPad 无启动图，不做像素对齐）。
- **颜色对齐**：`manifest.webmanifest` 的 `background_color` 由 `#F7EEDD` 改为 `#F9F5EC`，和启动壳/启动图一致，消掉 Android 启动屏到页面的色阶。
- **验证**：`npm test` 85 通过、`npm run build` 通过（precache 108 条 / 2071.42 KiB，含 `icon-336`；splash 不在清单里）；Chromium 截图浅/深两版启动壳。
- **待真机**：新的高度是否合适、主屏 PWA 冷启动品牌画面是否清楚可见 ≥1s、淡出后是否直接落在上次会话且贴底、启动图与启动壳的接缝、桌面端不再出现启动壳。
- **影响文件**：`front-end/index.html`、`front-end/src/main.js`、`front-end/src/boot.js`、`front-end/src/views/ChatView.vue`、`front-end/public/icons/icon-336.png`、`front-end/public/splash/*`、`front-end/public/manifest.webmanifest`、`front-end/vite.config.js`。
