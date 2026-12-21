/**
 * 统一响应处理与错误归一
 *
 * 后端成功返回裸 data 或 {"status":"ok","errorCode":0,"errMsg":"","data":...}。
 * 后端错误统一 {status:"error", errorCode, errMsg}（HTTP 非 2xx 由 client.request 在
 * 读体后用 parseApiError 归一；200 里带 errorCode 的仍由 unwrap 处理）。
 */

const CJK_RE = /[\u4e00-\u9fff]/

const STATUS_MESSAGES = {
  400: '请求参数有误',
  401: '登录已过期，请重新登录',
  403: '没有权限执行此操作',
  404: '请求的内容不存在',
  408: '请求超时，请稍后重试',
  413: '请求内容过大，请稍后重试',
  429: '操作太频繁，请稍后再试'
}

export function statusMessage(status) {
  if (STATUS_MESSAGES[status]) return STATUS_MESSAGES[status]
  if (status >= 500) return '服务暂时不可用，请稍后重试'
  return '请求失败，请稍后重试'
}

export class ApiError extends Error {
  constructor(code, message, kind = 'http', cause = undefined) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.status = code
    this.kind = kind // 'http' | 'network' | 'parse'
    if (cause !== undefined) this.cause = cause
  }
}

export class AuthError extends Error {
  constructor(message, status = 401) {
    super(message)
    this.name = 'AuthError'
    this.status = status
  }
}

function pickRawMessage(data) {
  if (!data || typeof data !== 'object') return ''
  for (const key of ['errMsg', 'error', 'message']) {
    const v = data[key]
    if (typeof v === 'string' && v.trim()) return v.trim()
  }
  return ''
}

function chooseMessage(data, status, fallback = '') {
  const raw = pickRawMessage(data)
  // 后端英文/机器错误不透给用户：有中文 errMsg 才展示，否则用调用方 fallback 或状态码中文兜底
  if (raw && CJK_RE.test(raw)) return raw
  if (fallback) return fallback
  return statusMessage(status)
}

export function parseApiError(status, bodyText, fallback = '') {
  let data = null
  if (bodyText) {
    try {
      data = JSON.parse(bodyText)
    } catch {
      data = null
    }
  }
  return new ApiError(status, chooseMessage(data, status, fallback), 'http')
}

export function unwrap(res) {
  if (res && typeof res === 'object' && 'errorCode' in res) {
    // 新统一格式: {"status":"ok","errorCode":0,"errMsg":"","data":{}}
    if (res.status === 'ok' || res.errorCode === 0) {
      return res.data
    }
    const code = res.errorCode || 500
    throw new ApiError(code, chooseMessage(res, code), 'http')
  }
  // 旧格式：裸 data，直接返回
  return res
}

export async function readJson(res) {
  try {
    return await res.json()
  } catch (e) {
    throw new ApiError(res?.status || 0, '服务响应异常，请稍后重试', 'parse', e)
  }
}

export function errorMessage(err, fallback = '操作失败，请稍后重试') {
  if (err instanceof ApiError) return err.message || fallback
  if (err?.name === 'AuthError') return err.message || fallback
  return fallback
}
