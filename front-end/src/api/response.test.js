import test from 'node:test'
import assert from 'node:assert/strict'
import { ApiError, parseApiError, unwrap, readJson, errorMessage, statusMessage } from './response.js'

test('parseApiError: 统一错误格式的中文 errMsg 原样展示', () => {
  const err = parseApiError(404, '{"status":"error","errorCode":404,"errMsg":"文档不存在"}')
  assert.equal(err instanceof ApiError, true)
  assert.equal(err.code, 404)
  assert.equal(err.status, 404)
  assert.equal(err.kind, 'http')
  assert.equal(err.message, '文档不存在')
})

test('parseApiError: 旧 {error} 字段的中文文案也展示', () => {
  const err = parseApiError(404, '{"error":"文档不存在"}')
  assert.equal(err.message, '文档不存在')
})

test('parseApiError: 旧 {error} 英文字段走状态码中文兜底', () => {
  const err = parseApiError(404, '{"error":"document not found"}')
  assert.equal(err.message, '请求的内容不存在')
})

test('parseApiError: errMsg 优先于 error/message', () => {
  const err = parseApiError(400, '{"errMsg":"参数错误A","error":"参数错误B","message":"参数错误C"}')
  assert.equal(err.message, '参数错误A')
})

test('parseApiError: 中文 errMsg 优先于凭证 fallback（fallback 用不同文案钉优先级）', () => {
  const err = parseApiError(401, '{"errMsg":"旧密码不正确"}', '凭证错误')
  assert.equal(err.message, '旧密码不正确')
})

test('parseApiError: 英文 errMsg 走凭证 fallback', () => {
  const err = parseApiError(401, '{"errMsg":"invalid old password"}', '旧密码不正确')
  assert.equal(err.message, '旧密码不正确')
})

test('parseApiError: 非 JSON HTML 502 不抛 SyntaxError，走 5xx 中文兜底', () => {
  const err = parseApiError(502, '<html>Bad Gateway</html>')
  assert.equal(err.kind, 'http')
  assert.equal(err.code, 502)
  assert.equal(err.message, '服务暂时不可用，请稍后重试')
})

test('parseApiError: 空 body 500 走 5xx 兜底', () => {
  assert.equal(parseApiError(500, '').message, '服务暂时不可用，请稍后重试')
})

test('statusMessage: 关键状态码中文兜底', () => {
  assert.equal(statusMessage(400), '请求参数有误')
  assert.equal(statusMessage(401), '登录已过期，请重新登录')
  assert.equal(statusMessage(403), '没有权限执行此操作')
  assert.equal(statusMessage(404), '请求的内容不存在')
  assert.equal(statusMessage(408), '请求超时，请稍后重试')
  assert.equal(statusMessage(413), '请求内容过大，请稍后重试')
  assert.equal(statusMessage(429), '操作太频繁，请稍后再试')
  assert.equal(statusMessage(503), '服务暂时不可用，请稍后重试')
  assert.equal(statusMessage(418), '请求失败，请稍后重试')
})

test('unwrap: status ok/errorCode 0 返回 data，裸 data 直接透传', () => {
  assert.deepEqual(unwrap({ status: 'ok', errorCode: 0, data: { x: 1 } }), { x: 1 })
  const legacy = { id: 'd1' }
  assert.equal(unwrap(legacy), legacy)
})

test('unwrap: 200 带 errorCode 中文 errMsg 抛出 ApiError', () => {
  assert.throws(
    () => unwrap({ status: 'error', errorCode: 404, errMsg: '文档不存在' }),
    (err) => err instanceof ApiError && err.code === 404 && err.message === '文档不存在'
  )
})

test('unwrap: 200 带英文 errMsg 走状态码中文兜底不泄英文', () => {
  assert.throws(
    () => unwrap({ errorCode: 400, errMsg: 'invalid request' }),
    (err) => err instanceof ApiError && err.message === '请求参数有误'
  )
})

test('readJson: 正常返回解析结果', async () => {
  const data = await readJson({ status: 200, json: async () => ({ ok: 1 }) })
  assert.deepEqual(data, { ok: 1 })
})

test('readJson: 非 JSON 抛 parse ApiError 且保留 cause', async () => {
  const cause = new SyntaxError('Unexpected token <')
  await assert.rejects(
    () => readJson({ status: 200, json: async () => { throw cause } }),
    (err) => err instanceof ApiError &&
      err.kind === 'parse' &&
      err.message === '服务响应异常，请稍后重试' &&
      err.cause === cause
  )
})

test('errorMessage: ApiError / AuthError 用 message，普通异常走 fallback 不泄原文', () => {
  assert.equal(errorMessage(new ApiError(404, '文档不存在', 'http')), '文档不存在')
  const authErr = new Error('未登录或 token 已过期')
  authErr.name = 'AuthError'
  assert.equal(errorMessage(authErr), '未登录或 token 已过期')
  assert.equal(errorMessage(new Error('Failed to fetch'), '操作失败'), '操作失败')
  assert.equal(errorMessage(new TypeError('Load failed'), '操作失败'), '操作失败')
  assert.equal(errorMessage(new SyntaxError("Unexpected token '<'"), '操作失败'), '操作失败')
  assert.equal(errorMessage(null, '操作失败'), '操作失败')
  assert.equal(errorMessage(undefined), '操作失败，请稍后重试')
})
