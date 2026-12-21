import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { api, refreshSession } from './client.js'
import { ApiError } from './response.js'
import { useAuthStore } from '../stores/auth.js'
import { AUTH_STORAGE_KEY } from '../utils/authSession.js'

class FakeBroadcastChannel {
  constructor(name) { this.name = name; this.onmessage = null; this.messages = [] }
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
  return { addEventListener() {}, removeEventListener() {} }
}

function resJson(status, data, headers) {
  const text = JSON.stringify(data)
  const res = {
    status,
    ok: status >= 200 && status < 300,
    json: async () => JSON.parse(text),
    text: async () => text,
    blob: async () => new Blob([text], { type: 'application/json' }),
    clone: () => ({ json: async () => JSON.parse(text) })
  }
  if (headers !== undefined) {
    const lower = Object.fromEntries(Object.entries(headers).map(([k, v]) => [k.toLowerCase(), String(v)]))
    res.headers = { get: (k) => lower[String(k).toLowerCase()] ?? null }
  }
  return res
}

function resText(status, text) {
  return {
    status,
    ok: status >= 200 && status < 300,
    json: async () => JSON.parse(text),
    text: async () => text,
    blob: async () => new Blob([text], { type: 'text/html' })
  }
}

let currentStore = null

function fresh(handler) {
  globalThis.localStorage = makeLocalStorage()
  globalThis.window = makeWindow()
  globalThis.document = { visibilityState: 'visible', addEventListener() {} }
  globalThis.BroadcastChannel = FakeBroadcastChannel
  setActivePinia(createPinia())
  currentStore = useAuthStore()
  const calls = []
  globalThis.fetch = async (url, init = {}) => {
    calls.push({ url: String(url), init })
    return handler(String(url), init, calls.length)
  }
  return { store: currentStore, calls }
}

const loginOk = () => resJson(200, {
  status: 'ok',
  errorCode: 0,
  data: { user_id: 'u1', is_admin: false }
})

afterEach(() => {
  if (currentStore) {
    currentStore.clearSession({ broadcast: false })
    currentStore = null
  }
})

test('api.get: 成功统一格式解包 data', async () => {
  fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { id: 'a' } }))
  assert.deepEqual(await api.get('/api/x'), { id: 'a' })
})

test('api.get: 统一 404 中文 errMsg 原样展示', async () => {
  fresh(() => resJson(404, { status: 'error', errorCode: 404, errMsg: '文档不存在' }))
  await assert.rejects(
    () => api.get('/api/documents/nope'),
    (err) => err instanceof ApiError && err.code === 404 && err.message === '文档不存在'
  )
})

test('api.delete: 旧 {error} 404 不再当成功数据返回', async () => {
  const { calls } = fresh(() => resJson(404, { error: 'document not found' }))
  await assert.rejects(
    () => api.delete('/api/documents/nope'),
    (err) => err instanceof ApiError && err.code === 404 && err.message === '请求的内容不存在'
  )
  assert.equal(calls[0].init.method, 'DELETE')
})

test('api.get: 502 HTML 走中文兜底，不抛 SyntaxError', async () => {
  fresh(() => resText(502, '<html>Bad Gateway</html>'))
  await assert.rejects(
    () => api.get('/api/x'),
    (err) => err instanceof ApiError && err.code === 502 && err.message === '服务暂时不可用，请稍后重试'
  )
})

test('api.get: fetch 网络错误归一为 ApiError network', async () => {
  fresh(() => { throw new TypeError('Failed to fetch') })
  await assert.rejects(
    () => api.get('/api/x'),
    (err) => err instanceof ApiError &&
      err.code === 0 &&
      err.kind === 'network' &&
      err.message === '网络连接失败，请检查网络后重试'
  )
})

test('api.get: fetch AbortError 原样透传', async () => {
  const abort = new Error('The operation was aborted')
  abort.name = 'AbortError'
  fresh(() => { throw abort })
  await assert.rejects(() => api.get('/api/x'), (err) => err === abort)
})

test('api.get: 非 2xx 读体中 AbortError 原样透传（不被读体降级吞掉）', async () => {
  const abort = new Error('The operation was aborted')
  abort.name = 'AbortError'
  fresh(() => ({
    status: 500,
    ok: false,
    text: async () => { throw abort },
    json: async () => ({})
  }))
  await assert.rejects(() => api.get('/api/x'), (err) => err === abort)
})

