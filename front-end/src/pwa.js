import { ref } from 'vue'
import { registerSW } from 'virtual:pwa-register'
import { isMacEmbedded } from '@/utils/embed'
import { shouldRegisterPWA } from '@/utils/pwaGuard'

const UPDATE_CHECK_MS = 60 * 60 * 1000

const needRefresh = ref(false)
const offline = ref(typeof navigator !== 'undefined' && navigator.onLine === false)
let applyUpdate = () => {}
let initialized = false

export function usePWA() {
  return {
    needRefresh,
    offline,
    applyUpdate: () => applyUpdate(),
    dismissUpdate: () => { needRefresh.value = false }
  }
}

// 注册 Service Worker（C 方案：新版本先等着，用户点「刷新」才接管）。
// 不支持的浏览器 / 开发环境 / 客户端内嵌 WebView 直接跳过，行为与接入前一致。
export function initPWA() {
  if (initialized) return
  initialized = true

  window.addEventListener('online', () => { offline.value = false })
  window.addEventListener('offline', () => { offline.value = true })

  if (!shouldRegisterPWA({
    isProd: import.meta.env.PROD,
    hasServiceWorker: 'serviceWorker' in navigator,
    embedded: isMacEmbedded()
  })) return

  const updateSW = registerSW({
    immediate: true,
    onNeedRefresh() { needRefresh.value = true },
    onRegisterError(error) {
      console.warn('[pwa] Service Worker 注册失败', error)
    },
    onRegisteredSW(_swUrl, registration) {
      if (!registration) return
      // iOS 主屏 PWA 挂起时定时器不走：回前台补一次检查；在线时才查，断网查只会报错
      const check = () => {
        if (!navigator.onLine) return
        registration.update().catch((error) => {
          console.warn('[pwa] 检查更新失败', error)
        })
      }
      setInterval(check, UPDATE_CHECK_MS)
      document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'visible') check()
      })
    }
  })
  applyUpdate = () => updateSW(true)
}
