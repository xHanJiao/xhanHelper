import MarkdownIt from 'markdown-it'

// 全站统一的聊天/文档 Markdown 渲染配置。
// html: false —— 模型输出不直接当 HTML 执行；换行交给段落，避免把列表撑开。
const md = new MarkdownIt({ html: false, breaks: false, linkify: true })

// 内链 xhanhelper://document/<id> 走应用内路由（点击由容器代理，见 MessageBubble 的 handleBubbleClick）；
// 外链一律新窗口 + noopener。
md.renderer.rules.link_open = (tokens, idx, options, env, self) => {
  const token = tokens[idx]
  const href = token.attrGet('href') || ''
  const internal = href.match(/^xhanhelper:\/\/document\/(.+)$/)
  // 站内路径也走路由（模型两种写法都会出现：xhanhelper://document/<id> 或 /documents/<id>）
  const localPath = href.match(/^\/(documents|artifacts|chat)(\/|$)/)
  if (internal) {
    token.attrSet('data-route', `/documents/${internal[1]}`)
    token.attrSet('href', '#')
  } else if (localPath) {
    token.attrSet('data-route', href)
  } else if (/^https?:/i.test(href)) {
    token.attrSet('target', '_blank')
    token.attrSet('rel', 'noopener noreferrer')
  }
  return self.renderToken(tokens, idx, options)
}

// 表格太宽时横滑，不要把整条消息撑破（窄屏必踩）
md.renderer.rules.table_open = () => '<div class="table-wrap"><table>'
md.renderer.rules.table_close = () => '</table></div>'

// 代码块右上角复制按钮。v-html 里挂不了事件，点击由 App.vue 的全局代理处理。
// 导出 PDF 时传 env.noCopy，避免把按钮印进文档。
md.renderer.rules.fence = (tokens, idx, options, env) => {
  const token = tokens[idx]
  const langName = (token.info || '').trim().split(/\s+/)[0]
  const lang = langName ? ` class="language-${md.utils.escapeHtml(langName)}"` : ''
  const code = `<pre><code${lang}>${md.utils.escapeHtml(token.content)}</code></pre>`
  if (env?.noCopy) return code
  return `<div class="code-block"><button type="button" class="code-copy" data-code-copy>复制</button>${code}</div>`
}


// 文档正文图片白名单（F-05）：只允许自有公开图 /images/<file>、历史私有图 /api/images/...、
// 以及栅格 data:image base64；外链/相对路径/svg 不渲染成 img（占位 alt 文本），避免浏览器直接外链请求。
export function isAllowedDocumentImageSrc(src) {
  if (typeof src !== 'string') return false
  const s = src.trim()
  if (/^data:image\/(png|jpeg|jpg|gif|webp|avif);base64,[a-z0-9+/=\s]+$/i.test(s)) return true
  if (s.startsWith('/images/')) {
    const rest = s.slice('/images/'.length)
    return rest.length > 0 && !rest.includes('..') && !rest.includes('/') && !rest.includes('\\') && /^[A-Za-z0-9._%-]+$/.test(rest)
  }
  if (s.startsWith('/api/images/')) {
    return !s.includes('..') && !s.includes('\\') && !/\s/.test(s)
  }
  return false
}

const defaultImageRule = md.renderer.rules.image || ((tokens, idx, options, env, self) => self.renderToken(tokens, idx, options))

md.renderer.rules.image = (tokens, idx, options, env, self) => {
  const token = tokens[idx]
  const src = token.attrGet('src') || ''
  if (isAllowedDocumentImageSrc(src)) {
    return defaultImageRule(tokens, idx, options, env, self)
  }
  const alt = token.content || (token.children || []).map((c) => c.content || '').join('')
  return `<span class="img-blocked">${md.utils.escapeHtml(alt || '图片')}</span>`
}

export default md
