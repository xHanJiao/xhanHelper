import test from 'node:test'
import assert from 'node:assert/strict'
import {
  parseStoredAuth,
  serializeAuthUser,
  shouldMarkSessionExpired,
  shouldMigrateLegacyToken,
  classifyRefreshResult
} from './authSession.js'

test('parseStoredAuth: 旧数据解析 token + user', () => {
  const raw = JSON.stringify({ token: 'old-token', user: { id: 'u1', username: 'alice', isAdmin: true } })
  const parsed = parseStoredAuth(raw)
  assert.equal(parsed.token, 'old-token')
  assert.deepEqual(parsed.user, { id: 'u1', username: 'alice', isAdmin: true })
  assert.equal(shouldMigrateLegacyToken(parsed), true)
})

test('parseStoredAuth: 新数据只有 user，不迁移', () => {
  const parsed = parseStoredAuth(JSON.stringify({ user: { id: 'u1', username: 'alice' } }))
  assert.equal(parsed.token, null)
  assert.equal(parsed.user.username, 'alice')
  assert.equal(shouldMigrateLegacyToken(parsed), false)
})

test('parseStoredAuth: 空/坏 JSON/非对象安全降级', () => {
  assert.deepEqual(parseStoredAuth(null), { token: null, user: null })
  assert.deepEqual(parseStoredAuth('not-json'), { token: null, user: null })
  assert.deepEqual(parseStoredAuth('"str"'), { token: null, user: null })
  assert.deepEqual(parseStoredAuth(JSON.stringify({ token: 123, user: 'bad' })), { token: null, user: null })
})

test('serializeAuthUser 不再写 token', () => {
  const raw = serializeAuthUser({ id: 'u1', username: 'alice' })
  const parsed = JSON.parse(raw)
  assert.equal(parsed.token, undefined)
  assert.equal(parsed.user.username, 'alice')
  assert.equal(JSON.stringify(parsed).includes('token'), false)
})

test('shouldMarkSessionExpired: 登录/注册/改密 401 不标记，其余标记', () => {
  assert.equal(shouldMarkSessionExpired('/api/auth/login'), false)
  assert.equal(shouldMarkSessionExpired('/api/auth/register'), false)
  assert.equal(shouldMarkSessionExpired('/api/auth/change-password'), false)
  assert.equal(shouldMarkSessionExpired('/api/auth/login?x=1'), false)
  assert.equal(shouldMarkSessionExpired('/api/auth/refresh'), true)
  assert.equal(shouldMarkSessionExpired('/api/chat'), true)
  assert.equal(shouldMarkSessionExpired('/api/auth/logout'), true)
})

test('classifyRefreshResult: 401 清会话并按是否有旧会话打失效标记', () => {
  assert.deepEqual(classifyRefreshResult('unauthorized', true),
    { authenticated: false, clearSession: true, markExpired: true })
  assert.deepEqual(classifyRefreshResult('unauthorized', false),
    { authenticated: false, clearSession: true, markExpired: false })
})

test('classifyRefreshResult: 网络/5xx 不误登出，无缓存会话时不置已登录', () => {
  assert.deepEqual(classifyRefreshResult('network-error', true),
    { authenticated: true, clearSession: false, markExpired: false, retry: true })
  assert.deepEqual(classifyRefreshResult('network-error', false),
    { authenticated: false, clearSession: false, markExpired: false, retry: true })
  assert.deepEqual(classifyRefreshResult('server-error', true),
    { authenticated: true, clearSession: false, markExpired: false })
  assert.deepEqual(classifyRefreshResult('server-error', false),
    { authenticated: false, clearSession: false, markExpired: false })
})

test('classifyRefreshResult: 成功保留已登录', () => {
  assert.deepEqual(classifyRefreshResult('ok', true),
    { authenticated: true, clearSession: false, markExpired: false })
})
