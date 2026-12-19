import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '@/stores/auth'

const routes = [
  {
    path: '/login',
    name: 'Login',
    component: () => import('@/views/LoginView.vue'),
    meta: { bare: true }
  },
  {
    path: '/chat',
    name: 'Chat',
    component: () => import('@/views/ChatView.vue')
  },
  {
    path: '/chat/:id',
    name: 'ChatWithId',
    component: () => import('@/views/ChatView.vue')
  },
  {
    path: '/memories',
    name: 'Memories',
    component: () => import('@/views/MemoryView.vue'),
    meta: { backToChat: true, hideTabs: true, contentHeader: true }
  },
  {
    path: '/event-threads',
    name: 'EventThreads',
    component: () => import('@/views/EventView.vue'),
    meta: { backToChat: true, hideTabs: true, contentHeader: true }
  },
  {
    path: '/bills',
    name: 'Bills',
    component: () => import('@/views/BillsView.vue'),
    meta: { backToChat: true, hideTabs: true, contentHeader: true }
  },
  {
    path: '/agents',
    name: 'Agents',
    component: () => import('@/views/AgentView.vue'),
    meta: { backToChat: true, hideTabs: true, contentHeader: true }
  },
  {
    path: '/prompts',
    name: 'Prompts',
    component: () => import('@/views/PromptView.vue'),
    meta: { backToChat: true, hideTabs: true, contentHeader: true }
  },
  {
    path: '/documents',
    name: 'Documents',
    component: () => import('@/views/DocumentsView.vue'),
    meta: { topLevel: true, backToChat: true, contentHeader: true }
  },
  {
    path: '/documents/:id',
    name: 'DocumentRead',
    component: () => import('@/views/DocumentReadView.vue'),
    meta: { hideTabs: true }
  },
  {
    path: '/artifacts',
    name: 'Artifacts',
    component: () => import('@/views/ArtifactsView.vue'),
    meta: { topLevel: true, backToChat: true, contentHeader: true }
  },
  {
    path: '/artifacts/:id',
    name: 'ArtifactDetail',
    component: () => import('@/views/ArtifactDetailView.vue')
  },
  {
    path: '/images',
    name: 'Images',
    component: () => import('@/views/ImagesView.vue'),
    meta: { hideTabs: true, backToChat: true }
  },
  {
    path: '/settings',
    name: 'Settings',
    component: () => import('@/views/SettingsView.vue'),
    // 二级页：返回上一页（/me 或聊天），不硬跳聊天
    meta: { hideTabs: true, contentHeader: true }
  },
  {
    path: '/me',
    name: 'Me',
    component: () => import('@/views/MeView.vue'),
    meta: { topLevel: true, backToChat: true, contentHeader: true }
  },
  {
    path: '/admin',
    name: 'Admin',
    component: () => import('@/views/AdminView.vue'),
    meta: { backToChat: true, adminOnly: true }
  },
  {
    path: '/admin/users',
    name: 'AdminUsers',
    component: () => import('@/views/AdminUsersView.vue'),
    meta: { backToChat: true, adminOnly: true }
  },
  {
    path: '/admin/message-debug/:id',
    name: 'MessageDebug',
    component: () => import('@/views/MessageDebugView.vue'),
    // 不挂 adminOnly：数据由后端 AdminMiddleware 兜底。前端在这里拦会在 isAdmin 缓存过期时
    // 把管理员静默弹回 /chat（看着像"跳进新会话"），非管理员也只该看到 403 报错而不是被传送。
    meta: {}
  },
  {
    path: '/s/messages/:token',
    name: 'SharedMessages',
    component: () => import('@/views/SharedMessagesView.vue'),
    meta: { bare: true }
  },
  {
    path: '/s/:token',
    name: 'SharedDocument',
    component: () => import('@/views/SharedDocumentView.vue'),
    meta: { bare: true }
  },
  {
    path: '/',
    redirect: '/chat'
  }
]

const router = createRouter({
  history: createWebHistory(),
  routes
})

router.beforeEach(async (to, from, next) => {
  const auth = useAuthStore()
  // 公开分享页不碰认证
  if (to.path.startsWith('/s/')) return next()
  if (to.path === '/login') {
    // 只在本地有旧 token/缓存 user 时探测（避免每次进登录页都打一次 401）
    if (auth.hasCachedSession() && await auth.restore()) {
      return next('/chat')
    }
    return next()
  }
  // HttpOnly Cookie 认证：启动/进受保护页时向服务端确认一次会话
  if (!(await auth.restore())) {
    return next('/login')
  }
  if (to.meta.adminOnly && auth.user?.isAdmin === false) {
    // 数据仍由后端 AdminMiddleware 兜底，这里只是别让非管理员点进空的管理页。
    // 只在明确知道「不是管理员」时拦：macOS WebView 现在只种 Cookie 不带 user 信息，
    // 旧版 localStorage 也可能没有 isAdmin 字段，两者都放行（拦了会把内嵌调试页一起挡掉）。
    next('/chat')
  } else {
    next()
  }
})

export default router
