import test from 'node:test'
import assert from 'node:assert/strict'
import { parsePersonLine, parsePeopleLines, parseResourceZoneLines, parseEventBlockLines, parseProfileLines, parseMemoryBlockLines } from './promptPerson.js'

test('parsePersonLine 解析完整人物行（id/名字/分组/关系/摘要）', () => {
  const p = parsePersonLine('p:p1 常勇 [家人] CJ 的弟弟: 摘要正文', true, false)
  assert.deepEqual(p, {
    id: 'p1',
    name: '常勇',
    circle: '家人',
    relation: 'CJ 的弟弟',
    summary: '摘要正文',
    ambiguousVia: '',
  })
})

test('parsePersonLine 可省 circle/relation/summary', () => {
  assert.deepEqual(parsePersonLine('p:p1 常勇', true, false), {
    id: 'p1', name: '常勇', circle: '', relation: '', summary: '', ambiguousVia: '',
  })
  assert.deepEqual(parsePersonLine('p:p2 常静 [朋友]', true, false), {
    id: 'p2', name: '常静', circle: '朋友', relation: '', summary: '', ambiguousVia: '',
  })
  assert.deepEqual(parsePersonLine('p:p3 常静 同事', true, false), {
    id: 'p3', name: '常静', circle: '', relation: '同事', summary: '', ambiguousVia: '',
  })
})

test('parsePersonLine 摘要中的冒号保留，只按第一个冒号切', () => {
  const p = parsePersonLine('p:p1 常勇 [家人] 弟弟: 第一段: 带冒号: 还有', true, false)
  assert.equal(p.summary, '第一段: 带冒号: 还有')
  assert.equal(p.relation, '弟弟')
  assert.equal(p.circle, '家人')
})

test('parsePersonLine allowSummary=false 时不切摘要', () => {
  const p = parsePersonLine('p:p1 常勇 [家人] 弟弟: 摘要', false, false)
  assert.equal(p.summary, '')
  assert.equal(p.name, '常勇')
  assert.equal(p.circle, '家人')
  assert.equal(p.relation, '弟弟: 摘要')

  const noColon = parsePersonLine('p:p1 常勇: 摘要', false, false)
  assert.equal(noColon.name, '常勇:')
  assert.equal(noColon.relation, '摘要')
  assert.equal(noColon.summary, '')
})

test('parsePersonLine 解析 ambiguous_via 且不带 summary', () => {
  const p = parsePersonLine('p:p1 常勇 [家人] 弟弟 ambiguous_via=小吴', true, true)
  assert.deepEqual(p, {
    id: 'p1', name: '常勇', circle: '家人', relation: '弟弟', summary: '', ambiguousVia: '小吴',
  })
  const noCircle = parsePersonLine('p:p2 小常 ambiguous_via= 小吴 ', true, true)
  assert.deepEqual(noCircle, {
    id: 'p2', name: '小常', circle: '', relation: '', summary: '', ambiguousVia: '小吴',
  })
  // allowAmbiguous=false 时把 ambiguous_via 当普通关系文本，不提取。
  const notAllowed = parsePersonLine('p:p1 常勇 ambiguous_via=小吴', true, false)
  assert.equal(notAllowed.ambiguousVia, '')
  assert.equal(notAllowed.relation, 'ambiguous_via=小吴')
})

test('parsePersonLine 处理空白/CRLF/多空格', () => {
  const p = parsePersonLine('  p:p1   常勇  [家人]  弟弟:  摘要  \r', true, false)
  assert.deepEqual(p, {
    id: 'p1', name: '常勇', circle: '家人', relation: '弟弟', summary: '摘要', ambiguousVia: '',
  })
})

test('parsePersonLine 未闭合方括号回落无 circle 解析', () => {
  const p = parsePersonLine('p:p1 常勇 [家人 弟弟', true, false)
  assert.equal(p.circle, '')
  assert.equal(p.name, '常勇')
  assert.equal(p.relation, '[家人 弟弟')
})

test('parsePersonLine 空行/非法行返回 null', () => {
  for (const line of ['', '   ', 'hello', 'p:', 'p:p1', 'p: 常勇', 'q:p1 常勇', ' p:']) {
    assert.equal(parsePersonLine(line, true, false), null, `line=${JSON.stringify(line)}`)
  }
  assert.equal(parsePersonLine(undefined, true, false), null)
})

