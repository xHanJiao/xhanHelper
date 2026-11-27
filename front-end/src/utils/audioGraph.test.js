import { test } from 'node:test'
import assert from 'node:assert/strict'
import { graphAction } from './audioGraph.js'

test('AudioContext 状态决定重建 / 恢复 / 不动', () => {
  assert.equal(graphAction('interrupted'), 'rebuild')
  assert.equal(graphAction('closed'), 'rebuild')
  assert.equal(graphAction('suspended'), 'resume')
  assert.equal(graphAction('running'), 'ok')
  assert.equal(graphAction(undefined), 'ok')
})
