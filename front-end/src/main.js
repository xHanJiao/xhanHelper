import { createApp } from 'vue'
import { createPinia } from 'pinia'
import './styles/tokens.css'
import './style.css'
import App from './App.vue'
import router from './router'
import { initPWA } from './pwa'
import { bootReady, onBootReady } from './boot'
import { applyChatFont, readChatFont } from '@/utils/chatFont'

// 手机 PWA 里能缩放就一眼看出是网页，整体禁掉（单指滚动/长按选择不受影响）
document.addEventListener('gesturestart', (e) => e.preventDefault()) // iOS 捏合，viewport 的 user-scalable 在 iOS 无效
document.addEventListener('touchmove', (e) => {
  if (e.touches.length > 1) e.preventDefault()
}, { passive: false })

applyChatFont(readChatFont())

const app = createApp(App)
const pinia = createPinia()

app.use(pinia)
app.use(router)

// 非聊天页没有首屏数据要等，路由落地即可撤场。聊天页由 ChatView 在消息渲染并贴底后发信号。
router.afterEach((to) => {
  if (to.name !== 'Chat' && to.name !== 'ChatWithId') bootReady()
})

const boot = document.getElementById('boot')
if (boot) {
  // head 里的内联脚本已判定主屏 PWA（含 iOS navigator.standalone 兜底）并打上 class
  const standalone = document.documentElement.classList.contains('boot-standalone')
  const start = performance.now()
  let released = false
  const release = () => {
    if (released) return
    released = true
    // 主屏 PWA 至少展示 1s，让「系统启动图 → 启动壳」接上后能看清；普通浏览器不设下限
    const wait = standalone ? Math.max(0, 1000 - (performance.now() - start)) : 0
    setTimeout(() => {
      boot.classList.add('is-done')
      setTimeout(() => boot.remove(), 240)
    }, wait)
  }
  if (standalone) {
    // 首屏会话就绪（ChatView 发信号）后再撤；4s 兜底防接口挂住
    onBootReady(release)
    setTimeout(release, 4000)
  } else {
    // 普通浏览器不等首屏数据：挂载后下一帧就撤，只遮白屏那一下
    requestAnimationFrame(() => requestAnimationFrame(release))
  }
}

app.mount('#app')
initPWA()