test('api.get: 200 非 JSON 归一为 parse ApiError', async () => {
  fresh(() => ({
    status: 200,
    ok: true,
    json: async () => { throw new SyntaxError('Unexpected token <') },
    text: async () => '<html>oops</html>'
  }))
  await assert.rejects(
    () => api.get('/api/x'),
    (err) => err instanceof ApiError && err.kind === 'parse' && err.message === '服务响应异常，请稍后重试'
  )
})

test('api.postBlob: 非 2xx JSON 错误归一为 ApiError', async () => {
  fresh(() => resJson(500, { status: 'error', errorCode: 500, errMsg: '语音合成失败' }))
  await assert.rejects(
    () => api.postBlob('/api/voice/tts', { text: 'hi' }),
    (err) => err instanceof ApiError && err.message === '语音合成失败'
  )
})

test('api.blob: 404 错误归一为 ApiError（不当 Blob 返回）', async () => {
  fresh(() => resJson(404, { error: 'not found' }))
  await assert.rejects(
    () => api.blob('/api/images/x'),
    (err) => err instanceof ApiError && err.code === 404
  )
})

test('api.stream: 前置 413 读取 body 并走状态码兜底', async () => {
  fresh(() => resJson(413, { errMsg: 'invalid request' }))
  await assert.rejects(
    () => api.stream('/api/chat', {}, undefined),
    (err) => err instanceof ApiError &&
      err.code === 413 &&
      err.message === '请求内容过大，请稍后重试'
  )
})

test('api.get: 受保护接口 401 抛 AuthError 并清会话、标记失效', async () => {
  const { store } = fresh((url) => {
    if (url.includes('/api/auth/login')) return loginOk()
    return resJson(401, { status: 'error', errorCode: 401, errMsg: 'token expired' })
  })
  assert.equal((await store.login('alice', 'password-123')).success, true)
  assert.equal(store.authenticated, true)
  await assert.rejects(
    () => api.get('/api/artifacts/1'),
    (err) => err.name === 'AuthError' && err.status === 401
  )
  assert.equal(store.authenticated, false)
  assert.equal(store.user, null)
  assert.equal(store.sessionExpired, true)
  assert.equal(globalThis.localStorage.getItem(AUTH_STORAGE_KEY), null)
})

test('api.post: skipAuthHandling 401 抛 AuthError 但不清会话', async () => {
  const { store } = fresh((url) => {
    if (url.includes('/api/auth/login')) return loginOk()
    return resJson(401, { status: 'error', errorCode: 401, errMsg: 'invalid token' })
  })
  assert.equal((await store.login('alice', 'password-123')).success, true)
  await assert.rejects(
    () => api.post('/api/auth/logout', {}, { skipAuthHandling: true }),
    (err) => err.name === 'AuthError' && err.status === 401
  )
  assert.equal(store.authenticated, true)
  assert.equal(store.sessionExpired, false)
})

test('api.post: 改密 401 显示旧密码不正确且不登出', async () => {
  const { store } = fresh((url) => {
    if (url.includes('/api/auth/login')) return loginOk()
    return resJson(401, { status: 'error', errorCode: 401, errMsg: 'invalid old password' })
  })
  assert.equal((await store.login('alice', 'password-123')).success, true)
  await assert.rejects(
    () => api.post('/api/auth/change-password', { old_password: 'bad', new_password: 'password-456' }),
    (err) => err instanceof ApiError &&
      err.status === 401 &&
      err.message === '旧密码不正确'
  )
  assert.equal(store.authenticated, true)
  assert.equal(store.sessionExpired, false)
})

test('auth.login: 401 / 429 / 500 / 网络错误文案', async () => {
  const cases = [
    [() => resJson(401, { errMsg: 'invalid credentials' }), '用户名或密码错误'],
    [() => resJson(429, { errMsg: 'too many attempts, try again later' }), '操作太频繁，请稍后再试'],
    [() => resJson(500, { errMsg: 'login failed' }), '服务暂时不可用，请稍后重试'],
    [() => { throw new TypeError('Failed to fetch') }, '网络连接失败，请检查网络后重试']
  ]
  for (const [handler, message] of cases) {
    const { store } = fresh(handler)
    const res = await store.login('alice', 'password-123')
    assert.equal(res.success, false)
    assert.equal(res.message, message)
    currentStore.clearSession({ broadcast: false })
    currentStore = null
  }
})

