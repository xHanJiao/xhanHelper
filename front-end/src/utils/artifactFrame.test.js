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

test('canonical 守卫脚本语法有效、storage shim 单实例、WebRTC/WebTransport 被禁用', async () => {
  const fs = await import('node:fs')
  const { fileURLToPath } = await import('node:url')
  const guardPath = fileURLToPath(new URL('../../../server/internal/util/htmlpolicy/guard.go', import.meta.url))
  const src = fs.readFileSync(guardPath, 'utf8')
  const m = src.match(/const guardScript = `([\s\S]*?)`/)
  assert.ok(m, 'guard.go 应包含 guardScript')
  const guard = m[1]
  assert.ok(!guard.includes('</script'), '守卫脚本不能包含 </script')
  const win = { RTCPeerConnection: function () {}, webkitRTCPeerConnection: function () {}, WebTransport: function () {} }
  const doc = { addEventListener() {}, cookie: '' }
  function HTMLInputElement() {}
  // 语法错误会在这里抛出（reviewer/探针抓过 catch 块缺花括号）
  const fn = new Function('window', 'document', 'HTMLInputElement', 'Promise', guard)
  fn(win, doc, HTMLInputElement, Promise)
  assert.equal(win.RTCPeerConnection, undefined)
  assert.equal(win.webkitRTCPeerConnection, undefined)
  assert.equal(win.WebTransport, undefined)
  win.localStorage.setItem('k', 'v')
  assert.equal(win.localStorage.getItem('k'), 'v')
  assert.equal(win.localStorage.length, 1)
  assert.equal(win.sessionStorage.getItem('k'), null)
  assert.equal(guard.includes("localStorage"), true)
})
