import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { useAuthStore } from './auth.js'
import { AUTH_LOGGED_OUT_KEY, AUTH_STORAGE_KEY } from '../utils/authSession.js'

class FakeBroadcastChannel {
  static instances = []
  constructor(name) {
    this.name = name
    this.onmessage = null
    this.messages = []
    FakeBroadcastChannel.instances.push(this)
  }
  postMessage(msg) { this.messages.push(msg) }
}

function makeLocalStorage(seed = {}) {
  const map = new Map(Object.entries(seed))
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    clear: () => map.clear()
  }
}

function makeWindow() {
  const listeners = new Map()
  return {
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, [])
      listeners.get(type).push(fn)
    },
    dispatch(type, event) {
      for (const fn of listeners.get(type) || []) fn(event)
    }
  }
}

function headerBag(map = {}) {
  const lower = Object.fromEntries(Object.entries(map).map(([k, v]) => [k.toLowerCase(), String(v)]))
  return { get: (k) => lower[String(k).toLowerCase()] ?? null }
}

function resp(status, data = {}, headers = {}) {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: headerBag(headers),
    json: async () => data,
    text: async () => JSON.stringify(data),
    clone: () => ({ json: async () => data })
  }
}

function installFetch(handler) {
  const calls = []
  const fetchFn = async (url, init = {}) => {
    calls.push({ url: String(url), init })
    return handler(String(url), init, calls.length)
  }
  fetchFn.calls = calls
  globalThis.fetch = fetchFn
  return fetchFn
}

const loginBody = { status: 'ok', errorCode: 0, data: { user_id: 'u1', token: 'new-token', is_admin: false } }

let currentStore = null

function fresh(seed = {}) {
  globalThis.localStorage = makeLocalStorage(seed)
  globalThis.window = makeWindow()
  globalThis.document = { visibilityState: 'visible', addEventListener: () => {} }
  globalThis.BroadcastChannel = FakeBroadcastChannel
  FakeBroadcastChannel.instances = []
  setActivePinia(createPinia())
  currentStore = useAuthStore()
  return currentStore
}

afterEach(() => {
  if (currentStore) {
    currentStore.clearSession({ broadcast: false })
    currentStore = null
  }
})

test('store.restore：旧 localStorage token 迁移成功并剥离 token（清 loggedOut 标记）', async () => {
  const user = { id: 'u1', username: 'alice', isAdmin: false }
  const auth = fresh({
    [AUTH_STORAGE_KEY]: JSON.stringify({ token: 'old-token', user }),
    [AUTH_LOGGED_OUT_KEY]: '1'
  })
  const fetchFn = installFetch(() => resp(200, { status: 'ok', errorCode: 0, data: { ok: true } }))
  const ok = await auth.restore()
  assert.equal(ok, true)
  assert.equal(auth.authenticated, true)
  assert.equal(auth.user.username, 'alice')
  assert.equal(fetchFn.calls.length, 1)
  assert.match(fetchFn.calls[0].url, /\/api\/auth\/refresh$/)
  assert.equal(fetchFn.calls[0].init.method, 'POST')
  assert.equal(fetchFn.calls[0].init.credentials, 'same-origin')
  assert.equal(fetchFn.calls[0].init.headers.Authorization, 'Bearer old-token')
  const stored = JSON.parse(globalThis.localStorage.getItem(AUTH_STORAGE_KEY))
  assert.equal(stored.token, undefined)
  assert.equal(stored.user.username, 'alice')
  assert.equal(globalThis.localStorage.getItem(AUTH_LOGGED_OUT_KEY), null)
})

test('store.restore：401 清存储、清状态并打登录失效标记', async () => {
  const auth = fresh({
    [AUTH_STORAGE_KEY]: JSON.stringify({ token: 'expired', user: { id: 'u1', username: 'alice' } })
  })
  installFetch(() => resp(401))
  const ok = await auth.restore()
  assert.equal(ok, false)
  assert.equal(auth.authenticated, false)
  assert.equal(auth.user, null)
  assert.equal(auth.sessionExpired, true)
  assert.equal(globalThis.localStorage.getItem(AUTH_STORAGE_KEY), null)
})

