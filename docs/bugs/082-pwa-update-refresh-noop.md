# 082 · PWA 更新横幅点「刷新」无反应

## 表现

iPhone 主屏 PWA 弹出「新版本已就绪 / 刷新 / 稍后」后，点「刷新」没有任何反应，横幅也不消失；点「稍后」正常收起。

## 根因

`vite-plugin-pwa` 的 `registerSW`（prompt 模式）里，`updateSW(true)` 只负责给等待中的 SW 发 `SKIP_WAITING`，页面 reload 依赖 `controllerchange` / `controlling` 事件。iOS 主屏 PWA 上该事件可能不派发（或等待中的 SW 已不在），于是页面不 reload，`needRefresh` 仍为 true，看起来就是「点了没反应」。

桌面 Chrome 同一流程正常，所以这是 iOS 生命周期差异，不是按钮没绑事件。

## 最终方案

`front-end/src/pwa.js`：

- 点击「刷新」先把 `needRefresh` 置 false，横幅立即收起，给用户反馈。
- 仍调用 `updateSW(true)`；promise 失败只打日志，不吞掉。
- 无论事件是否到达，等 `registration.waiting` 清空（新 SW 已 activate）后 `window.location.reload()`；最多等 2s，避免固定延时撞上慢激活、被旧 SW 回旧页。页面若已被正常 reload，等待循环随文档销毁，不会二次刷新。

## 验证

- `npm test` 85 通过、`npm run build` 通过。
- Chrome（vite preview + SW）真实新旧版本切换：点「刷新」横幅立即消失，2.5s 内 `navigation.type = reload`、waiting SW 清空、无 console 报错。
- iOS 由兜底 reload 覆盖；注意修复只对**新构建**生效，手机上的旧版 JS 仍需先通过「稍后 + 彻底关闭重开」或删除重加图标拿到新版。

## 影响文件

`front-end/src/pwa.js`
