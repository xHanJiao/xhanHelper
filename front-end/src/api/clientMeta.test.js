import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import {
  API_VERSION,
  clientHeaders,
  clientPlatform,
  isServerTooOld,
  serverAPIVersion,
  SERVER_TOO_OLD_MESSAGE
} from './clientMeta.js'

afterEach(() => {
  delete globalThis.window
  delete globalThis.__APP_VERSION__
})

test('clientHeaders：默认 web + dev + 当前 API_VERSION', () => {
  delete globalThis.window
  const headers = clientHeaders()
  assert.equal(API_VERSION, 1)
  assert.deepEqual(headers, {
    'X-API-Version': '1',
    'X-Client-Platform': 'web',
    'X-Client-Version': 'dev'
  })
})

test('clientHeaders：macOS 内嵌 WebView 平台切 macos-webview，构建版本取 __APP_VERSION__', () => {
  globalThis.window = { XH_BRIDGE: { platform: 'macOS' } }
  globalThis.__APP_VERSION__ = 'v1.2.3+abc-dirty'
  assert.equal(clientPlatform(), 'macos-webview')
  assert.equal(clientHeaders()['X-Client-Platform'], 'macos-webview')
  assert.equal(clientHeaders()['X-Client-Version'], 'v1.2.3+abc-dirty')
})

test('serverAPIVersion：读响应头，缺失/非数字按 1，0 保留', () => {
  const headersOf = (v) => ({ get: (k) => (k.toLowerCase() === 'x-api-version' ? v : null) })
  assert.equal(serverAPIVersion(undefined), 1)
  assert.equal(serverAPIVersion(headersOf(null)), 1)
  assert.equal(serverAPIVersion(headersOf('')), 1)
  assert.equal(serverAPIVersion(headersOf('abc')), 1)
  assert.equal(serverAPIVersion(headersOf('2')), 2)
  assert.equal(serverAPIVersion(headersOf('0')), 0)
})

test('isServerTooOld：0 为旧；缺失/1/2 不旧（当前 API_VERSION=1）', () => {
  const headersOf = (v) => ({ get: (k) => (k.toLowerCase() === 'x-api-version' ? v : null) })
  assert.equal(SERVER_TOO_OLD_MESSAGE, '服务端版本过旧，请稍后重试')
  assert.equal(isServerTooOld(headersOf('0')), true)
  assert.equal(isServerTooOld(headersOf('1')), false)
  assert.equal(isServerTooOld(headersOf('2')), false)
  assert.equal(isServerTooOld(undefined), false)
})
