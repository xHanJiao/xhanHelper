import test from 'node:test'
import assert from 'node:assert/strict'
import {
  categoryLabel, scenarioLabel, scenarioCategory, isHistoricalSub,
  fmtTokens, fmtCount, fmtMoney, fmtMoneyPrecise, fmtMs, fmtPercent, mergeScenarioRows,
  chartPalette
} from './costLabels.js'

test('label maps known and historical scenarios', () => {
  assert.equal(categoryLabel('main_chat'), '主聊天')
  assert.equal(categoryLabel(''), '未分类（历史）')
  assert.equal(scenarioLabel('annotation_reply'), '批注回复')
  assert.equal(scenarioLabel('compaction'), '摘要压缩')
  assert.equal(scenarioLabel('memory_extract'), '记忆提取（历史）')
  assert.equal(scenarioLabel('theme_analyze'), 'theme_analyze（历史）')
  assert.equal(scenarioLabel(''), '未分类（历史）')
  assert.equal(scenarioCategory('annotation_reply'), 'main_chat')
  assert.equal(scenarioCategory('compaction'), 'main_chat')
  assert.equal(scenarioCategory('image_describe'), 'post_chat')
  assert.equal(scenarioCategory('state_update'), 'reflection')
})

test('historical detection', () => {
  assert.equal(isHistoricalSub('memory_extract'), true)
  assert.equal(isHistoricalSub('state_update'), true)
  assert.equal(isHistoricalSub(''), true)
  assert.equal(isHistoricalSub('re_act_loop'), false)
})

test('formatters keep null / zero safe', () => {
  assert.equal(fmtTokens(null), '0')
  assert.equal(fmtTokens(999), '999')
  assert.equal(fmtTokens(1500), '1.5K')
  assert.equal(fmtTokens(2_500_000), '2.50M')
  assert.equal(fmtCount(1284), '1,284')
  assert.equal(fmtCount(null), '0')
  assert.equal(fmtMoney(null), '¥0.00')
  assert.equal(fmtMoney(1.2), '¥1.20')
  assert.equal(fmtMs(null), '0ms')
  assert.equal(fmtMs(999), '999ms')
  assert.equal(fmtMs(1500), '1.5s')
  assert.equal(fmtPercent(0), '0%')
  assert.equal(fmtPercent(0.0004), '<0.1%')
  assert.equal(fmtPercent(0.003), '0.3%')
  assert.equal(fmtPercent(0.12), '12%')
})

test('mergeScenarioRows matches by key and keeps missing costs at 0', () => {
  const merged = mergeScenarioRows(
    [{ key: 'summary', call_count: 2 }, { key: 're_act_loop', call_count: 5 }],
    [{ key: 'summary', cost: 1.2 }]
  )
  assert.equal(merged[0].cost, 1.2)
  assert.equal(merged[1].cost, 0)
  assert.equal(merged.length, 2)
  assert.equal(merged[0].call_count, 2)
  // 只存在于成本侧的 key 不生成新行
  const extra = mergeScenarioRows([{ key: 'a', call_count: 1 }], [{ key: 'a', cost: 1 }, { key: 'b', cost: 2 }])
  assert.equal(extra.length, 1)
  assert.equal(extra[0].call_count, 1)
  assert.equal(mergeScenarioRows([], null).length, 0)
})

test('chartPalette follows shared design tokens in light and dark themes', () => {
  const oldDocument = globalThis.document
  try {
    globalThis.document = { documentElement: { getAttribute: () => 'light' } }
    const light = chartPalette()
    assert.equal(light.hit, '#2F7D63')
    assert.equal(light.miss, '#B7791F')
    assert.equal(light.output, '#41C9E2')
    assert.equal(light.other, '#8A7A63')
    assert.equal(light.muted, '#3B2E1F38')
    assert.equal(light.text, '#3B2E1FA3')

    globalThis.document = { documentElement: { getAttribute: () => 'dark' } }
    const dark = chartPalette()
    assert.equal(dark.hit, '#92C8B4')
    assert.equal(dark.miss, '#E0B25C')
    assert.equal(dark.other, '#A99A85')
    assert.equal(dark.muted, '#FFFFFF47')
    assert.equal(dark.text, '#FFFFFFA8')
  } finally {
    globalThis.document = oldDocument
  }
})

test('fmtMoneyPrecise handles tiny and rounding boundaries', () => {
  for (const bad of [0, -1, NaN, Infinity, -Infinity, '', null, undefined, 'abc']) {
    assert.equal(fmtMoneyPrecise(bad), '¥0')
  }
  assert.equal(fmtMoneyPrecise(0.0000999), '<¥0.0001')
  assert.equal(fmtMoneyPrecise(0.0001), '¥0.0001')
  assert.equal(fmtMoneyPrecise(0.00423), '¥0.0042')
  assert.equal(fmtMoneyPrecise(0.99994), '¥0.9999')
  assert.equal(fmtMoneyPrecise(0.99996), '¥1.00')
  assert.equal(fmtMoneyPrecise(1), '¥1.00')
  assert.equal(fmtMoneyPrecise('0.5'), '¥0.5000')
  assert.equal(fmtMoneyPrecise(12.345), '¥12.35')
})
