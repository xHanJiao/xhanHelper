import test from 'node:test'
import assert from 'node:assert/strict'
import { collectBatchLookupItems, highlightDebugXmlTags } from './messageDebug.js'

test('highlightDebugXmlTags 高亮新增人物/资源区标签与既有标签', () => {
  const escaped = '&lt;resource_zone&gt;&lt;/resource_zone&gt;&lt;people&gt;&lt;/people&gt;&lt;core_relations&gt;&lt;/core_relations&gt;&lt;person&gt;&lt;memories&gt;'
  const out = highlightDebugXmlTags(escaped)
  for (const tag of ['resource_zone', '/resource_zone', 'people', '/people', 'core_relations', '/core_relations', 'person', 'memories']) {
    const token = tag.startsWith('/') ? `&lt;${tag}&gt;` : `&lt;${tag}`
    assert.ok(out.includes(`<span style="color:var(--color-primary);font-weight:600">${token}`), `missing highlight for ${tag}: ${out}`)
  }
  assert.equal(
    highlightDebugXmlTags('&lt;person&gt;'),
    '<span style="color:var(--color-primary);font-weight:600">&lt;person&gt;</span>',
  )
})

test('highlightDebugXmlTags 未知标签与普通文本保持原样', () => {
  const escaped = '&lt;unknown&gt; 普通文本 &amp; &lt;user_query&gt;问&lt;/user_query&gt;'
  const out = highlightDebugXmlTags(escaped)
  assert.ok(out.startsWith('&lt;unknown&gt; 普通文本 &amp; '))
  assert.ok(out.includes('<span style="color:var(--color-primary);font-weight:600">&lt;user_query&gt;</span>'))
  assert.ok(out.includes('<span style="color:var(--color-primary);font-weight:600">&lt;/user_query&gt;</span>'))
  assert.equal(highlightDebugXmlTags(''), '')
  assert.equal(highlightDebugXmlTags(undefined), '')
})

test('collectBatchLookupItems 收集未缓存 near-miss，person 项带 message_id', () => {
  const providers = [
    {
      name: 'memory',
      items: [
        { id: 'm1', discard_reason: 'below_threshold' },
        { id: 'm2', discard_reason: 'below_threshold' },
        { id: 'm3' },
      ],
    },
    {
      name: 'person',
      items: [
        { id: 'p1', discard_reason: 'ambiguous_alias' },
        { id: 'p2', discard_reason: 'ambiguous_alias' },
      ],
    },
  ]
  const cache = { 'memory:m2': '已查过' }
  const items = collectBatchLookupItems(providers, 'msg-42', cache)
  assert.deepEqual(items, [
    { type: 'memory', id: 'm1' },
    { type: 'person', id: 'p1', message_id: 'msg-42' },
    { type: 'person', id: 'p2', message_id: 'msg-42' },
  ])
  assert.equal('message_id' in items[0], false)
  assert.equal('message_id' in items[1], true)
})

test('collectBatchLookupItems 空输入/缺 items 返回空数组', () => {
  assert.deepEqual(collectBatchLookupItems([], 'msg', {}), [])
  assert.deepEqual(collectBatchLookupItems(undefined, 'msg', {}), [])
  assert.deepEqual(collectBatchLookupItems([{ name: 'person' }], 'msg', {}), [])
  // 缓存值为空串仍视为未缓存（与原组件 `!lookupCache.value[key]` 判定一致）。
  const items = collectBatchLookupItems(
    [{ name: 'person', items: [{ id: 'p1', discard_reason: 'x' }] }],
    'msg-9',
    { 'person:p1': '' },
  )
  assert.deepEqual(items, [{ type: 'person', id: 'p1', message_id: 'msg-9' }])
})
