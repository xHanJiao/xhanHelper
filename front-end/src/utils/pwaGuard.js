// Service Worker 是否注册：开发环境没有 SW 产物；内嵌 WebView（XH_BRIDGE）
// 不参与，避免和客户端自己的缓存/更新节奏打架；不支持 SW 的浏览器直接退回现状。
export function shouldRegisterPWA({ isProd, hasServiceWorker, embedded }) {
  return Boolean(isProd && hasServiceWorker && !embedded)
}