test('store：change-password 401 不清会话，其他接口 401 清会话并标记失效', async () => {
  const user = { id: 'u1', username: 'alice' }
  const auth = fresh({ [AUTH_STORAGE_KEY]: JSON.stringify({ user }) })
  installFetch(() => resp(200, { status: 'ok', errorCode: 0, data: { ok: true } }))
  assert.equal(await auth.restore(), true)
  auth.handleUnauthorized('/api/auth/change-password')
  assert.equal(auth.authenticated, true)
  assert.equal(auth.sessionExpired, false)
  assert.equal(auth.user.username, 'alice')

  auth.handleUnauthorized('/api/chat')
  assert.equal(auth.authenticated, false)
  assert.equal(auth.sessionExpired, true)
  assert.equal(auth.user, null)
  assert.equal(globalThis.localStorage.getItem(AUTH_STORAGE_KEY), null)
})

test('store.logout：请求成功清状态/存储并广播，且不带 Authorization', async () => {
  const auth = fresh()
  const fetchFn = installFetch((url) => {
    if (url.includes('/api/auth/login')) return resp(200, loginBody)
    return resp(200, { status: 'ok', errorCode: 0, data: { ok: true } })
  })
  const loginRes = await auth.login('alice', 'password-123')
  assert.equal(loginRes.success, true)
  assert.equal(auth.authenticated, true)
  const channel = FakeBroadcastChannel.instances[0]
  fetchFn.calls.length = 0

  await auth.logout()
  assert.equal(auth.authenticated, false)
  assert.equal(auth.user, null)
  assert.equal(globalThis.localStorage.getItem(AUTH_STORAGE_KEY), null)
  assert.equal(globalThis.localStorage.getItem(AUTH_LOGGED_OUT_KEY), null)
  assert.equal(channel.messages.some((m) => m.type === 'logout'), true)
  assert.equal(fetchFn.calls.length, 1)
  assert.match(fetchFn.calls[0].url, /\/api\/auth\/logout$/)
  assert.equal(fetchFn.calls[0].init.credentials, 'same-origin')
  assert.equal(fetchFn.calls[0].init.headers.Authorization, undefined)
})

test('store.logout：请求失败留 logged-out 标记，restore 跳过 Cookie 探测，手动登录清标记', async () => {
  const auth = fresh()
  let failLogout = true
  const fetchFn = installFetch((url, init) => {
    if (url.includes('/api/auth/logout')) {
      if (failLogout) throw new TypeError('offline')
      return resp(200, { status: 'ok', errorCode: 0, data: { ok: true } })
    }
    if (url.includes('/api/auth/login')) return resp(200, loginBody)
    return resp(200, { status: 'ok', errorCode: 0, data: { ok: true } })
  })
  assert.equal((await auth.login('alice', 'password-123')).success, true)
  await auth.logout()
  assert.equal(auth.authenticated, false)
  assert.equal(globalThis.localStorage.getItem(AUTH_LOGGED_OUT_KEY), '1')

  // 模拟刷新页面：有残留 Cookie 也不自动登录，且根本不发 refresh 探测
  fetchFn.calls.length = 0
  setActivePinia(createPinia())
  const reloaded = useAuthStore()
  currentStore = reloaded
  const fetchAfterReload = installFetch((url) => {
    if (url.includes('/api/auth/login')) return resp(200, loginBody)
    return resp(200, { status: 'ok', errorCode: 0, data: { ok: true } })
  })
  assert.equal(await reloaded.restore(), false)
  assert.equal(reloaded.authenticated, false)
  assert.equal(fetchAfterReload.calls.length, 0)

  assert.equal((await reloaded.login('alice', 'password-123')).success, true)
  assert.equal(reloaded.authenticated, true)
  assert.equal(globalThis.localStorage.getItem(AUTH_LOGGED_OUT_KEY), null)
  assert.equal(globalThis.localStorage.getItem(AUTH_STORAGE_KEY)?.includes('new-token'), false)
})

test('store：跨标签页登出后，其他标签页重新登录可重新探测同步', async () => {
  const user = { id: 'u1', username: 'alice' }
  const auth = fresh({ [AUTH_STORAGE_KEY]: JSON.stringify({ user }) })
  installFetch(() => resp(200, { status: 'ok', errorCode: 0, data: { ok: true } }))
  assert.equal(await auth.restore(), true)
  const channel = FakeBroadcastChannel.instances[0]

  // 其他标签页登出：本地存储被移除 + 广播 logout
  globalThis.localStorage.removeItem(AUTH_STORAGE_KEY)
  channel.onmessage({ data: { type: 'logout' } })
  assert.equal(auth.authenticated, false)
  assert.equal(auth.user, null)

  // 其他标签页重新登录写入新 user：本页 storage 监听应重新探测 Cookie 并同步
  const bob = { id: 'u2', username: 'bob' }
  const newRaw = JSON.stringify({ user: bob })
  globalThis.localStorage.setItem(AUTH_STORAGE_KEY, newRaw)
  globalThis.window.dispatch('storage', { key: AUTH_STORAGE_KEY, newValue: newRaw })
  await new Promise((resolve) => setTimeout(resolve, 0))
  assert.equal(auth.authenticated, true)
  assert.equal(auth.user.username, 'bob')
})

