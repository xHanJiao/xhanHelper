import test from 'node:test'
import assert from 'node:assert/strict'
import { formatMessageTime, formatMessageCost, buildMessageCostsPath } from './messageAction.js'

test('formatMessageTime: 今天/昨天/同年/跨年与非法输入', () => {
  const now = new Date(2026, 11, 24, 21, 30)
  assert.equal(formatMessageTime(new Date(2026, 11, 24, 21, 6).toISOString(), now), '今天，21:06')
  assert.equal(formatMessageTime(new Date(2026, 11, 23, 8, 5).toISOString(), now), '昨天，08:05')
  assert.equal(formatMessageTime(new Date(2026, 7, 10, 9, 0).toISOString(), now), '08-10 09:00')
  assert.equal(formatMessageTime(new Date(2025, 11, 31, 23, 59).toISOString(), now), '2025-12-31 23:59')
  assert.equal(formatMessageTime('', now), '')
  assert.equal(formatMessageTime('not-a-date', now), '')
  assert.equal(formatMessageTime(new Date(2026, 11, 24, 21, 6).toISOString(), 'bad'), '')
})

test('formatMessageCost: 金额/未定价/混合/无记录', () => {
  assert.equal(formatMessageCost(null), null)
  assert.equal(formatMessageCost({ total: 0, calls: 0, unpriced_models: [] }), null)
  assert.deepEqual(formatMessageCost({ total: 0.01234, calls: 2, unpriced_models: [] }), { text: '¥0.0123', unpricedModels: [] })
  assert.deepEqual(formatMessageCost({ total: 0.00001, calls: 1, unpriced_models: [] }), { text: '<¥0.0001', unpricedModels: [] })
  assert.deepEqual(formatMessageCost({ total: 1.5, calls: 1, unpriced_models: [] }), { text: '¥1.50', unpricedModels: [] })
  assert.deepEqual(formatMessageCost({ total: 0, calls: 0, unpriced_models: ['ghost'] }), { text: '未定价', unpricedModels: ['ghost'] })
  assert.deepEqual(formatMessageCost({ total: 0.5, calls: 1, unpriced_models: ['ghost'] }), { text: '¥0.5000', unpricedModels: ['ghost'] })
})

test('buildMessageCostsPath: filters real user ids, dedupes, encodes, returns null when empty', () => {
  assert.equal(buildMessageCostsPath('c1', []), null)
  assert.equal(buildMessageCostsPath('', [{ role: 'user', id: 'm1' }]), null)
  assert.equal(buildMessageCostsPath('c1', [
    { role: 'assistant', id: 'm2' },
    { role: 'user', id: 'local-1' },
    { role: 'user', id: '1700000000000' }
  ]), null)
  const path = buildMessageCostsPath('c 1', [
    { role: 'user', id: 'm1' },
    { role: 'user', id: 'm1' },
    { role: 'assistant', id: 'm2' },
    { role: 'user', id: 'm3' }
  ])
  assert.equal(path, '/api/conversations/c%201/message-costs?ids=m1%2Cm3')
})