test('parsePeopleLines 多行解析、跳过空/非法行并保留顺序', () => {
  const text = [
    'p:p1 常勇 [家人] 弟弟: 摘要1',
    '',
    'bad line',
    'p:p2 常静 [朋友] 同学',
    'p:p3 常乐',
    'p:',
  ].join('\r\n')
  const items = parsePeopleLines(text)
  assert.deepEqual(items.map(i => i.id), ['p1', 'p2', 'p3'])
  assert.deepEqual(items[0], {
    id: 'p1', name: '常勇', circle: '家人', relation: '弟弟', summary: '摘要1', ambiguousVia: '',
  })
  assert.equal(items[1].summary, '')
  assert.equal(items[2].name, '常乐')
  assert.deepEqual(parsePeopleLines(''), [])
  assert.deepEqual(parsePeopleLines(undefined), [])
})

test('parseResourceZoneLines 解析 event/memory/person/fact/raw 全形态与顺序', () => {
  const text = [
    '#ev1 事件标题',
    '事件摘要第一行',
    '- m:m1 记忆内容',
    '- p:p1 常勇 [家人] CJ 的弟弟: 摘要正文',
    '  - 2026-11-29 · 家庭: 原话一',
    '  - 2026-11-28 · 社交: 原话二',
    '- p:p2 歧义候选 [朋友] 同学 ambiguous_via=小吴',
    'raw line',
    '',
  ].join('\n')
  const items = parseResourceZoneLines(text)
  assert.deepEqual(items, [
    { kind: 'event', id: 'ev1', title: '事件标题', summary: '事件摘要第一行', memories: [] },
    { kind: 'memory', id: 'm1', content: '记忆内容' },
    {
      id: 'p1', name: '常勇', circle: '家人', relation: 'CJ 的弟弟', summary: '摘要正文',
      ambiguousVia: '', kind: 'person', facts: ['2026-11-29 · 家庭: 原话一', '2026-11-28 · 社交: 原话二'],
    },
    {
      id: 'p2', name: '歧义候选', circle: '朋友', relation: '同学', summary: '',
      ambiguousVia: '小吴', kind: 'person', facts: [],
    },
    { kind: 'raw', text: 'raw line' },
  ])
})

test('parseResourceZoneLines 事件无标题/记忆无正文/空输入', () => {
  const items = parseResourceZoneLines([
    '#ev2',
    '只有摘要',
    '- m:m2',
    '- m:m3 正文 带空格',
  ].join('\n'))
  assert.deepEqual(items, [
    { kind: 'event', id: 'ev2', title: '', summary: '只有摘要', memories: [] },
    { kind: 'memory', id: 'm2', content: '' },
    { kind: 'memory', id: 'm3', content: '正文 带空格' },
  ])
  assert.deepEqual(parseResourceZoneLines(''), [])
  assert.deepEqual(parseResourceZoneLines(undefined), [])
})

test('parseResourceZoneLines fact 只挂到最近人物，其他条目会重置', () => {
  const items = parseResourceZoneLines([
    '- p:p1 常勇 [家人] 弟弟: 摘要',
    '  - 事实1',
    '\t- 事实2',
    '- m:m1 记忆',
    '  - 不属于任何人',
    '- p:bad',
    '- p:p2 常静',
    '  - 事实3',
  ].join('\n'))
  assert.equal(items.length, 5)
  assert.deepEqual(items[0].facts, ['事实1', '事实2'])
  assert.deepEqual(items[1], { kind: 'memory', id: 'm1', content: '记忆' })
  assert.deepEqual(items[2], { kind: 'raw', text: '- 不属于任何人' })
  assert.deepEqual(items[3], { kind: 'memory', id: '', content: 'p:bad' })
  assert.equal(items[4].id, 'p2')
  assert.deepEqual(items[4].facts, ['事实3'])
})

test('parseResourceZoneLines 事件摘要只取紧跟事件后的第一条普通行', () => {
  const items = parseResourceZoneLines([
    '#ev1 标题',
    '第一条摘要',
    '第二条普通行',
  ].join('\n'))
  assert.deepEqual(items, [
    { kind: 'event', id: 'ev1', title: '标题', summary: '第一条摘要', memories: [] },
    { kind: 'raw', text: '第二条普通行' },
  ])
})

