import test from 'node:test'
import assert from 'node:assert/strict'
import { createIdleWatchdog, createSSEParser, isNetworkError, classifyStreamError } from './sse.js'
import { ApiError } from '../api/response.js'

function collect() {
  const events = []
  const parser = createSSEParser((event, data, id) => events.push({ event, data, id }))
  return { events, parser }
}

test('单事件：event + 单行 data', () => {
  const { events, parser } = collect()
  parser.feed('event: message\ndata: {"delta":"hi"}\n\n')
  parser.end()
  assert.deepEqual(events, [{ event: 'message', data: '{"delta":"hi"}', id: null }])
})

test('多行 data 用换行拼回（thought_delta 的裸文本）', () => {
  const { events, parser } = collect()
  parser.feed('event: thought_delta\ndata: 第一行\ndata: 第二行\ndata: 第三行\n\n')
  parser.end()
  assert.deepEqual(events, [{ event: 'thought_delta', data: '第一行\n第二行\n第三行', id: null }])
})

test('事件之间重置 event 名，缺省为 message', () => {
  const { events, parser } = collect()
  parser.feed('event: status\ndata: a\n\ndata: b\n\n')
  parser.end()
  assert.deepEqual(events, [
    { event: 'status', data: 'a', id: null },
    { event: 'message', data: 'b', id: null }
  ])
})

test('CRLF、注释行与 data: 后无空格', () => {
  const { events, parser } = collect()
  parser.feed(': ping\r\nevent: verify\r\ndata:{"ok":true}\r\n\r\n')
  parser.end()
  assert.deepEqual(events, [{ event: 'verify', data: '{"ok":true}', id: null }])
})

test('chunk 边界切在行中间也能解析', () => {
  const { events, parser } = collect()
  parser.feed('event: message\ndata: {"delta":"你')
  parser.feed('好"}\n\nevent: done\ndata: {}\n\n')
  parser.end()
  assert.deepEqual(events, [
    { event: 'message', data: '{"delta":"你好"}', id: null },
    { event: 'done', data: '{}', id: null }
  ])
})

test('流结束没有空行收尾时，补派发未完成事件', () => {
  const { events, parser } = collect()
  parser.feed('event: status\ndata: 正在分析')
  parser.end()
  assert.deepEqual(events, [{ event: 'status', data: '正在分析', id: null }])
})

test('只有 event 没有 data 不派发', () => {
  const { events, parser } = collect()
  parser.feed('event: status\n\n')
  parser.end()
  assert.deepEqual(events, [])
})

test('看门狗：一直没数据时按 ms 触发一次', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let fired = 0
  const dog = createIdleWatchdog(100, () => fired++)
  dog.touch()
  t.mock.timers.tick(99)
  assert.equal(fired, 0)
  t.mock.timers.tick(1)
  assert.equal(fired, 1)
  // 触发后不再重复
  t.mock.timers.tick(1000)
  assert.equal(fired, 1)
})

test('看门狗：touch 会重置计时，stop 之后永不触发', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let fired = 0
  const dog = createIdleWatchdog(100, () => fired++)
  dog.touch()
  t.mock.timers.tick(90)
  dog.touch() // 收到新数据
  t.mock.timers.tick(90)
  assert.equal(fired, 0)
  dog.stop()
  t.mock.timers.tick(1000)
  assert.equal(fired, 0)
})

test('id: 作为续传锚点随事件派发，且跨事件保留', () => {
  const { events, parser } = collect()
  parser.feed('id: 1\nevent: meta\ndata: {}\n\nid: 2\nevent: message\ndata: a\n\n')
  parser.feed('event: message\ndata: b\n\n')
  parser.end()
  assert.deepEqual(events.map(e => e.id), ['1', '2', '2'])
})

test('id: 与事件中间的心跳注释行互不影响', () => {
  const { events, parser } = collect()
  parser.feed('id: 7\nevent: message\ndata: a\n\n: ping\n\n')
  parser.end()
  assert.deepEqual(events, [{ event: 'message', data: 'a', id: '7' }])
})

test('看门狗：pause 后不触发，resume 重新武装', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let fired = 0
  const dog = createIdleWatchdog(100, () => fired++)
  dog.touch()
  dog.pause()
  t.mock.timers.tick(1000)
  assert.equal(fired, 0)
  dog.resume(100)
  t.mock.timers.tick(99)
  assert.equal(fired, 0)
  t.mock.timers.tick(1)
  assert.equal(fired, 1)
})

test('看门狗：冻结期间补触发的定时器在 resume 后不会再误报一次', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let fired = 0
  const dog = createIdleWatchdog(100, () => fired++)
  dog.touch()
  t.mock.timers.tick(150) // 冻结后补触发
  assert.equal(fired, 1)
  dog.resume(100)
  t.mock.timers.tick(99)
  assert.equal(fired, 1)
  t.mock.timers.tick(1)
  assert.equal(fired, 2)
})

test('isNetworkError / classifyStreamError: 归一网络错与原生 TypeError 都判网络', () => {
  const net = new ApiError(0, '网络连接失败，请检查网络后重试', 'network')
  assert.equal(isNetworkError(net), true)
  assert.equal(isNetworkError(new TypeError('Failed to fetch')), true)
  assert.equal(isNetworkError(new ApiError(500, '服务暂时不可用，请稍后重试', 'http')), false)
  assert.deepEqual(classifyStreamError(net), { message: '网络连接失败，请检查网络后重试', kind: 'network' })
  assert.deepEqual(classifyStreamError(new TypeError('Failed to fetch')), { message: '网络连接失败，请检查网络后重试', kind: 'network' })
  assert.deepEqual(classifyStreamError(new ApiError(413, '请求内容过大，请稍后重试', 'http')), { message: '请求内容过大，请稍后重试', kind: 'server' })
  assert.deepEqual(classifyStreamError(new ApiError(400, '请检查请求参数', 'http')), { message: '请检查请求参数', kind: 'server' })
  assert.deepEqual(classifyStreamError(new Error('boom')), { message: '服务暂时不可用，请重试', kind: 'server' })
})
