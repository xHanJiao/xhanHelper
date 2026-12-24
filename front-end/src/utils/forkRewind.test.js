import test from 'node:test'
import assert from 'node:assert/strict'
import {
  FORK_SUFFIX,
  KEY_COPY,
  KEY_DEBUG,
  KEY_DIVIDER,
  KEY_FORK,
  KEY_REWIND,
  LABEL_COPY,
  LABEL_DEBUG,
  LABEL_FORK,
  LABEL_REWIND,
  MAX_TITLE_RUNES,
  REWIND_CONFIRM_BODY,
  applyRewindReset,
  buildForkSeedDraftImages,
  buildMessageMenuItems,
  consumeForkSeed,
  createComposerStash,
  disposeComposerStash,
  forkListEntry,
  forkSeedFromMessage,
  revokeBlobPreview,
  shouldClearForkSeedComposer,
  forkPath,
  forkRequestBody,
  forkTitle,
  chatPath,
  isRealMessageId,
  restoreComposerStash,
  rewindPath,
  rewindRequestBody,
  runeLen
} from './forkRewind.js'
import { errorMessage, parseApiError } from '../api/response.js'

const labels = (items) => items.map((i) => i.label || i.type || i.key)

test('forkTitle appends suffix and truncates source to 200 runes', () => {
  assert.equal(forkTitle('原会话'), '原会话（分叉）')
  assert.equal(forkTitle('   '), '新对话（分叉）')
  assert.equal(forkTitle(''), '新对话（分叉）')
  // 边界：198/199/200/201 rune 源标题都保持后缀完整且总长 ≤ 200
  for (const n of [198, 199, 200, 201]) {
    const source = '中'.repeat(n)
    const out = forkTitle(source)
    assert.equal(runeLen(out), MAX_TITLE_RUNES, `source runes=${n}`)
    assert.ok(out.endsWith(FORK_SUFFIX))
    assert.equal(runeLen(out), 200)
  }
  // 含代理对字符按 code point 截断，不劈开字符
  const emoji = '😀'.repeat(220)
  const out = forkTitle(emoji)
  assert.equal(runeLen(out), 200)
  assert.ok(out.endsWith(FORK_SUFFIX))
  assert.ok(!out.includes('\uFFFD'))
})

test('isRealMessageId rejects temporary/local ids and accepts server ids', () => {
  assert.equal(isRealMessageId('8f0c1e2a-0001-4000-8000-000000000001'), true)
  assert.equal(isRealMessageId('000001a2-a5fe-8c20-0000-000000000000'), true)
  assert.equal(isRealMessageId(''), false)
  assert.equal(isRealMessageId(null), false)
  assert.equal(isRealMessageId(123), false)
  assert.equal(isRealMessageId('1700000000000'), false)
  assert.equal(isRealMessageId('local-123'), false)
  assert.equal(isRealMessageId('pending-1'), false)
  assert.equal(isRealMessageId('temp-1'), false)
  assert.equal(isRealMessageId('voice-123'), false)
  assert.equal(isRealMessageId('local_123'), false)
  assert.equal(isRealMessageId('__streaming__'), false)
})

test('menu: normal user message has copy + divider + fork + rewind in order', () => {
  const items = buildMessageMenuItems({ message: { role: 'user', id: 'm-1' } })
  assert.deepEqual(labels(items), [LABEL_COPY, 'divider', LABEL_FORK, LABEL_REWIND])
  assert.equal(items[0].key, KEY_COPY)
  assert.equal(items[1].type, 'divider')
  assert.equal(items[1].key, KEY_DIVIDER)
  assert.equal(items[2].key, KEY_FORK)
  assert.equal(items[2].disabled, false)
  assert.equal(items[3].key, KEY_REWIND)
  assert.equal(items[3].disabled, false)
  assert.equal(items[3].danger, true)
})

test('menu: non-user or temporary/streaming message hides fork/rewind', () => {
  for (const msg of [
    { role: 'assistant', id: 'm-a' },
    { role: 'tool', id: 'm-t' },
    { role: 'user', id: 'm-u' }
  ]) {
    const items = buildMessageMenuItems({
      message: msg,
      isHistory: msg.role === 'user' ? false : true
    })
    assert.equal(items.some(i => i.key === KEY_FORK || i.key === KEY_REWIND), false)
    assert.equal(items.some(i => i.type === 'divider'), false)
  }
  for (const id of ['', '1700000000000', 'local-1', 'pending-2', 'temp-3', undefined]) {
    const items = buildMessageMenuItems({ message: { role: 'user', id } })
    assert.equal(items.some(i => i.key === KEY_FORK || i.key === KEY_REWIND), false, `id=${id}`)
  }
})

