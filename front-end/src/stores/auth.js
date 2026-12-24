import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, refreshSession } from '../api/client.js'
import { errorMessage } from '../api/response.js'
import { getDeviceId } from '../utils/deviceId.js'
import {
  AUTH_STORAGE_KEY,
  AUTH_CHANNEL_NAME,
  AUTH_LOGGED_OUT_KEY,
  parseStoredAuth,
  serializeAuthUser,
  shouldMarkSessionExpired,
  shouldMigrateLegacyToken,
  classifyRefreshResult
} from '../utils/authSession.js'

const AUTH_ADMIN_KEY = 'xhanhelper_is_admin'

// 心跳间隔：每 30 分钟续期一次（token TTL=2880min，不需要频繁刷新）
const HEARTBEAT_INTERVAL = 30 * 60 * 1000
// 回前台校验节流：被踢后不必等到下一次心跳
const FOREGROUND_CHECK_INTERVAL = 5 * 60 * 1000

export const useAuthStore = defineStore('auth', () => {
  const user = ref(null)
  // 管理员标记独立于 user：仅 Cookie 恢复 / 本地单用户时 user 可能为 null。
  const isAdmin = ref(false)
  // 凭据在 HttpOnly Cookie 里，JS 看不到 token；authenticated 只是「当前页认为已登录」的 UI 状态。
  const authenticated = ref(false)
  const loading = ref(false)
  // 被动失效（401）标记：登录页据此提示，手动退出不置位
  const sessionExpired = ref(false)

  let restored = false
  let restorePromise = null
  let heartbeatTimer = null
  let lastForegroundCheck = 0
  let isLoggingOut = false

  function markSessionExpired() {
    sessionExpired.value = true
  }

  // ---- localStorage（只存非敏感 user，绝不存 token）----

  function readStored() {
    if (typeof localStorage === 'undefined') return { token: null, user: null }
    try {
      return parseStoredAuth(localStorage.getItem(AUTH_STORAGE_KEY))
    } catch (e) {
      console.error('[auth] failed to read auth storage', e)
      return { token: null, user: null }
    }
  }

  function persistUser() {
    if (typeof localStorage === 'undefined') return
    try {
      localStorage.setItem(AUTH_STORAGE_KEY, serializeAuthUser(user.value))
    } catch (e) {
      console.error('[auth] failed to save auth storage', e)
    }
  }

  function clearStorage() {
    if (typeof localStorage === 'undefined') return
    try {
      localStorage.removeItem(AUTH_STORAGE_KEY)
    } catch (e) {
      console.error('[auth] failed to clear auth storage', e)
    }
  }

  function readStoredIsAdmin() {
    if (typeof localStorage === 'undefined') return false
    try {
      const raw = localStorage.getItem(AUTH_ADMIN_KEY)
      if (raw === '1') return true
      if (raw === '0') return false
      return readStored().user?.isAdmin === true
    } catch (e) {
      console.error('[auth] failed to read admin flag', e)
      return false
    }
  }

  function setAdminFlag(flag) {
    const next = flag === true
    isAdmin.value = next
    if (typeof localStorage === 'undefined') return
    try {
      localStorage.setItem(AUTH_ADMIN_KEY, next ? '1' : '0')
    } catch (e) {
      console.error('[auth] failed to save admin flag', e)
    }
  }

  function clearAdminFlag() {
    isAdmin.value = false
    if (typeof localStorage === 'undefined') return
    try {
      localStorage.removeItem(AUTH_ADMIN_KEY)
    } catch (e) {
      console.error('[auth] failed to clear admin flag', e)
    }
  }

  // 登出请求失败时 HttpOnly Cookie 可能仍残留：显式留标记，直到下次手动登录成功前不再自动探测恢复。
  function setLoggedOutMarker() {
    if (typeof localStorage === 'undefined') return
    try {
      localStorage.setItem(AUTH_LOGGED_OUT_KEY, '1')
    } catch (e) {
      console.error('[auth] failed to set logged-out marker', e)
    }
  }

  function hasLoggedOutMarker() {
    if (typeof localStorage === 'undefined') return false
    try {
      return localStorage.getItem(AUTH_LOGGED_OUT_KEY) === '1'
    } catch (e) {
      console.error('[auth] failed to read logged-out marker', e)
      return false
    }
  }

  function clearLoggedOutMarker() {
    if (typeof localStorage === 'undefined') return
    try {
      localStorage.removeItem(AUTH_LOGGED_OUT_KEY)
    } catch (e) {
      console.error('[auth] failed to clear logged-out marker', e)
    }
  }

  // ---- 跨标签页登出/登录同步 ----

  function handleRemoteLogout() {
    clearLocalState()
    restored = false
  }

  let authChannel = null
  if (typeof BroadcastChannel !== 'undefined') {
    try {
      authChannel = new BroadcastChannel(AUTH_CHANNEL_NAME)
      authChannel.onmessage = (e) => {
        if (e.data?.type === 'logout') handleRemoteLogout()
      }
    } catch (e) {
      console.error('[auth] BroadcastChannel unavailable', e)
    }
  }

  function notifyLogout() {
    try {
      authChannel?.postMessage({ type: 'logout' })
    } catch (e) {
      console.error('[auth] failed to broadcast logout', e)
    }
  }

  function setupStorageListener() {
    if (typeof window === 'undefined') return
    window.addEventListener('storage', (e) => {
      if (e.key !== AUTH_STORAGE_KEY) return
      if (!e.newValue) {
        handleRemoteLogout()
        return
      }
      const stored = parseStoredAuth(e.newValue)
      if (!stored.user && !stored.token) return
      // 另一标签页重新登录：共享 Cookie 已更新，重新探测会话同步已登录态
      user.value = stored.user
      restored = false
      void restore()
    })
  }

  // ---- 心跳续期 ----

  function clearLocalState() {
    stopHeartbeat()
    user.value = null
    authenticated.value = false
    clearAdminFlag()
  }

  // 只清前端状态（不请求后端）；401 / 跨标签登出 / 主动登出共用。
  function clearSession({ broadcast = true } = {}) {
    const hadState = authenticated.value || !!user.value
    clearLocalState()
    clearStorage()
    restored = true
    if (broadcast && hadState) notifyLogout()
  }

  function handleUnauthorized(path) {
    if (!shouldMarkSessionExpired(path)) return
    const hadSession = authenticated.value || !!user.value
    if (!hadSession) return
    markSessionExpired()
    clearSession()
  }

  async function doHeartbeat() {
    if (!authenticated.value) return
    try {
      const res = await api.post('/api/auth/refresh', {})
      if (res && typeof res.is_admin === 'boolean') setAdminFlag(res.is_admin)
    } catch (err) {
      // 仅真正过期（401）时登出；网络抖动/500 忽略，下次心跳重试
      if (err.status === 401) {
        markSessionExpired()
        if (authenticated.value) clearSession()
      }
    }
  }

  // 切回前台时补一次校验（节流）：被踢后不用等到发消息才发现
  function checkSessionOnVisible() {
    if (typeof document === 'undefined' || document.visibilityState !== 'visible') return
    if (!authenticated.value) return
    const now = Date.now()
    if (now - lastForegroundCheck < FOREGROUND_CHECK_INTERVAL) return
    lastForegroundCheck = now
    doHeartbeat()
  }

  function startHeartbeat() {
    stopHeartbeat()
    if (!authenticated.value) return
    // 不在恢复/登录过程中立即调用 api，等第一次 interval 触发
    heartbeatTimer = setInterval(doHeartbeat, HEARTBEAT_INTERVAL)
  }

  function stopHeartbeat() {
    if (heartbeatTimer) {
      clearInterval(heartbeatTimer)
      heartbeatTimer = null
    }
  }

  // ---- 会话恢复（启动 / 路由守卫）----

  async function doRestore() {
    const stored = readStored()
    const legacyToken = shouldMigrateLegacyToken(stored) ? stored.token : null
    const hadSession = !!stored.token || !!stored.user
    if (!legacyToken && hasLoggedOutMarker()) {
      // 上次主动登出请求失败（Cookie 可能还在），不能在用户手动登录前自动恢复
      clearLocalState()
      clearStorage()
      restored = true
      return false
    }
    isAdmin.value = readStoredIsAdmin()
    let kind = 'ok'
    try {
      const res = await refreshSession(legacyToken)
      if (res.status === 401) kind = 'unauthorized'
      else if (!res.ok) kind = 'server-error'
      else {
        try {
          const body = await res.clone().json()
          const flag = body?.data?.is_admin
          if (typeof flag === 'boolean') setAdminFlag(flag)
        } catch (e) {
          console.error('[auth] failed to parse refresh is_admin', e)
        }
      }
    } catch (e) {
      if (e?.name === 'ApiError') {
        // 服务端明确拒绝（服务端版本过旧等）：按服务错误处理，不误判成断网重试
        console.error('[auth] session restore rejected', e)
        kind = 'server-error'
      } else {
        // 网络抖动不把人踢下线；保留旧存储，下次再试
        console.error('[auth] session restore network error', e)
        kind = 'network-error'
      }
    }
    const decision = classifyRefreshResult(kind, hadSession)
    if (decision.clearSession) {
      if (decision.markExpired) markSessionExpired()
      clearSession({ broadcast: false })
      return false
    }
    if (kind === 'server-error') {
      console.error('[auth] session restore failed: server error')
    }
    if (stored.user && decision.authenticated) user.value = stored.user
    authenticated.value = decision.authenticated
    if (!decision.retry) restored = true
    if (decision.authenticated) {
      lastForegroundCheck = Date.now()
      if (kind === 'ok') clearLoggedOutMarker()
      if (kind === 'ok' && legacyToken) {
        // 旧 localStorage token 迁移成功：服务端已下发 Cookie，剥离本地 token
        if (stored.user) persistUser()
        else clearStorage()
      }
      startHeartbeat()
    }
    return decision.authenticated
  }

  // restored 之前允许重试（网络错误 retry）；并发调用共享同一个 promise。
  function restore() {
    if (restored) return Promise.resolve(authenticated.value)
    if (!restorePromise) {
      restorePromise = doRestore().finally(() => {
        restorePromise = null
      })
    }
    return restorePromise
  }

  function hasCachedSession() {
    if (authenticated.value || user.value) return true
    const stored = readStored()
    return !!(stored.token || stored.user)
  }

  // ---- API ----

  function applyLoggedIn(userInfo) {
    clearLoggedOutMarker()
    user.value = userInfo
    setAdminFlag(userInfo?.isAdmin === true)
    authenticated.value = true
    restored = true
    sessionExpired.value = false
    lastForegroundCheck = Date.now()
    persistUser()
    startHeartbeat()
  }

  async function login(username, password) {
    loading.value = true
    try {
      const res = await api.post('/api/auth/login', { username, password, device_id: getDeviceId() })
      // 响应里仍带 token 给原生客户端；Web 端忽略它，凭据只走 Set-Cookie。
      applyLoggedIn({ id: res.user_id, username, isAdmin: !!res.is_admin })
      return { success: true }
    } catch (err) {
      let message = '登录失败'
      if (err.status === 401) {
        message = '用户名或密码错误'
      } else {
        message = errorMessage(err, '登录失败')
      }
      return { success: false, message }
    } finally {
      loading.value = false
    }
  }

  async function register(username, password) {
    loading.value = true
    try {
      const res = await api.post('/api/auth/register', { username, password, device_id: getDeviceId() })
      applyLoggedIn({ id: res.user_id, username, isAdmin: !!res.is_admin })
      return { success: true }
    } catch (err) {
      let message = '注册失败'
      if (err.status === 403) {
        message = '注册已禁用或用户名不在允许列表'
      } else if (err.status === 409) {
        message = '用户名已存在'
      } else if (err.status === 400) {
        message = '密码需至少 10 个字符（最多 72 字节）'
      } else {
        message = errorMessage(err, '注册失败')
      }
      return { success: false, message }
    } finally {
      loading.value = false
    }
  }

  async function logout() {
    if (isLoggingOut) return
    isLoggingOut = true
    stopHeartbeat()
    let failed = false
    try {
      await api.post('/api/auth/logout', {}, { skipAuthHandling: true })
    } catch (e) {
      // Cookie 可能仍留在浏览器里：前端状态照样清掉，并留标记阻止刷新后自动恢复
      failed = true
      console.error('[auth] logout request failed', e)
    } finally {
      if (failed) setLoggedOutMarker()
      else clearLoggedOutMarker()
      clearSession()
      isLoggingOut = false
    }
  }

  // ---- 页面卸载时停止心跳 ----
  if (typeof window !== 'undefined') {
    window.addEventListener('beforeunload', stopHeartbeat)
    setupStorageListener()
  }
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', checkSessionOnVisible)
  }

  return {
    user,
    isAdmin,
    authenticated,
    loading,
    sessionExpired,
    markSessionExpired,
    handleUnauthorized,
    clearSession,
    hasCachedSession,
    login,
    register,
    logout,
    restore
  }
})
