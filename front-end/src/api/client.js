import { useAuthStore } from '../stores/auth.js'
import { unwrap } from './response.js'

const BASE = import.meta.env?.VITE_API_BASE || ''

class AuthError extends Error {
  constructor(message, status = 401) {
    super(message)
    this.name = 'AuthError'
    this.status = status
  }
}

async function request(path, options = {}) {
  const auth = useAuthStore()
  const { headers: _h, skipAuthHandling, ...rest } = options
  const headers = { ..._h }

  // 凭据在 HttpOnly Cookie 里，由浏览器同源自动携带；前端不再碰 token。
  const res = await fetch(BASE + path, { credentials: 'same-origin', ...rest, headers })

  if (res.status === 401) {
    if (!skipAuthHandling) auth.handleUnauthorized(path)
    throw new AuthError('未登录或 token 已过期', res.status)
  }

  return res
}

// refreshSession 用于启动时迁移旧 localStorage token / 探测 Cookie 会话：
// 不走统一 401 处理，让 auth store 自己决定保留/清理存储与是否提示失效。
export function refreshSession(legacyToken = null) {
  const headers = { 'Content-Type': 'application/json', Accept: 'application/json' }
  if (legacyToken) {
    headers['Authorization'] = `Bearer ${legacyToken}`
  }
  return fetch(BASE + '/api/auth/refresh', {
    method: 'POST',
    credentials: 'same-origin',
    headers,
    body: '{}'
  })
}

export const api = {
  get: (path) => request(path).then(r => r.json()).then(unwrap),
  post: (path, body, requestOptions = {}) => request(path, {
    ...requestOptions,
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...(requestOptions.headers || {}) },
    body: JSON.stringify(body)
  }).then(r => r.json()).then(unwrap),
  postRaw: (path, body, contentType = 'text/plain') => request(path, {
    method: 'POST',
    headers: { 'Content-Type': contentType },
    body
  }).then(r => r.json()).then(unwrap),
  // multipart 上传：不设 Content-Type，边界交给浏览器
  upload: (path, file) => {
    const form = new FormData()
    form.append('file', file)
    return request(path, { method: 'POST', body: form }).then(r => r.json()).then(unwrap)
  },
  // 取二进制（图床私有读要 Bearer，不能直接给 <img src>）
  blob: (path) => request(path).then(r => r.blob()),
  // POST 取二进制（语音 TTS）：失败时把服务端错误 JSON 变成可读错误
  postBlob: (path, body) => request(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body)
  }).then(async (r) => {
    if (!r.ok) {
      let msg = `HTTP ${r.status}`
      try {
        const data = await r.json()
        // 后端统一包装是 {status, errorCode, errMsg, data}
        msg = data?.errMsg || data?.error || data?.message ||
          (data?.errorCode ? `错误码 ${data.errorCode}` : msg)
      } catch {
        // 非 JSON 错误体：保留 HTTP 状态
      }
      throw new Error(msg)
    }
    return r.blob()
  }),
  patch: (path, body) => request(path, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body)
  }).then(r => r.json()).then(unwrap),
  delete: (path) => request(path, { method: 'DELETE' }).then(r => r.json()).then(unwrap),
  stream: (path, body, signal) => request(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
    signal
  }),
  // 续传：GET 也走 Bearer（用 fetch 而不是 EventSource，才能带 header）
  streamGet: (path, signal) => request(path, {
    headers: { Accept: 'text/event-stream' },
    signal
  }),
  publicGet: (path) => fetch(BASE + path).then(r => r.json()).then(unwrap)
}