test('auth.register: 403 / 409 / 400 / 429 文案映射', async () => {
  const cases = [
    [403, '注册已禁用或用户名不在允许列表'],
    [409, '用户名已存在'],
    [400, '密码需至少 10 个字符（最多 72 字节）'],
    [429, '操作太频繁，请稍后再试']
  ]
  for (const [status, message] of cases) {
    const { store } = fresh(() => resJson(status, { status: 'error', errorCode: status, errMsg: 'registration error' }))
    const res = await store.register('alice', 'password-123')
    assert.equal(res.success, false)
    assert.equal(res.message, message)
    currentStore.clearSession({ broadcast: false })
    currentStore = null
  }
})

test('api.publicGet: 404 中文 / 英文错误体都抛 ApiError', async () => {
  fresh(() => resJson(404, { status: 'error', errorCode: 404, errMsg: '分享链接无效' }))
  await assert.rejects(
    () => api.publicGet('/api/share/bad'),
    (err) => err instanceof ApiError && err.code === 404 && err.message === '分享链接无效'
  )
  fresh(() => resJson(404, { error: 'share not found' }))
  await assert.rejects(
    () => api.publicGet('/api/share/bad'),
    (err) => err instanceof ApiError && err.code === 404 && err.message === '请求的内容不存在'
  )
})

test('api.publicGet: 401 抛 AuthError 但不清已登录会话', async () => {
  const { store } = fresh((url) => {
    if (url.includes('/api/auth/login')) return loginOk()
    return resJson(401, { status: 'error', errorCode: 401, errMsg: 'unauthorized' })
  })
  assert.equal((await store.login('alice', 'password-123')).success, true)
  await assert.rejects(
    () => api.publicGet('/api/share/bad'),
    (err) => err.name === 'AuthError' && err.status === 401
  )
  assert.equal(store.authenticated, true)
  assert.equal(store.sessionExpired, false)
})

test('api.get: 非 2xx 读体抛普通错误时降级到状态码文案', async () => {
  fresh(() => ({
    status: 500,
    ok: false,
    text: async () => { throw new Error('stream failed') },
    json: async () => ({})
  }))
  await assert.rejects(
    () => api.get('/api/x'),
    (err) => err instanceof ApiError &&
      err.code === 500 &&
      err.message === '服务暂时不可用，请稍后重试'
  )
})

const EXPECTED_CLIENT_HEADERS = {
  'X-API-Version': '1',
  'X-Client-Platform': 'web',
  'X-Client-Version': 'dev'
}

function assertCommonHeaders(headers, label) {
  for (const [k, v] of Object.entries(EXPECTED_CLIENT_HEADERS)) {
    assert.equal(headers[k], v, `${label} 缺头 ${k}`)
  }
}

test('api: 全方法注入通参头且自定义头覆盖不了；publicGet 不带头', async () => {
  const { calls } = fresh((url) => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '1' }))
  assert.deepEqual(await api.get('/api/m-get'), { ok: true })
  assert.deepEqual(await api.post('/api/m-post', { a: 1 }), { ok: true })
  assert.deepEqual(await api.postRaw('/api/m-raw', 'hello'), { ok: true })
  assert.deepEqual(await api.patch('/api/m-patch', { a: 1 }), { ok: true })
  assert.deepEqual(await api.delete('/api/m-delete'), { ok: true })
  assert.deepEqual(await api.upload('/api/m-upload', 'file-content'), { ok: true })
  assert.ok((await api.blob('/api/m-blob')) instanceof Blob)
  assert.ok((await api.postBlob('/api/m-pblob', { text: 'hi' })) instanceof Blob)
  assert.equal((await api.stream('/api/m-stream', { message: 'hi' })).status, 200)
  assert.equal((await api.streamGet('/api/m-sget')).status, 200)
  await api.post('/api/m-custom', { a: 1 }, { headers: { 'X-API-Version': '999', 'X-Custom': '1' } })

  for (const call of calls) {
    assert.ok(call.url.startsWith('/api/m-'))
    assertCommonHeaders(call.init.headers || {}, call.url)
    assert.equal(call.init.credentials, 'same-origin')
  }
  const byPath = (p) => calls.find((c) => c.url === p)
  assert.equal(byPath('/api/m-post').init.headers['Content-Type'], 'application/json')
  assert.equal(byPath('/api/m-raw').init.headers['Content-Type'], 'text/plain')
  assert.equal(byPath('/api/m-sget').init.headers.Accept, 'text/event-stream')
  assert.equal(byPath('/api/m-sget').init.method, undefined)
  assert.equal(byPath('/api/m-custom').init.headers['X-API-Version'], '1')
  assert.equal(byPath('/api/m-custom').init.headers['X-Custom'], '1')

  const pubCalls = []
  globalThis.fetch = async (url, init = {}) => {
    pubCalls.push({ url: String(url), init })
    return resJson(200, { status: 'ok', errorCode: 0, data: { page: 1 } })
  }
  assert.deepEqual(await api.publicGet('/api/share/tok'), { page: 1 })
  assert.equal(pubCalls.length, 1)
  assert.equal(pubCalls[0].init.headers, undefined)
})

