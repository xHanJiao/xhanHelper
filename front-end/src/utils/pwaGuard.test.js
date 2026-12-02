import test from 'node:test'
import assert from 'node:assert/strict'
import { shouldRegisterPWA } from './pwaGuard.js'

const base = { isProd: true, hasServiceWorker: true, embedded: false }

test('线上普通浏览器：注册', () => {
  assert.equal(shouldRegisterPWA(base), true)
})

test('开发环境不注册（没有 SW 产物）', () => {
  assert.equal(shouldRegisterPWA({ ...base, isProd: false }), false)
})

test('不支持 Service Worker 的浏览器不注册', () => {
  assert.equal(shouldRegisterPWA({ ...base, hasServiceWorker: false }), false)
})

test('客户端内嵌 WebView 不注册', () => {
  assert.equal(shouldRegisterPWA({ ...base, embedded: true }), false)
})
