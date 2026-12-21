import { isMacEmbedded } from '../utils/embed.js'

// 接口契约版本：只有不兼容变更才递增（与 server middleware.APIVersion / Swift APIRequest.apiVersion 同步）。
export const API_VERSION = 1

export const SERVER_TOO_OLD_MESSAGE = '服务端版本过旧，请稍后重试'

export const HEADER_API_VERSION = 'X-API-Version'
export const HEADER_CLIENT_PLATFORM = 'X-Client-Platform'
export const HEADER_CLIENT_VERSION = 'X-Client-Version'

function clientVersion() {
  if (typeof __APP_VERSION__ === 'string' && __APP_VERSION__) return __APP_VERSION__
  if (typeof globalThis !== 'undefined' &&
      typeof globalThis.__APP_VERSION__ === 'string' && globalThis.__APP_VERSION__) {
    return globalThis.__APP_VERSION__
  }
  return 'dev'
}

export function clientPlatform() {
  return isMacEmbedded() ? 'macos-webview' : 'web'
}

// 前端每个自家后端请求都经 client.js 合并它；调用方自定义头不能覆盖。
export function clientHeaders() {
  return {
    [HEADER_API_VERSION]: String(API_VERSION),
    [HEADER_CLIENT_PLATFORM]: clientPlatform(),
    [HEADER_CLIENT_VERSION]: clientVersion()
  }
}

function responseHeader(headers, name) {
  if (!headers) return null
  if (typeof headers.get === 'function') return headers.get(name)
  return null
}

// 服务端当前契约版本：缺失/非数字按 1；数值 0 保留（模拟旧服务端/测试自检；合法服务端不会发 0）。
export function serverAPIVersion(headers) {
  const raw = responseHeader(headers, HEADER_API_VERSION)
  if (raw === null || raw === undefined || raw === '') return 1
  const text = String(raw).trim()
  if (!/^\d+$/.test(text)) return 1
  const n = Number(text)
  return Number.isSafeInteger(n) ? n : 1
}

export function isServerTooOld(headers) {
  return serverAPIVersion(headers) < API_VERSION
}
