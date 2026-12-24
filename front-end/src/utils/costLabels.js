// 成本中心共享 label / 格式化 / 图表色板。纯逻辑，便于 node --test。

export const CATEGORY_LABELS = {
  main_chat: '主聊天',
  post_chat: '后处理',
  reflection: '反思（历史）',
  tool: '工具',
  admin: '管理',
  '': '未分类（历史）'
}

export const SUBCATEGORY_LABELS = {
  re_act_loop: '主聊天 ReAct',
  verify: '幻觉验证',
  title: '标题生成',
  sub_agent_run: '子代理',
  annotation_reply: '批注回复',
  compaction: '摘要压缩',
  summary: '会话摘要',
  event_assemble: '事件拼装',
  profile_extract: '画像提取',
  profile_cold_start: '画像冷启动',
  profile_rewrite: '画像周整合',
  image_describe: '图片描述',
  reminder_gen: '提醒生成',
  record_memory: '记录记忆',
  agent_summary: '智能体摘要',
  memory_extract: '记忆提取（历史）',
  replay: '对话重放（历史）',
  eval_prelabel: '评测预标注（历史）',
  '': '未分类（历史）'
}

const HISTORICAL_SUBS = new Set([
  'memory_extract', 'replay', 'eval_prelabel', 'theme_discover_conv',
  'theme_discover_stats', 'theme_analyze', 'state_verify', 'state_update'
])

export function categoryLabel(key) {
  return CATEGORY_LABELS[key] || key || '未分类（历史）'
}

export function scenarioLabel(key) {
  if (SUBCATEGORY_LABELS[key]) return SUBCATEGORY_LABELS[key]
  if (!key) return '未分类（历史）'
  if (key.startsWith('theme_') || key.startsWith('state_')) return `${key}（历史）`
  return key
}

export function isHistoricalSub(key) {
  return !key || HISTORICAL_SUBS.has(key) || key.startsWith('theme_') || key.startsWith('state_')
}

const SUB_CATEGORY = {
  re_act_loop: 'main_chat',
  verify: 'main_chat',
  title: 'main_chat',
  sub_agent_run: 'main_chat',
  annotation_reply: 'main_chat',
  compaction: 'main_chat',
  summary: 'post_chat',
  event_assemble: 'post_chat',
  profile_extract: 'post_chat',
  profile_cold_start: 'post_chat',
  profile_rewrite: 'post_chat',
  image_describe: 'post_chat',
  memory_extract: 'post_chat',
  reminder_gen: 'tool',
  record_memory: 'tool',
  agent_summary: 'admin',
  replay: 'admin',
  eval_prelabel: 'admin'
}

export function scenarioCategory(key) {
  const k = key || ''
  if (k.startsWith('theme_') || k.startsWith('state_')) return 'reflection'
  return SUB_CATEGORY[k] || ''
}

export function chartPalette() {
  const dark = typeof document !== 'undefined' && document.documentElement.getAttribute('data-theme') === 'dark'
  return {
    hit: dark ? '#92C8B4' : '#2F7D63',
    miss: dark ? '#E0B25C' : '#B7791F',
    output: dark ? '#41C9E2' : '#41C9E2',
    other: dark ? '#A99A85' : '#8A7A63',
    muted: dark ? 'rgba(255,255,255,0.28)' : 'rgba(59,46,31,0.22)',
    text: dark ? 'rgba(255,255,255,0.66)' : 'rgba(59,46,31,0.64)'
  }
}

export function fmtTokens(n) {
  const v = Number(n) || 0
  if (v >= 1e6) return (v / 1e6).toFixed(2) + 'M'
  if (v >= 1e3) return (v / 1e3).toFixed(1) + 'K'
  return v.toLocaleString()
}

export function fmtCount(n) {
  return (Number(n) || 0).toLocaleString()
}

export function fmtMoney(n) {
  return '¥' + (Number(n) || 0).toFixed(2)
}

// 单条消息消耗金额：极小值给下限提示，1 元内保留 4 位，≥1 元保留 2 位。
export function fmtMoneyPrecise(n) {
  const v = Number(n)
  if (!Number.isFinite(v) || v <= 0) return '¥0'
  if (v < 0.0001) return '<¥0.0001'
  if (v < 0.99995) return '¥' + v.toFixed(4)
  return '¥' + v.toFixed(2)
}

export function fmtMs(ms) {
  const v = Number(ms) || 0
  if (v >= 1000) return (v / 1000).toFixed(1) + 's'
  return Math.round(v) + 'ms'
}

export function fmtPercent(rate) {
  const v = (Number(rate) || 0) * 100
  if (v > 0 && v < 0.05) return '<0.1%'
  if (v > 0 && v < 1) return v.toFixed(1) + '%'
  return v.toFixed(0) + '%'
}

// 把 stats 的场景行与 expense 的子类成本按 key 合并。任一侧缺失都保留另一端。
export function mergeScenarioRows(groups, subCategories) {
  const cost = new Map((subCategories || []).map(r => [r.key, r.cost || 0]))
  return (groups || []).map(g => ({ ...g, cost: cost.get(g.key) || 0 }))
}
