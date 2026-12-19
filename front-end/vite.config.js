import AutoImport from 'unplugin-auto-import/vite'
import Components from 'unplugin-vue-components/vite'
import { NaiveUiResolver } from 'unplugin-vue-components/resolvers'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { VitePWA } from 'vite-plugin-pwa'
import path from 'path'
import { execSync } from 'node:child_process'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const rootDir = path.dirname(fileURLToPath(import.meta.url))
const pkg = JSON.parse(readFileSync(path.join(rootDir, 'package.json'), 'utf8'))

// 构建版本 = package.json version + git 短 hash + 脏标记；git 不可用时退回 version。
// 工作区有未提交改动时必须标 -dirty：线上排查靠这行，不能把脏工作区冒充成某个 commit。
function gitOutput(args) {
  return execSync(`git ${args}`, {
    cwd: rootDir,
    stdio: ['ignore', 'pipe', 'ignore'],
    timeout: 2000
  }).toString().trim()
}

function buildVersion() {
  let commit
  try {
    commit = gitOutput('rev-parse --short HEAD')
  } catch (e) {
    console.warn('[vite] git hash unavailable, version falls back to package.json:', e.message)
    return pkg.version === '0.0.0' ? 'dev' : pkg.version
  }
  let dirty = ''
  try {
    // 只统计前端路径：前端构建的版本不该被 docs/ 或 server/ 的日常改动标脏
    if (gitOutput('status --porcelain -- .')) dirty = '-dirty'
  } catch (e) {
    // 判断不了干不干净就按脏算，宁可标脏也不谎报
    console.warn('[vite] git status unavailable, marking build as dirty:', e.message)
    dirty = '-dirty'
  }
  // 0.0.0 是占位版本，没有信息量，只留 hash
  const prefix = pkg.version === '0.0.0' ? '' : `v${pkg.version}+`
  return `${prefix}${commit}${dirty}`
}

// 手机验收要 https（getUserMedia / AudioWorklet 都要求安全上下文）。证书放 .certs/（已 gitignore），
// 有就用；没有就走 http（桌面连 localhost 本来就够）。
// VITE_DEV_HTTP=1 强制走 http —— 客户端里 web 面板（消息调试/监控看板/浏览/分享页）的地址
// 硬编码是 http://localhost:5173，自签名 https 下 WKWebView 既连不上也不接受证书。
function devHttps() {
  if (process.env.VITE_DEV_HTTP === "1") {
    console.log("[vite] http forced by VITE_DEV_HTTP=1 (.certs/ ignored)")
    return undefined
  }
  const dir = path.join(rootDir, '.certs')
  const key = path.join(dir, 'dev-key.pem')
  const cert = path.join(dir, 'dev.pem')
  if (!existsSync(key) || !existsSync(cert)) return undefined
  console.log('[vite] https enabled (.certs/)')
  return { key: readFileSync(key), cert: readFileSync(cert) }
}

// https://vite.dev/config/
export default defineConfig({
  define: {
    // 仅构建期替换的裸全局（front-end 无 TS/ESLint）；运行时请当只读常量用
    __APP_VERSION__: JSON.stringify(buildVersion())
  },
  plugins: [
    vue(),
    AutoImport({
      imports: [
        'vue',
        {
          'naive-ui': [
            'useDialog',
            'useMessage',
            'useNotification',
            'useLoadingBar'
          ]
        }
      ]
    }),
    Components({
      resolvers: [NaiveUiResolver()]
    }),
    // Service worker：只预缓存构建产物（壳 + JS/CSS/图标），不缓存 API。
    // 更新走 prompt（C 方案）：新版本在后台装好，等用户点「刷新」才接管，
    // 不自动刷新打断正在输入的内容。注册代码在 src/pwa.js（injectRegister: null）。
    VitePWA({
      registerType: 'prompt',
      injectRegister: null,
      // 已有 public/manifest.webmanifest，别让插件再生成一份
      manifest: false,
      workbox: {
        globPatterns: ['**/*.{js,css,html,svg,png,ico,webmanifest}'],
        // iOS 启动图由系统在启动时自己取，不进 SW 预缓存（否则白占 ~1MB）
        globIgnores: ['**/splash/**'],
        navigateFallback: '/index.html',
        // /api/ 与 /images/ 绝不回退到 index.html（否则接口 404 会拿到一坨 HTML）
        navigateFallbackDenylist: [/^\/api\//, /^\/images\//],
        cleanupOutdatedCaches: true
      },
      // dev 不注册：避免开发时缓存脏数据、和 HMR 打架
      devOptions: { enabled: false }
    })
  ],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src')
    }
  },
  optimizeDeps: {
    include: ['vue', 'vue-router', 'pinia', 'markdown-it']
  },
  server: {
    // 监听 0.0.0.0，手机同 Wi-Fi 直接开 http://<Mac 局域网 IP>:5173 验收
    // （语音输入要安全上下文，手机验收见 .certs/ + README 里 mkcert 那几句）
    host: true,
    https: devHttps(),
    proxy: {
      // 保留浏览器原始 Host（changeOrigin:false）：Cookie 认证的写请求要校验同源 Origin，
      // 改成后端 Host（localhost:8080）会让 Origin（localhost:5173）与 Host 不一致被当跨源拒绝。
      '/api': {
        target: 'http://localhost:8080',
        changeOrigin: false,
        // 语音 ASR 走 /api/voice/asr 的 WebSocket，Vite 不给 ws:true 就不转发 upgrade，会连不上
        ws: true
      },
      '/images': {
        target: 'http://localhost:8080',
        changeOrigin: false
      }
    }
  }
})
