import test from 'node:test'
import assert from 'node:assert/strict'
import { ARTIFACT_FRAME_SANDBOX, buildArtifactFrame, createFrameLoadGuard } from './artifactFrame.js'

test('F-01 render-url 构建 sandbox iframe：只给 allow-scripts，无 allow 属性', () => {
  const frame = buildArtifactFrame({
    url: 'https://content.xhanx.cn/a/abc?t=tok',
    effective_js: true,
    policy_version: 1
  }, '标题')
  assert.equal(frame.src, 'https://content.xhanx.cn/a/abc?t=tok')
  assert.equal(frame.title, '标题')
  assert.equal(frame.sandbox, 'allow-scripts')
  assert.equal(frame.referrerpolicy, 'no-referrer')
  assert.ok(!frame.sandbox.includes('allow-same-origin'))
  assert.ok(!frame.sandbox.includes('allow-forms'))
  assert.ok(!frame.sandbox.includes('allow-popups'))
  assert.ok(!('allow' in frame))
  assert.equal(frame.effectiveJs, true)
  assert.equal(frame.policyVersion, 1)
})

test('buildArtifactFrame: 缺 url / 非对象拒收；缺省字段按 0/禁 JS 处理', () => {
  assert.throws(() => buildArtifactFrame(null))
  assert.throws(() => buildArtifactFrame({}))
  assert.throws(() => buildArtifactFrame({ url: '   ' }))
  const frame = buildArtifactFrame({ url: 'https://content.xhanx.cn/a/x?t=1' })
  assert.equal(frame.effectiveJs, false)
  assert.equal(frame.policyVersion, 0)
  assert.equal(ARTIFACT_FRAME_SANDBOX, 'allow-scripts')
})

test('F-04 非首次 load 复位：首次 loaded，第二次 reset；重新打开必须重新取 render-url', () => {
  const guard = createFrameLoadGuard()
  assert.equal(guard.onLoad(), 'loaded')
  assert.equal(guard.onLoad(), 'reset')
  assert.equal(guard.onLoad(), 'reset')
  assert.equal(guard.loadCount, 3)
  guard.reset()
  assert.equal(guard.onLoad(), 'loaded')
  assert.equal(guard.loadCount, 1)
})
