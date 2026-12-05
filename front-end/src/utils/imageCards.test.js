import test from 'node:test'
import assert from 'node:assert/strict'
import {
  applyImageCardEvent,
  applyImageToolResult,
  imageCardStatus,
  markGeneratingAsError,
  mergeImageCardList,
  mergeImageCardsForDone
} from './imageCards.js'

test('status：显式状态优先，available=false 视为已清理', () => {
  assert.equal(imageCardStatus({ status: 'generating' }), 'generating')
  assert.equal(imageCardStatus({ available: false }), 'unavailable')
  assert.equal(imageCardStatus({ available: true }), 'ready')
  assert.equal(imageCardStatus({}), 'ready')
})

test('merge：按 id 去重、后到覆盖、保持首次出现顺序', () => {
  const got = mergeImageCardList(
    [{ id: 'a', status: 'ready', width: 1 }, { id: 'b', status: 'ready', width: 2 }],
    [{ id: 'b', width: 20 }, { id: 'c', width: 3 }, { id: 'a', width: 10 }]
  )
  assert.deepEqual(got.map((c) => [c.id, c.width]), [['a', 10], ['b', 20], ['c', 3]])
  assert.equal(got[0].status, 'ready')
})

test('image_card：占位卡原地替换；没有占位就追加；按图片 id 去重', () => {
  const pending = [{ id: 'pending:call_1', status: 'generating' }]
  const card = { id: 'img_1', available: true, width: 1024 }
  let list = applyImageCardEvent(pending, 'call_1', card)
  assert.equal(list.length, 1)
  assert.equal(list[0].id, 'img_1')
  assert.equal(list[0].status, 'ready')

  list = applyImageCardEvent(list, 'call_1', card)
  assert.equal(list.length, 1, '同一张图不应重复')

  list = applyImageCardEvent(list, 'call_2', { id: 'img_2', available: true })
  assert.deepEqual(list.map((c) => c.id), ['img_1', 'img_2'])
})

test('tool_result 成功：占位换成权威卡；逐张事件已替换时按 id 去重', () => {
  const pending = [{ id: 'pending:call_1', status: 'generating', ratio: '4:5' }]
  const got = applyImageToolResult(pending, 'call_1', true, [{ id: 'img_1', available: true, width: 1024 }])
  assert.equal(got.length, 1)
  assert.equal(got[0].id, 'img_1')
  assert.equal(got[0].status, 'ready')

  const afterEvent = [{ id: 'img_1', status: 'ready', width: 1 }]
  const merged = applyImageToolResult(afterEvent, 'call_1', true, [{ id: 'img_1', available: true, width: 1024 }])
  assert.equal(merged.length, 1)
  assert.equal(merged[0].width, 1024, 'tool_result 应覆盖逐张事件的值')
})

test('tool_result 失败：占位标 error，错误文案保留', () => {
  const pending = [{ id: 'pending:call_1', status: 'generating', ratio: '4:5' }]
  const got = applyImageToolResult(pending, 'call_1', false, [], '今日生图额度已用完')
  assert.equal(got[0].status, 'error')
  assert.equal(got[0].error, '今日生图额度已用完')
  assert.equal(got[0].ratio, '4:5')
})

test('tool_result 成功但没卡：占位标 error，不把 spinner 留到 done', () => {
  const pending = [{ id: 'pending:call_1', status: 'generating' }]
  const got = applyImageToolResult(pending, 'call_1', true, [], null)
  assert.equal(got[0].status, 'error')
  assert.equal(got[0].error, '未收到图片')
})

test('image_card 没有 tool_call_id：按图片 id 去重/追加', () => {
  const list = applyImageCardEvent([], undefined, { id: 'img_1', available: true })
  assert.equal(list.length, 1)
  const again = applyImageCardEvent(list, undefined, { id: 'img_1', available: true, width: 1024 })
  assert.equal(again.length, 1)
  assert.equal(again[0].width, 1024)
})

test('停止收尾：只把 generating 标失败，已完成/失败卡不动', () => {
  const list = markGeneratingAsError(
    [
      { id: 'a', status: 'generating' },
      { id: 'b', status: 'ready' },
      { id: 'c', status: 'error', error: '超时' }
    ],
    '已停止生成'
  )
  assert.equal(list[0].status, 'error')
  assert.equal(list[0].error, '已停止生成')
  assert.equal(list[1].status, 'ready')
  assert.equal(list[2].error, '超时', '已有错误文案不应被覆盖')
})

test('done：服务端列表为准，保留本地失败卡，覆盖旧 ready 卡', () => {
  const streaming = [
    { id: 'img_1', status: 'ready', width: 1 },
    { id: 'img_2', status: 'error', error: '超时' }
  ]
  const got = mergeImageCardsForDone(streaming, [
    { id: 'img_1', available: true, width: 1024 },
    { id: 'img_3', available: true, width: 800 }
  ])
  assert.deepEqual(got.map((c) => c.id), ['img_1', 'img_3', 'img_2'])
  assert.equal(got[0].width, 1024)
  assert.equal(got[2].status, 'error')
})

test('done：服务端没给列表时保留本地 ready 卡', () => {
  const got = mergeImageCardsForDone([{ id: 'img_1', status: 'ready', width: 1024 }], [])
  assert.equal(got.length, 1)
  assert.equal(got[0].id, 'img_1')
})

test('done：服务端没确认的占位卡标失败，不留 spinner', () => {
  const got = mergeImageCardsForDone(
    [{ id: 'pending:call_1', status: 'generating', ratio: '4:5' }],
    []
  )
  assert.equal(got.length, 1)
  assert.equal(got[0].status, 'error')
  assert.equal(got[0].error, '生成未完成')
})