test('store.restore：网络错误无缓存会话不置已登录且可重试，后续 401 不误标失效', async () => {
  const auth = fresh()
  let mode = 'network'
  const fetchFn = installFetch(() => {
    if (mode === 'network') throw new TypeError('offline')
    return resp(401)
  })
  assert.equal(await auth.restore(), false)
  assert.equal(auth.authenticated, false)
  assert.equal(auth.sessionExpired, false)
  assert.equal(fetchFn.calls.length, 1)

  // restored 未被置真：允许重试；401 时 hadSession=false 不应打「登录已失效」
  mode = '401'
  assert.equal(await auth.restore(), false)
  assert.equal(fetchFn.calls.length, 2)
  assert.equal(auth.authenticated, false)
  assert.equal(auth.sessionExpired, false)
})

test('store.restore：网络错误有缓存会话保持已登录，后续 401 仍标记失效', async () => {
  const user = { id: 'u1', username: 'alice' }
  const auth = fresh({ [AUTH_STORAGE_KEY]: JSON.stringify({ user }) })
  let mode = 'network'
  const fetchFn = installFetch(() => {
    if (mode === 'network') throw new TypeError('offline')
    return resp(401)
  })
  assert.equal(await auth.restore(), true)
  assert.equal(auth.authenticated, true)
  assert.equal(auth.user.username, 'alice')
  assert.equal(fetchFn.calls.length, 1)

  mode = '401'
  assert.equal(await auth.restore(), false)
  assert.equal(fetchFn.calls.length, 2)
  assert.equal(auth.authenticated, false)
  assert.equal(auth.sessionExpired, true)
})

test('store.restore：refresh 200 但响应版本过旧（X-API-Version: 0）归 server-error，保留缓存会话', async () => {
  const user = { id: 'u1', username: 'alice' }
  const auth = fresh({ [AUTH_STORAGE_KEY]: JSON.stringify({ user }) })
  const fetchFn = installFetch(() => resp(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '0' }))
  assert.equal(await auth.restore(), true)
  assert.equal(auth.authenticated, true)
  assert.equal(auth.user.username, 'alice')
  assert.equal(auth.sessionExpired, false)
  assert.equal(fetchFn.calls.length, 1)
  assert.equal(await auth.restore(), true)
  assert.equal(fetchFn.calls.length, 1)
})

test('store.restore：401 且响应版本低仍按 401 清会话标失效', async () => {
  const user = { id: 'u1', username: 'alice' }
  const auth = fresh({ [AUTH_STORAGE_KEY]: JSON.stringify({ user }) })
  const fetchFn = installFetch(() => resp(401, { status: 'error', errorCode: 401, errMsg: 'token expired' }, { 'X-API-Version': '0' }))
  assert.equal(await auth.restore(), false)
  assert.equal(auth.authenticated, false)
  assert.equal(auth.sessionExpired, true)
  assert.equal(globalThis.localStorage.getItem(AUTH_STORAGE_KEY), null)
  assert.equal(fetchFn.calls.length, 1)
})

test('store.isAdmin：登录写入、仅 Cookie 恢复从 refresh 响应读取、清会话清掉', async () => {
  const auth = fresh()
  installFetch((url) => {
    if (url.includes('/api/auth/login')) {
      return resp(200, { status: 'ok', errorCode: 0, data: { user_id: 'u1', token: 't', is_admin: true } })
    }
    return resp(200, { status: 'ok', errorCode: 0, data: { ok: true } })
  })
  assert.equal((await auth.login('admin', 'password-123')).success, true)
  assert.equal(auth.isAdmin, true)
  assert.equal(globalThis.localStorage.getItem('xhanhelper_is_admin'), '1')
  auth.clearSession({ broadcast: false })
  assert.equal(auth.isAdmin, false)
  assert.equal(globalThis.localStorage.getItem('xhanhelper_is_admin'), null)

  // 仅 Cookie 恢复：stored.user 为 null，也要从 refresh 响应拿到 is_admin
  const restored = fresh()
  installFetch(() => resp(200, { status: 'ok', errorCode: 0, data: { ok: true, is_admin: true } }))
  assert.equal(await restored.restore(), true)
  assert.equal(restored.user, null)
  assert.equal(restored.isAdmin, true)
})