test('解析结果可 JSON 序列化并含组件渲染所需字段', () => {
  const people = parsePeopleLines('p:p1 常勇 [家人] 弟弟: 摘要')
  const roundTripped = JSON.parse(JSON.stringify(people[0]))
  assert.deepEqual(roundTripped, people[0])
  for (const key of ['id', 'name', 'circle', 'relation', 'summary', 'ambiguousVia']) {
    assert.equal(typeof roundTripped[key], 'string', `people item field ${key}`)
  }

  const zone = parseResourceZoneLines('- p:p1 常勇 [家人] 弟弟: 摘要\n  - 事实')
  const person = JSON.parse(JSON.stringify(zone[0]))
  assert.equal(person.kind, 'person')
  assert.equal(person.id, 'p1')
  assert.equal(person.summary, '摘要')
  assert.equal(person.ambiguousVia, '')
  assert.deepEqual(person.facts, ['事实'])
})

test('parseResourceZoneLines 兼容新记忆行（无 id，主题：正文）', () => {
  const items = parseResourceZoneLines([
    '#e1 事件',
    '摘要',
    '- 习惯：早睡',
    '- 没有主题的正文',
    '- p:p1 常勇',
    '  - 事实',
  ].join('\n'))
  assert.deepEqual(items, [
    { kind: 'event', id: 'e1', title: '事件', summary: '摘要', memories: [] },
    { kind: 'memory', id: '', content: '习惯：早睡' },
    { kind: 'memory', id: '', content: '没有主题的正文' },
    { id: 'p1', name: '常勇', circle: '', relation: '', summary: '', ambiguousVia: '', kind: 'person', facts: ['事实'] },
  ])
})

test('parseEventBlockLines 解析近期摘要分组与更早索引分组', () => {
  const text = [
    '近期事件（含摘要）：',
    '- 生活 [event:e1]',
    '  摘要：第一行 第二行',
    '  - 习惯：早睡',
    '- 老事件 [event:e2]',
    '  摘要：只有摘要',
    '',
    '更早事件（仅标题，问及细节先调 event.get）：',
    '- 旧事 [event:e3]',
    '- 无标题 [event:e4]',
  ].join('\n')
  const items = parseEventBlockLines(text)
  assert.equal(items.length, 4)
  assert.deepEqual(items[0], {
    id: 'e1', title: '生活', mode: 'summary', summary: '第一行 第二行',
    memories: [{ id: '', topic: '', date: '', content: '习惯：早睡' }],
    group: 'summary', groupLabel: '近期事件（含摘要）',
  })
  assert.equal(items[1].id, 'e2')
  assert.equal(items[1].summary, '只有摘要')
  assert.equal(items[2].id, 'e3')
  assert.equal(items[2].mode, 'index')
  assert.equal(items[2].groupLabel, '更早事件（仅标题，问及细节先调 event.get）')
  assert.equal(items[3].title, '无标题')
})

test('parseEventBlockLines 支持空标题事件行', () => {
  const items = parseEventBlockLines('- [event:e1]')
  assert.equal(items.length, 1)
  assert.equal(items[0].id, 'e1')
  assert.equal(items[0].title, '')
  assert.equal(items[0].mode, 'index')
})

test('parseEventBlockLines 兼容旧紧凑格式：有摘要算 summary，空摘要按 index', () => {
  const withSummary = parseEventBlockLines([
    '#e1 生活',
    '旧摘要',
    '- m:m1 习惯: 早睡',
  ].join('\n'))
  assert.deepEqual(withSummary, [{
    id: 'e1', title: '生活', mode: 'summary', summary: '旧摘要',
    memories: [{ id: 'm1', topic: '', date: '', content: '习惯: 早睡' }],
    group: '', groupLabel: '',
  }])
  const empty = parseEventBlockLines('#e2 老事件\n#e3 另一个')
  assert.deepEqual(empty.map(i => [i.id, i.mode, i.summary]), [['e2', 'index', ''], ['e3', 'index', '']])
})

test('parseProfileLines 解析紧凑画像行（值含冒号只切第一个）', () => {
  const items = parseProfileLines('称呼: 小明\n喜好: 跑步: 每周三次\n无冒号行\n')
  assert.deepEqual(items, [
    { key: '称呼', updatedAt: '', source: '', value: '小明', extraAttrs: {} },
    { key: '喜好', updatedAt: '', source: '', value: '跑步: 每周三次', extraAttrs: {} },
    { key: '', updatedAt: '', source: '', value: '无冒号行', extraAttrs: {} },
  ])
})

test('parseMemoryBlockLines 解析紧凑记忆行', () => {
  const items = parseMemoryBlockLines('- 习惯：早睡\n- 自由正文\n')
  assert.deepEqual(items.map(i => i.content), ['习惯：早睡', '自由正文'])
  assert.deepEqual(parseMemoryBlockLines(''), [])
})
