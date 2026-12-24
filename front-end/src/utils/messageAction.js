// 用户消息操作栏纯逻辑：时间格式、单条成本文案、批量成本请求参数。
import { fmtMoneyPrecise } from './costLabels.js'
import { isRealMessageId } from './forkRewind.js'

function pad2(n) {
  return String(n).padStart(2, '0')
}

// 今天 / 昨天用相对日，同年 MM-DD HH:mm，跨年 YYYY-MM-DD HH:mm；非法/缺失返回空串。
export function formatMessageTime(value, now = new Date()) {
  if (!value) return ''
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return ''
  const base = now instanceof Date ? now : new Date(now)
  if (Number.isNaN(base.getTime())) return ''
  const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
  const dayStart = (x) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime()
  const diffDays = Math.round((dayStart(base) - dayStart(d)) / 86400000)
  if (diffDays === 0) return `今天，${hm}`
  if (diffDays === 1) return `昨天，${hm}`
  if (d.getFullYear() === base.getFullYear()) {
    return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${hm}`
  }
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${hm}`
}

// 单条成本摘要 -> 操作栏展示：有计价显示金额；只有未定价显示「未定价」；无记录返回 null。
export function formatMessageCost(cost) {
  if (!cost || typeof cost !== 'object') return null
  const unpriced = Array.isArray(cost.unpriced_models)
    ? cost.unpriced_models.filter((m) => typeof m === 'string' && m)
    : []
  const calls = Number(cost.calls) || 0
  if (calls > 0) {
    return { text: fmtMoneyPrecise(cost.total), unpricedModels: unpriced }
  }
  if (unpriced.length > 0) return { text: '未定价', unpricedModels: unpriced }
  return null
}

// 批量成本请求路径：只保留真实 user 消息 ID（去重）；无有效 ID 返回 null。
export function buildMessageCostsPath(conversationId, messages = []) {
  if (!conversationId) return null
  const seen = new Set()
  const ids = []
  for (const m of messages) {
    if (!m || m.role !== 'user' || !isRealMessageId(m.id) || seen.has(m.id)) continue
    seen.add(m.id)
    ids.push(m.id)
  }
  if (!ids.length) return null
  return `/api/conversations/${encodeURIComponent(conversationId)}/message-costs?ids=${encodeURIComponent(ids.join(','))}`
}
