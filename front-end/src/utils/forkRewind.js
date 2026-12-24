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

// 仅 blob: 本地预览需要 revoke；同源 /api/images/<id>/file 跳过（无害 no-op，不依赖调用方）。
export function revokeBlobPreview(preview, revoke = URL.revokeObjectURL) {
  if (typeof preview !== 'string' || !preview.startsWith('blob:')) return false
  if (typeof revoke === 'function') revoke(preview)
  return true
}

// 只有 stash 被丢弃（覆盖/卸载）时才释放图片预览 URL；分叉转移所有权时不得提前 revoke。
export function disposeComposerStash(stash, revoke) {
  if (!stash) return
  for (const item of stash.images || []) {
    revokeBlobPreview(item?.preview, revoke)
  }
}

// Fork 种子：目标 user 消息的正文 + 已上传 image_ids（数组或 JSON 字符串；非法 JSON 记日志按空图处理）。
export function forkSeedFromMessage(message = {}) {
  const text = typeof message?.content === 'string'
    ? message.content
    : (message?.content == null ? '' : String(message.content))
  let raw = message?.imageIds ?? message?.image_ids
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    if (!trimmed) {
      raw = []
    } else {
      try {
        raw = JSON.parse(trimmed)
      } catch (e) {
        console.error('Failed to parse fork seed image_ids', e)
        raw = []
      }
    }
  }
  const seen = new Set()
  const imageIds = []
  if (Array.isArray(raw)) {
    for (const value of raw) {
      if (typeof value !== 'string') continue
      const id = value.trim()
      if (!id || seen.has(id)) continue
      seen.add(id)
      imageIds.push(id)
    }
  }
  return { text, imageIds }
}

// Fork 种子图片项：复用已有 imageId（status done、同源预览 URL），不创建 blob、不入 uploadQueue。
export function buildForkSeedDraftImages(imageIds = [], startSeq = 0) {
  const items = []
  const seen = new Set()
  let seq = Number.isFinite(startSeq) ? startSeq : 0
  for (const value of Array.isArray(imageIds) ? imageIds : []) {
    if (typeof value !== 'string') continue
    const imageId = value.trim()
    if (!imageId) continue
    const key = `image:${imageId}`
    if (seen.has(key)) continue
    seen.add(key)
    seq += 1
    items.push({
      id: seq,
      key,
      name: `${imageId}.png`,
      preview: `/api/images/${imageId}/file`,
      status: 'done',
      imageId,
      error: '',
      notified: false
    })
  }
  return items
}

// 离开当前会话去往 nextConvId 时，种子 composer 需清空（active 非空且目标不是它）。
export function shouldClearForkSeedComposer(activeSeedConvId, nextConvId) {
  return !!activeSeedConvId && activeSeedConvId !== nextConvId
}

// 消费目标会话的 pending 种子：只在输入为空时应用；消费一次，非空输入丢弃不覆盖。
export function consumeForkSeed(pendingSeeds, convId, { hasInput = false, log = console.warn } = {}) {
  if (!pendingSeeds || !convId || !pendingSeeds.has(convId)) return { seed: null, applied: false }
  const seed = pendingSeeds.get(convId)
  pendingSeeds.delete(convId)
  if (hasInput) {
    if (typeof log === 'function') log('[fork] discard seed because composer is not empty', convId)
    return { seed: null, applied: false }
  }
  return { seed, applied: true }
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
