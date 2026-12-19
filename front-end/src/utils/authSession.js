export const AUTH_STORAGE_KEY = 'xhanhelper_auth'
export const AUTH_CHANNEL_NAME = 'xhanhelper_auth_channel'
export const AUTH_LOGGED_OUT_KEY = 'xhanhelper_auth_logged_out'

// 登录/注册/改密接口自身的 401 不是「会话过期」，不能清会话与打失效标记。
const CREDENTIAL_PATHS = ['/api/auth/login', '/api/auth/register', '/api/auth/change-password']

export function parseStoredAuth(raw) {
  if (!raw) return { token: null, user: null }
  try {
    const data = JSON.parse(raw)
    if (!data || typeof data !== 'object') return { token: null, user: null }
    return {
      token: typeof data.token === 'string' && data.token ? data.token : null,
      user: data.user && typeof data.user === 'object' ? data.user : null
    }
  } catch (e) {
    console.warn('[auth] failed to parse stored auth', e)
    return { token: null, user: null }
  }
}

export function serializeAuthUser(user) {
  return JSON.stringify({ user: user || null })
}

export function shouldMarkSessionExpired(path) {
  const p = String(path || '').split('?')[0]
  return !CREDENTIAL_PATHS.includes(p)
}

// 旧版 localStorage 可以带 token 迁移；新版只存非敏感 user。
export function shouldMigrateLegacyToken(stored) {
  return !!(stored && stored.token)
}

// 启动时 refresh 探测结果的决策：只有明确 401 才断言未登录并清存储；
// 网络错误/5xx 不能误登出（与心跳续期口径一致）：有缓存会话才保留已登录态，
// 全新访客无缓存会话时不把 authenticated 置真（否则之后的 401 会误标"登录已失效"）。
export function classifyRefreshResult(kind, hadSession) {
  if (kind === 'unauthorized') {
    return { authenticated: false, clearSession: true, markExpired: hadSession }
  }
  if (kind === 'network-error') {
    return { authenticated: hadSession, clearSession: false, markExpired: false, retry: true }
  }
  if (kind === 'server-error') {
    return { authenticated: hadSession, clearSession: false, markExpired: false }
  }
  return { authenticated: true, clearSession: false, markExpired: false }
}
