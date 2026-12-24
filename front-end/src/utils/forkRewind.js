// Fork & Rewind 前端纯逻辑：菜单可用性/顺序、分叉标题、rewind 本地状态归约。
// 文案与 Swift 客户端保持一致（三端统一）。

export const FORK_SUFFIX = '（分叉）'
export const MAX_TITLE_RUNES = 200
export const KEY_COPY = 'copy'
export const KEY_DEBUG = 'debug'
export const KEY_FORK = 'fork'
export const KEY_REWIND = 'rewind'
export const KEY_DIVIDER = 'fork-rewind-divider'

export const LABEL_COPY = '复制内容'
export const LABEL_DEBUG = '调试此消息'
export const LABEL_FORK = '从此消息分叉'
export const LABEL_REWIND = '回退到此消息'
export const REWIND_CONFIRM_TITLE = '回退到此消息？'
export const REWIND_CONFIRM_BODY = '将保留这条消息及之前的内容，之后的消息会被隐藏；当前会话的计划会被清空。此操作无法撤销。'
export const REWIND_CONFIRM_OK = '回退'
export const REWIND_CONFIRM_CANCEL = '取消'
export const TOAST_FORK_OK = '已分叉到新会话'
export const TOAST_REWIND_OK = '已回退到此消息'
export const ERROR_RUNNING = '正在生成，请先停止'

export function runeLen(text) {
  return Array.from(String(text ?? '')).length
}

export function runeSlice(text, max) {
  const arr = Array.from(String(text ?? ''))
  return arr.slice(0, Math.max(0, max)).join('')
}

// 分叉标题：源标题为空时用默认标题「新对话」；先按 (200 - 后缀 rune 数) 截源标题再拼后缀，
// 保证后缀完整且总长 ≤ 200 rune（后端 varchar(200) 上限）。
export function forkTitle(sourceTitle) {
  const source = String(sourceTitle ?? '').trim() || '新对话'
  const limit = MAX_TITLE_RUNES - runeLen(FORK_SUFFIX)
  return runeSlice(source, limit) + FORK_SUFFIX
}

export function forkPath(conversationId) {
  return `/api/conversations/${conversationId}/fork`
}

export function rewindPath(conversationId) {
  return `/api/conversations/${conversationId}/rewind`
}

export function forkRequestBody(messageId, title) {
  const body = { message_id: messageId }
  if (title) body.title = title
  return body
}

export function rewindRequestBody(messageId) {
  return { message_id: messageId }
}

export function chatPath(conversationId) {
  return `/chat/${conversationId}`
}

// 分叉成功后写入会话列表的本地条目（字段形状与列表接口一致）。
export function forkListEntry(res) {
  return {
    id: res.id,
    title: res.title || '新对话',
    mode: res.mode || 'work',
    agent_id: res.agent_id ?? null,
    agent_name: res.agent_name || '',
    ephemeral: res.ephemeral === true,
    is_default: res.is_default === true,
    forked_from_conversation_id: res.forked_from_conversation_id,
    forked_from_message_id: res.forked_from_message_id,
    created_at: res.created_at,
    updated_at: res.updated_at
  }
}

// 离开源会话去分叉时暂存未发内容；无内容返回 null（不建空 stash）。
export function createComposerStash({ text = '', images = [], pendingSends = [], queuePaused = false } = {}) {
  if (!text && !images.length && !pendingSends.length) return null
  return {
    text,
    images: [...images],
    pendingSends: pendingSends.map(p => ({ ...p })),
    queuePaused: !!queuePaused
  }
}

export function restoreComposerStash(stash) {
  if (!stash) return null
  return {
    text: stash.text || '',
    images: [...(stash.images || [])],
    pendingSends: (stash.pendingSends || []).map(p => ({ ...p })),
    queuePaused: !!stash.queuePaused
  }
}

// 只有 stash 被丢弃（覆盖/卸载）时才释放图片预览 URL；分叉转移所有权时不得提前 revoke。
export function disposeComposerStash(stash, revoke) {
  if (!stash) return
  for (const item of stash.images || []) {
    if (item?.preview && typeof revoke === 'function') revoke(item.preview)
  }
}

// 临时/本地消息 ID（未落库、流式临时项或语音临时项）不能作为 fork/rewind 边界。
export function isRealMessageId(id) {
  if (typeof id !== 'string') return false
  const v = id.trim()
  if (!v) return false
  if (/^\d+$/.test(v)) return false
  if (/^(local|pending|temp|voice)[_-]/.test(v)) return false
  if (v === '__streaming__') return false
  return true
}

// 构造用户消息右键/长按菜单选项（顺序/文案/禁用态与 Swift 端一致）。
export function buildMessageMenuItems({
  message = {},
  isAdmin = false,
  isMobile = false,
  isHistory = true,
  isEphemeral = false,
  isStreaming = false,
  busy = false
} = {}) {
  const options = [{ label: LABEL_COPY, key: KEY_COPY }]
  const isUser = message.role === 'user'
  // 既有调试入口：仅用户消息 + 管理员 + 非移动端
  if (isUser && isAdmin && !isMobile) {
    options.push({ label: LABEL_DEBUG, key: KEY_DEBUG })
  }
  if (!isUser || !isHistory || !isRealMessageId(message.id)) {
    return options
  }
  const disabled = !!isStreaming || !!busy
  const showFork = !isEphemeral
  options.push({ type: 'divider', key: KEY_DIVIDER })
  if (showFork) {
    options.push({ label: LABEL_FORK, key: KEY_FORK, disabled })
  }
  options.push({ label: LABEL_REWIND, key: KEY_REWIND, disabled, danger: true })
  return options
}

// Rewind 成功后的本地状态归约（输入框草稿由调用方保留，不在此对象内）。
export function applyRewindReset(state = {}) {
  return {
    ...state,
    pendingSends: [],
    queuePaused: false,
    error: null,
    planNodes: {},
    planEdges: []
  }
}
