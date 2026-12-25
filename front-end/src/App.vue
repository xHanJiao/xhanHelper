<script setup>
import { computed, onBeforeUnmount, onMounted, watch } from 'vue'
import { useRouter, useRoute } from 'vue-router'
import { NConfigProvider, NMessageProvider } from 'naive-ui'
import { useThemeStore } from '@/stores/theme'
import { useAuthStore } from '@/stores/auth'
import { tokenColor } from '@/styles/tokens'
import PwaNotice from '@/components/PwaNotice.vue'
import AppShell from '@/layouts/AppShell.vue'

const theme = useThemeStore()
const auth = useAuthStore()
const router = useRouter()
const route = useRoute()

// 会话失效时自动跳转登录页（心跳401/API401/跨tab登出）；登录成功/跨标签同步的跳转由 LoginView 自己处理
watch(() => auth.authenticated, (now, before) => {
  if (before && !now) {
    if (route.path !== '/login' && !route.path.startsWith('/s/')) {
      router.push('/login')
    }
  }
})

// 代码块「复制」按钮在 v-html 里，只能靠事件代理；捕获阶段拦下，
// 避免同时触发消息选择模式或正文内链跳转。
async function onCodeCopyClick(e) {
  const btn = e.target?.closest?.('[data-code-copy]')
  if (!btn) return
  e.preventDefault()
  e.stopPropagation()
  const code = btn.closest('.code-block')?.querySelector('pre code')?.textContent || ''
  let copied = true
  try {
    await navigator.clipboard.writeText(code)
  } catch (err) {
    console.error('Copy code via clipboard API failed, falling back to execCommand', err)
    copied = false
    const ta = document.createElement('textarea')
    ta.value = code
    document.body.appendChild(ta)
    ta.select()
    try {
      copied = document.execCommand('copy')
    } catch (e) {
      console.error('Copy code fallback (execCommand) failed', e)
    } finally {
      ta.remove()
    }
  }
  btn.textContent = copied ? '已复制' : '复制失败'
  setTimeout(() => { btn.textContent = '复制' }, 1500)
}

onMounted(() => document.addEventListener('click', onCodeCopyClick, true))
onBeforeUnmount(() => document.removeEventListener('click', onCodeCopyClick, true))

const themeOverrides = computed(() => {
  const dark = theme.isDark
  const t = (name) => tokenColor(name, dark)
  return {
    common: {
      primaryColor: t('appAccent'),
      primaryColorHover: t('primaryHover'),
      primaryColorPressed: t('primaryPressed'),
      primaryColorSuppl: t('appAccent'),
      bodyColor: t('chatBackground'),
      cardColor: t('surfaceStrong'),
      modalColor: t('surfaceStrong'),
      popoverColor: t('surfaceStrong'),
      textColorBase: t('assistantText'),
      textColor2: t('textSecondary'),
      textColor3: t('textMuted'),
      borderColor: t('border')
    },
    Card: {
      borderRadius: '14px'
    }
  }
})
</script>

<template>
  <NConfigProvider :theme="theme.naiveTheme" :theme-overrides="themeOverrides">
    <NMessageProvider>
      <router-view v-if="route.meta.bare" />
      <AppShell v-else />
    </NMessageProvider>
  </NConfigProvider>

  <!-- 登录/分享这类裸路由没有 AppShell；普通页面由 AppShell 在底部 Tab 上方渲染通知条 -->
  <PwaNotice v-if="route.meta.bare" fixed />
</template>
