import test from 'node:test'
import assert from 'node:assert/strict'
import { resolveDataState } from './dataState.js'

test('resolveDataState: 四态矩阵', () => {
  assert.equal(resolveDataState({ loading: true, error: '', empty: true }), 'loading')
  assert.equal(resolveDataState({ loading: true, error: '旧错误', empty: true }), 'loading')
  assert.equal(resolveDataState({ loading: false, error: '加载失败', empty: true }), 'error')
  assert.equal(resolveDataState({ loading: false, error: '', empty: true }), 'empty')
  assert.equal(resolveDataState({ loading: false, error: '', empty: false }), 'content')
  assert.equal(resolveDataState({ loading: true, error: '', empty: false }), 'content')
  assert.equal(resolveDataState({ loading: false, error: '加载失败', empty: false }), 'content')
})

test('resolveDataState: empty 必填且必须布尔（不静默当 content）', () => {
  for (const bad of [undefined, 'true', 1, null, 0, '']) {
    assert.throws(
      () => resolveDataState({ loading: false, error: '', empty: bad }),
      TypeError
    )
  }
  assert.throws(() => resolveDataState(), TypeError)
})
