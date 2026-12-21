import { useAuthStore } from '../stores/auth.js'
import { shouldMarkSessionExpired } from '../utils/authSession.js'
import { ApiError, AuthError, parseApiError, readJson, unwrap } from './response.js'
import { clientHeaders, isServerTooOld, SERVER_TOO_OLD_MESSAGE } from './clientMeta.js'

const BASE = import.meta.env?.VITE_API_BASE || ''

function credentialFallback(path, status) {
  const p = String(path || '').split('?')[0]
  if (status === 401) {
    if (p === '/api/auth/login') return '用户名或密码错误'
    if (p === '/api/auth/change-password') return '旧密码不正确'
  }
  return ''
}

// 读错误体：AbortError 原样透传（用户停止/看门狗 abort 不能被降级成 ApiError），
// 其它读体失败只记录日志并按空 body 走状态码文案。
async function readErrorText(res) {
  if (typeof res?.text !== 'function') return ''
  try {
    return await res.text()
  } catch (e) {
    if (e?.name === 'AbortError') throw e
    console.warn('[api] read error body failed', e)
    return ''
  }
}

async function errorMessage(res, fallback) {
  try {
    const cloned = typeof res.clone === 'function' ? res.clone() : res
    const data = await cloned.json()
    if (data && typeof data.errMsg === 'string' && data.errMsg) return data.errMsg
  } catch (e) {
    // 非 JSON 错误体（nginx/代理页等）：回退固定可读文案
  }
  return fallback
}

async function request(path, options = {}) {
  const auth = useAuthStore()
  const { headers: _h, skipAuthHandling, skipClientMeta, ...rest } = options
  const headers = skipClientMeta ? _h : { ..._h, ...clientHeaders() }

  // 凭据在 HttpOnly Cookie 里，由浏览器同源自动携带；前端不再碰 token。
  let res
  try {
    res = await fetch(BASE + path, {
      credentials: 'same-origin',
      ...rest,
      ...(headers ? { headers } : {})
    })
  } catch (err) {
    if (err?.name === 'AbortError') throw err
    throw new ApiError(0, '网络连接失败，请检查网络后重试', 'network')
  }

  if (res.status === 401) {
    if (shouldMarkSessionExpired(path)) {
      if (!skipAuthHandling) auth.handleUnauthorized(path)
      throw new AuthError('未登录或 token 已过期', res.status)
    }
    // 登录/注册/改密 401 不是会话失效（如旧密码错误），按业务错误抛，不登出
    const text = await readErrorText(res)
    throw parseApiError(res.status, text, credentialFallback(path, res.status))
  }

  if (res.status === 426) {
    throw new ApiError(426, await errorMessage(res, '客户端版本不兼容，请刷新页面或更新客户端'))
  }
  if (isServerTooOld(res.headers)) {
    throw new ApiError(0, SERVER_TOO_OLD_MESSAGE)
  }
  if (!res.ok) {
    const text = await readErrorText(res)
    throw parseApiError(res.status, text)
  }

  return res
}

// refreshSession 用于启动时迁移旧 localStorage token / 探测 Cookie 会话：
// 不走统一 401 处理，让 auth store 自己决定保留/清理存储与是否提示失效。
// 401 优先原样返回（即使响应头版本低）；非 401 才做服务端版本自检。
export function refreshSession(legacyToken = null) {
  const headers = { 'Content-Type': 'application/json', Accept: 'application/json', ...clientHeaders() }
  if (legacyToken) {
    headers['Authorization'] = `Bearer ${legacyToken}`
  }
  return fetch(BASE + '/api/auth/refresh', {
    method: 'POST',
    credentials: 'same-origin',
    headers,
    body: '{}'
  }).then((res) => {
    if (res.status === 401) return res
    if (isServerTooOld(res.headers)) {
      throw new ApiError(0, SERVER_TOO_OLD_MESSAGE)
    }
    return res
  })
}

export const api = {
  get: (path) => request(path).then(readJson).then(unwrap),
  post: (path, body, requestOptions = {}) => request(path, {
    ...requestOptions,
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...(requestOptions.headers || {}) },
    body: JSON.stringify(body)
  }).then(readJson).then(unwrap),
  postRaw: (path, body, contentType = 'text/plain') => request(path, {
    method: 'POST',
    headers: { 'Content-Type': contentType },
    body
  }).then(readJson).then(unwrap),
  // multipart 上传：不设 Content-Type，边界交给浏览器
  upload: (path, file) => {
    const form = new FormData()
    form.append('file', file)
    return request(path, { method: 'POST', body: form }).then(readJson).then(unwrap)
  },
  // 取二进制（图床私有读要 Bearer，不能直接给 <img src>）
  blob: (path) => request(path).then(r => r.blob()),
  // POST 取二进制（语音 TTS）：非 2xx 已由 request 归一成 ApiError
  postBlob: (path, body) => request(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body)
  }).then(r => r.blob()),
  patch: (path, body) => request(path, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body)
  }).then(readJson).then(unwrap),
  delete: (path) => request(path, { method: 'DELETE' }).then(readJson).then(unwrap),
  stream: (path, body, signal) => request(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
    signal
  }),
  // 续传：GET 也走 Cookie 认证（用 fetch 而不是 EventSource，才能带 header）
  streamGet: (path, signal) => request(path, {
    headers: { Accept: 'text/event-stream' },
    signal
  }),
  publicGet: (path) => request(path, { skipAuthHandling: true, skipClientMeta: true }).then(readJson).then(unwrap)
}