test('menu: streaming or busy disables both actions, keeps them visible', () => {
  const streaming = buildMessageMenuItems({ message: { role: 'user', id: 'm-1' }, isStreaming: true })
  assert.equal(streaming.find(i => i.key === KEY_FORK).disabled, true)
  assert.equal(streaming.find(i => i.key === KEY_REWIND).disabled, true)
  const busy = buildMessageMenuItems({ message: { role: 'user', id: 'm-1' }, busy: true })
  assert.equal(busy.find(i => i.key === KEY_FORK).disabled, true)
  assert.equal(busy.find(i => i.key === KEY_REWIND).disabled, true)
})

test('menu: ephemeral hides fork but keeps rewind', () => {
  const items = buildMessageMenuItems({ message: { role: 'user', id: 'm-1' }, isEphemeral: true })
  assert.deepEqual(labels(items), [LABEL_COPY, 'divider', LABEL_REWIND])
  assert.equal(items.some(i => i.key === KEY_FORK), false)
})

test('menu: last visible message still shows rewind (archive hidden relies on API 409)', () => {
  const last = buildMessageMenuItems({ message: { role: 'user', id: 'm-last' }, isLast: true })
  assert.deepEqual(labels(last), [LABEL_COPY, 'divider', LABEL_FORK, LABEL_REWIND])
})

test('menu: admin debug item only for user message on desktop; mobile never shows debug', () => {
  const adminDesktop = buildMessageMenuItems({ message: { role: 'user', id: 'm-1' }, isAdmin: true })
  assert.deepEqual(labels(adminDesktop), [LABEL_COPY, LABEL_DEBUG, 'divider', LABEL_FORK, LABEL_REWIND])
  assert.equal(adminDesktop[1].key, KEY_DEBUG)
  const adminMobile = buildMessageMenuItems({ message: { role: 'user', id: 'm-1' }, isAdmin: true, isMobile: true })
  assert.deepEqual(labels(adminMobile), [LABEL_COPY, 'divider', LABEL_FORK, LABEL_REWIND])
  const assistantAdmin = buildMessageMenuItems({ message: { role: 'assistant', id: 'm-a' }, isAdmin: true })
  assert.deepEqual(labels(assistantAdmin), [LABEL_COPY])
})

test('rewind confirm body matches user-exclusive contract (hides target itself, no backfill)', () => {
  assert.equal(REWIND_CONFIRM_BODY, '将隐藏这条消息及之后的内容；当前会话的计划会被清空。此操作无法撤销。')
  assert.ok(!REWIND_CONFIRM_BODY.includes('保留'))
})

test('applyRewindReset clears queue/error/plans and keeps unrelated draft state', () => {
  const before = {
    pendingSends: [{ id: 'p1' }],
    queuePaused: true,
    error: 'boom',
    planNodes: { n1: {} },
    planEdges: [{ id: 'e1' }],
    draftText: '未输入文本',
    conversationId: 'c1'
  }
  const after = applyRewindReset(before)
  assert.deepEqual(after.pendingSends, [])
  assert.equal(after.queuePaused, false)
  assert.equal(after.error, null)
  assert.deepEqual(after.planNodes, {})
  assert.deepEqual(after.planEdges, [])
  assert.equal(after.draftText, '未输入文本')
  assert.equal(after.conversationId, 'c1')
  assert.notEqual(after, before)
  // 未传参也不崩
  assert.deepEqual(applyRewindReset(), {
    pendingSends: [],
    queuePaused: false,
    error: null,
    planNodes: {},
    planEdges: []
  })
})

