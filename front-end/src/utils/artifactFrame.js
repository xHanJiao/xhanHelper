// 灵阅 Web 渲染的纯逻辑：render-url → sandbox iframe 参数 + 非首次 load 复位。
// 安全边界：iframe sandbox 只有 allow-scripts（不透明源）；不加 allow-same-origin / forms /
// popups / modals / downloads / top-navigation，也不传 allow 属性。
export const ARTIFACT_FRAME_SANDBOX = 'allow-scripts'

// normalizeRenderURL — 校验 render-url 响应（后端字段 effective_js / policy_version / url）。
// 返回可直接绑定到 iframe 的视图模型；非法响应抛错由调用方走 DataState。
export function buildArtifactFrame(res, title = '灵阅') {
  const url = typeof res?.url === 'string' ? res.url.trim() : ''
  if (!url) throw new Error('render-url 缺少 url')
  return {
    src: url,
    title: title || '灵阅',
    sandbox: ARTIFACT_FRAME_SANDBOX,
    referrerpolicy: 'no-referrer',
    effectiveJs: res?.effective_js === true,
    policyVersion: Number.isInteger(res?.policy_version) ? res.policy_version : 0
  }
}

// createFrameLoadGuard — 只允许首次 load；后续 load（页面自导航离开内容域/刷新）返回 reset。
// 重新打开必须重新调用 render-url 取新 token（TTL 60s，不能复用旧 src），调用 reset() 开始新一轮。
export function createFrameLoadGuard() {
  let loads = 0
  return {
    onLoad() {
      loads += 1
      return loads > 1 ? 'reset' : 'loaded'
    },
    reset() {
      loads = 0
    },
    get loadCount() {
      return loads
    }
  }
}
