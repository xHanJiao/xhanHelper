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

`#app` 里内联主题底色 + 居中 spinner（浅色 `#F9F5EC` / 深色 `#1E1F21`，与 `--bottom-chrome` 一致），不依赖任何 JS/CSS 文件；Vue 挂载时自动替换。

### L3 Service Worker

| 文件 | 改动 |
|---|---|
| `front-end/vite.config.js` | `VitePWA`：prompt、`navigateFallback: '/index.html'`、`navigateFallbackDenylist: [/^\/api\//, /^\/images\//]`、`cleanupOutdatedCaches`、dev 禁用 |
| `front-end/src/utils/pwaGuard.js` | 纯函数 `shouldRegisterPWA`（线上 && 支持 SW && 非内嵌 WebView） |
| `front-end/src/pwa.js` | `registerSW({ immediate: true })`；`onNeedRefresh` 置横幅；每小时 `registration.update()` + 回前台补检查；`updateSW(true)` 切新版；在线/离线事件维护状态 |
| `front-end/src/main.js` | 挂载后 `initPWA()` |
| `front-end/src/components/PwaNotice.vue` | 「新版本已就绪 / 刷新 / 稍后」与「离线中」通知条 |
| `front-end/src/layouts/AppShell.vue` | 通知条插在底部 Tab 上方，不遮聊天输入卡 |
| `front-end/src/App.vue` | 登录/分享等裸路由浮底显示通知条 |

构建产物：`dist/sw.js` + `dist/workbox-*.js`，随 `make deploy-frontend` 一起上传；部署流程不变。

## 五、验收

- `cd front-end && npm test`（含 `pwaGuard.test.js`）、`npm run build` 通过；`dist/sw.js` 存在，预缓存清单含 `index.html`、manifest、图标与全部 assets。
- 本机 `vite preview`：首次打开 SW 安装并填充缓存；二次打开由 SW 控制；停掉静态服务后刷新仍能渲染壳与登录页；`registration.update()` 能弹出「新版本已就绪」，点「刷新」后新 SW 接管。
- 线上（需用户 root 安装 nginx + 部署前端后真机验收）：
  - 第二次打开明显更快；飞行模式从主屏打开不白屏，出现「离线中」。
  - 部署新版本后打开出现更新横幅；点「刷新」进入新版；点「稍后」不打断输入。
  - 登录过期仍走 401 → 登录页；分享页 `/s/...`、文档、图片正常。
  - macOS 客户端内嵌页未注册 SW（`navigator.serviceWorker.controller` 为 null）。

## 六、风险与回滚

- **旧版本驻留**：用户不点「刷新」就一直用旧版。缓解：每小时 + 回前台检查、横幅常驻；下次冷启动会激活等待中的 SW。
- **多标签页**：一个标签点刷新切到新 SW，其他旧标签的懒加载 chunk 可能 404。手机 PWA 单标签；桌面多标签属于已知边界（全局 chunk 加载失败兜底不在本方案内）。
- **iOS 缓存回收**：系统存储紧张时可能清掉 Cache Storage，退回首次加载，功能不受影响。
- **部署后第一次打开**：新 hash 资源必须下载，SW 救不了；靠 L1 gzip/HTTP2 兜住。
- **回滚 nginx**：恢复备份 → `nginx -t && systemctl reload nginx`，前端不依赖新指令。
- **回滚 SW**：`selfDestroying: true` 构建一次并部署（注销 SW + 清缓存），再移除注册代码与插件；或直接部署上一版 dist。
- 本方案不改后端、不改 schema，无数据回滚。