test('request path/body and fork list entry', () => {
  assert.equal(forkPath('c-1'), '/api/conversations/c-1/fork')
  assert.equal(rewindPath('c-1'), '/api/conversations/c-1/rewind')
  assert.equal(chatPath('c-new'), '/chat/c-new')
  assert.deepEqual(forkRequestBody('m-1'), { message_id: 'm-1' })
  assert.deepEqual(forkRequestBody('m-1', '标题（分叉）'), { message_id: 'm-1', title: '标题（分叉）' })
  assert.deepEqual(forkRequestBody('m-1', ''), { message_id: 'm-1' })
  assert.deepEqual(rewindRequestBody('m-1'), { message_id: 'm-1' })

  const entry = forkListEntry({
    id: 'c-new',
    title: '',
    mode: 'plan',
    agent_id: 'a1',
    agent_name: '助手',
    ephemeral: true,
    is_default: true,
    forked_from_conversation_id: 'c-src',
    forked_from_message_id: 'm-2',
    created_at: '2026-12-24T10:00:00+08:00',
    updated_at: '2026-12-24T10:00:01+08:00'
  })
  assert.deepEqual(entry, {
    id: 'c-new',
    title: '新对话',
    mode: 'plan',
    agent_id: 'a1',
    agent_name: '助手',
    ephemeral: true,
    is_default: true,
    forked_from_conversation_id: 'c-src',
    forked_from_message_id: 'm-2',
    created_at: '2026-12-24T10:00:00+08:00',
    updated_at: '2026-12-24T10:00:01+08:00'
  })
  const defaults = forkListEntry({ id: 'c2' })
  assert.equal(defaults.title, '新对话')
  assert.equal(defaults.mode, 'work')
  assert.equal(defaults.ephemeral, false)
  assert.equal(defaults.is_default, false)
  assert.equal(defaults.agent_id, null)
  assert.equal(defaults.agent_name, '')
})

test('error mapping keeps backend Chinese errMsg and falls back safely', () => {
  const cases = [
    [409, '正在生成，请先停止'],
    [409, '该会话已有分叉，不能切换为无痕'],
    [409, '归档会话需先恢复'],
    [400, '标题不能超过 200 字'],
    [403, '无权操作该会话'],
    [404, '会话不存在']
  ]
  for (const [status, msg] of cases) {
    const err = parseApiError(status, JSON.stringify({ status: 'error', errMsg: msg }))
    assert.equal(errorMessage(err, '分叉失败，请稍后重试'), msg, `status=${status}`)
  }
  const english = parseApiError(409, JSON.stringify({ errMsg: 'conversation running' }))
  assert.equal(errorMessage(english, '回退失败，请稍后重试'), '请求失败，请稍后重试')
  assert.equal(errorMessage(new Error('network down'), '分叉失败，请稍后重试'), '分叉失败，请稍后重试')
})

test('composer stash: empty yields null, non-empty clones and restores', () => {
  assert.equal(createComposerStash({ text: '', images: [], pendingSends: [] }), null)
  const pending = [{ id: 'p1', text: '排队消息' }]
  const images = [{ id: 'img1' }]
  const stash = createComposerStash({
    text: '草稿',
    images,
    pendingSends: pending,
    queuePaused: true
  })
  assert.deepEqual(stash, {
    text: '草稿',
    images: [{ id: 'img1' }],
    pendingSends: [{ id: 'p1', text: '排队消息' }],
    queuePaused: true
  })
  // 克隆：外部修改不污染 stash
  pending[0].text = '改了'
  images.push({ id: 'img2' })
  assert.equal(stash.pendingSends[0].text, '排队消息')
  assert.equal(stash.images.length, 1)

  const restored = restoreComposerStash(stash)
  assert.deepEqual(restored, stash)
  assert.notEqual(restored.images, stash.images)
  assert.equal(restoreComposerStash(null), null)
})

test('composer stash keeps image ownership and uploads alive until restored/disposed', () => {
  const img = { id: 1, preview: 'blob:img-1', status: 'uploading', imageId: null }
  const images = [img]
  const stash = createComposerStash({ text: '带图草稿', images, pendingSends: [] })
  assert.equal(stash.images.length, 1)
  // 模拟分叉后原会话清空 draftImages（所有权移交 stash）：item 对象继续被上传流程更新。
  images.length = 0
  img.status = 'done'
  img.imageId = 'img-server-1'
  assert.equal(stash.images[0].status, 'done')
  assert.equal(stash.images[0].imageId, 'img-server-1')
  const restored = restoreComposerStash(stash)
  assert.equal(restored.images[0], img)
  assert.equal(restored.images[0].preview, 'blob:img-1')

  const revoked = []
  disposeComposerStash(stash, (url) => revoked.push(url))
  assert.deepEqual(revoked, ['blob:img-1'])
  disposeComposerStash(null, () => { throw new Error('must not revoke') })

  // 同源 http 预览不是 objectURL：跳过 revoke；blob: 才回收。
  const mixed = [
    { preview: 'blob:img-2' },
    { preview: '/api/images/img-1/file' },
    { preview: 'http://example.test/a.png' }
  ]
  const revokedMixed = []
  disposeComposerStash({ images: mixed }, (url) => revokedMixed.push(url))
  assert.deepEqual(revokedMixed, ['blob:img-2'])
  assert.equal(revokeBlobPreview('/api/images/x/file', () => { throw new Error('skip') }), false)
  assert.equal(revokeBlobPreview('blob:ok', (u) => revokedMixed.push(u)), true)
  assert.deepEqual(revokedMixed, ['blob:img-2', 'blob:ok'])
})