test('api: 426 所有请求路径抛 ApiError(426, errMsg)，非 JSON 回退固定文案', async () => {
  const errMsg = '客户端版本过旧，请刷新页面或更新客户端'
  fresh(() => resJson(426, { status: 'error', errorCode: 426, errMsg }, { 'X-API-Version': '1' }))
  const calls = [
    ['get', () => api.get('/api/x')],
    ['post', () => api.post('/api/x', {})],
    ['blob', () => api.blob('/api/images/x/file')],
    ['stream', () => api.stream('/api/chat', { message: 'hi' })],
    ['streamGet', () => api.streamGet('/api/chat/stream')]
  ]
  for (const [name, fn] of calls) {
    await assert.rejects(fn, (err) => {
      assert.equal(err.name, 'ApiError', name)
      assert.equal(err.code, 426, name)
      assert.equal(err.message, errMsg, name)
      return true
    })
  }

  fresh(() => ({
    status: 426,
    ok: false,
    headers: { get: () => '1' },
    clone: () => ({ json: async () => { throw new SyntaxError('not json') } }),
    text: async () => '<html>not json</html>'
  }))
  await assert.rejects(() => api.get('/api/x'), (err) => {
    assert.equal(err.name, 'ApiError')
    assert.equal(err.code, 426)
    assert.equal(err.message, '客户端版本不兼容，请刷新页面或更新客户端')
    return true
  })
})

test('api: 响应 X-API-Version 低于本地拒绝；缺失/较新/非数字/无 headers 容错', async () => {
  fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '0' }))
  await assert.rejects(() => api.get('/api/x'), (err) => {
    assert.equal(err.name, 'ApiError')
    assert.equal(err.code, 0)
    assert.equal(err.message, '服务端版本过旧，请稍后重试')
    return true
  })

  fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '1' }))
  assert.deepEqual(await api.get('/api/x'), { ok: true })

  fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '2' }))
  assert.deepEqual(await api.get('/api/x'), { ok: true })

  fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': 'abc' }))
  assert.deepEqual(await api.get('/api/x'), { ok: true })

  fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }))
  assert.deepEqual(await api.get('/api/x'), { ok: true })
})

test('refreshSession: 带通参头与 legacy Authorization；200+旧版本拒绝；401 优先原样返回', async () => {
  let { calls } = fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '1' }))
  const res = await refreshSession('old-token')
  assert.equal(res.status, 200)
  let headers = calls[0].init.headers
  assert.equal(headers.Authorization, 'Bearer old-token')
  assert.equal(headers['Content-Type'], 'application/json')
  assert.equal(headers.Accept, 'application/json')
  assertCommonHeaders(headers, 'refreshSession')

  ;({ calls } = fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '1' })))
  await refreshSession()
  assert.equal(calls[0].init.headers.Authorization, undefined)

  fresh(() => resJson(200, { status: 'ok', errorCode: 0, data: { ok: true } }, { 'X-API-Version': '0' }))
  await assert.rejects(() => refreshSession(), (err) => {
    assert.equal(err.name, 'ApiError')
    assert.equal(err.code, 0)
    assert.equal(err.message, '服务端版本过旧，请稍后重试')
    return true
  })

  fresh(() => resJson(401, { status: 'error', errorCode: 401, errMsg: 'unauthorized' }, { 'X-API-Version': '0' }))
  const unauthorized = await refreshSession()
  assert.equal(unauthorized.status, 401)
})