test('fork seed: extracts target user text and uploaded imageIds', () => {
  assert.deepEqual(forkSeedFromMessage({
    role: 'user',
    content: '目标问题',
    imageIds: ['img-1', 'img-2', 'img-1', '  ', 3]
  }), { text: '目标问题', imageIds: ['img-1', 'img-2'] })

  // 历史消息可能是 image_ids JSON 字符串
  assert.deepEqual(forkSeedFromMessage({
    content: '带图',
    image_ids: '["img-9","img-9","img-8"]'
  }), { text: '带图', imageIds: ['img-9', 'img-8'] })

  // 空文本带图
  assert.deepEqual(forkSeedFromMessage({ content: '', imageIds: ['img-1'] }), { text: '', imageIds: ['img-1'] })

  // 非法 JSON / 非数组安全降级为空图并记日志
  const errors = []
  const origError = console.error
  console.error = (...args) => errors.push(args)
  try {
    assert.deepEqual(forkSeedFromMessage({ content: 'x', image_ids: '{bad' }), { text: 'x', imageIds: [] })
    assert.deepEqual(forkSeedFromMessage({ content: 'x', imageIds: { a: 1 } }), { text: 'x', imageIds: [] })
    assert.equal(errors.length, 1)
  } finally {
    console.error = origError
  }
  // 空/缺失内容
  assert.deepEqual(forkSeedFromMessage({}), { text: '', imageIds: [] })
  assert.deepEqual(forkSeedFromMessage(null), { text: '', imageIds: [] })
})

test('fork seed draft images: fixed field shape, seq and dedupe, no blob/upload', () => {
  const items = buildForkSeedDraftImages(['img-1', 'img-2', 'img-1'], 5)
  assert.deepEqual(items, [
    {
      id: 6,
      key: 'image:img-1',
      name: 'img-1.png',
      preview: '/api/images/img-1/file',
      status: 'done',
      imageId: 'img-1',
      error: '',
      notified: false
    },
    {
      id: 7,
      key: 'image:img-2',
      name: 'img-2.png',
      preview: '/api/images/img-2/file',
      status: 'done',
      imageId: 'img-2',
      error: '',
      notified: false
    }
  ])
  for (const item of items) {
    assert.equal('blob' in item, false)
    assert.equal(item.preview.startsWith('/api/images/'), true)
  }
  assert.deepEqual(buildForkSeedDraftImages([], 3), [])
  assert.deepEqual(buildForkSeedDraftImages(null, 3), [])
})

test('fork seed ownership: consume once only for matching conv and empty input', () => {
  const pending = new Map([
    ['c-new', { text: '目标问题', imageIds: ['img-1'] }],
    ['c-other', { text: '其它', imageIds: [] }]
  ])
  // 不同会话不消费、不应用
  assert.deepEqual(consumeForkSeed(pending, 'c-miss', { hasInput: false }), { seed: null, applied: false })
  assert.equal(pending.size, 2)

  // 非空输入：不覆盖、丢弃该会话种子
  const logs = []
  assert.deepEqual(
    consumeForkSeed(pending, 'c-other', { hasInput: true, log: (...a) => logs.push(a) }),
    { seed: null, applied: false }
  )
  assert.equal(logs.length, 1)
  assert.equal(pending.has('c-other'), false)
  assert.equal(pending.has('c-new'), true)

  // 匹配且空输入：应用一次后从 pending 移除
  const first = consumeForkSeed(pending, 'c-new', { hasInput: false })
  assert.equal(first.applied, true)
  assert.deepEqual(first.seed, { text: '目标问题', imageIds: ['img-1'] })
  assert.equal(pending.size, 0)
  assert.deepEqual(consumeForkSeed(pending, 'c-new', { hasInput: false }), { seed: null, applied: false })

  // 离开种子会话的清理判定
  assert.equal(shouldClearForkSeedComposer('c-new', 'c-src'), true)
  assert.equal(shouldClearForkSeedComposer('c-new', undefined), true)
  assert.equal(shouldClearForkSeedComposer('c-new', 'c-new'), false)
  assert.equal(shouldClearForkSeedComposer(null, 'c-src'), false)
})
