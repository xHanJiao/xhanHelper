// 人物卡行解析（消息 debug 的 system <people>/<core_relations> 与当轮 <resource_zone> 共用）。
// 纯函数：不碰 DOM，便于单测；格式固定，空字段省略。

// parsePersonLine — 解析 "p:<id> <name>[circle] <relation>[: <summary>]"（circle/relation/summary 可省）。
export function parsePersonLine(line, allowSummary, allowAmbiguous) {
  const trimmed = (line || '').trim()
  if (!trimmed.startsWith('p:')) return null
  const rest = trimmed.slice(2)
  const sp = rest.indexOf(' ')
  if (sp < 0) return null
  const id = rest.slice(0, sp).trim()
  if (!id) return null
  let remain = rest.slice(sp + 1).trim()
  let ambiguousVia = ''
  if (allowAmbiguous) {
    const ai = remain.indexOf(' ambiguous_via=')
    if (ai >= 0) { ambiguousVia = remain.slice(ai + ' ambiguous_via='.length).trim(); remain = remain.slice(0, ai).trim() }
  }
  let summary = ''
  if (allowSummary && !ambiguousVia) {
    const ci = remain.indexOf(':')
    if (ci >= 0) { summary = remain.slice(ci + 1).trim(); remain = remain.slice(0, ci).trim() }
  }
  let circle = ''
  let name = ''
  let relation = ''
  const lb = remain.indexOf('[')
  if (lb >= 0) {
    const rb = remain.indexOf(']', lb)
    if (rb > lb) {
      circle = remain.slice(lb + 1, rb).trim()
      name = remain.slice(0, lb).trim()
      relation = remain.slice(rb + 1).trim()
    }
  }
  if (!name) {
    // 无 circle：首 token 视为名字，其余为关系
    const sp2 = remain.indexOf(' ')
    if (sp2 < 0) { name = remain.trim() } else { name = remain.slice(0, sp2).trim(); relation = remain.slice(sp2 + 1).trim() }
  }
  return { id, name: name || id, circle, relation, summary, ambiguousVia }
}

export function parsePeopleLines(text) {
  const items = []
  for (const raw of (text || '').split('\n')) {
    const p = parsePersonLine(raw, true, false)
    if (p) items.push(p)
  }
  return items
}

// parseResourceZoneLines — 解析 <resource_zone> 行级内容：
// #event 行 + 紧随摘要行、- m: 旧记忆行 / - 主题：正文 新记忆行、- p: 人物行、缩进 - fact 行、其余原样 raw。
// 无前缀记忆行与旧 - m: / - p: 前缀靠首词区分（内容以 m:/p: 开头会被当作旧 id/人物解析，已知歧义）。
export function parseResourceZoneLines(text) {
  const items = []
  let lastPerson = null
  for (const raw of (text || '').split('\n')) {
    const line = raw.replace(/\r/g, '')
    const trimmed = line.trim()
    if (!trimmed) continue
    if (trimmed.startsWith('#') && !line.startsWith(' ')) {
      const m = trimmed.slice(1).match(/^(\S+)(?:\s+(.*))?$/)
      if (m) {
        const ev = { kind: 'event', id: m[1], title: m[2] || '', summary: '', memories: [] }
        items.push(ev)
        lastPerson = null
        continue
      }
    }
    if (trimmed.startsWith('- m:')) {
      const rest = trimmed.slice(4).trim()
      const sp = rest.indexOf(' ')
      const id = sp >= 0 ? rest.slice(0, sp) : rest
      const body = sp >= 0 ? rest.slice(sp + 1).trim() : ''
      items.push({ kind: 'memory', id, content: body })
      lastPerson = null
      continue
    }
    if (trimmed.startsWith('- p:')) {
      const p = parsePersonLine(trimmed.slice(2), true, true)
      if (p) {
        const person = { ...p, kind: 'person', facts: [] }
        items.push(person)
        lastPerson = person
        continue
      }
      // 不成形的 - p: 行继续落到下方普通 - 行（无前缀记忆行可能与 - m:/- p: 开头撞头，已知歧义）。
    }
    if (/^[ \t]+- /.test(line) && lastPerson) {
      const factLine = trimmed.slice(2).trim()
      lastPerson.facts.push(factLine)
      continue
    }
    if (!/^[ \t]/.test(line) && trimmed.startsWith('- ')) {
      items.push({ kind: 'memory', id: '', content: trimmed.slice(2).trim() })
      lastPerson = null
      continue
    }
    // 事件摘要行（紧跟在 #event 行后）
    const last = items[items.length - 1]
    if (last && last.kind === 'event' && !last.summary) {
      last.summary = trimmed
      continue
    }
    items.push({ kind: 'raw', text: trimmed })
  }
  return items
}

// parseEventBlockLines — 解析 system <events> 紧凑行格式（旧版 XML 子元素形态仍由组件自身兼容）：
// 分组标题（近期事件/更早事件）、- 标题 [event:id]、  摘要：正文、  - 主题：正文。
export function parseEventBlockLines(text) {
  const items = []
  let group = ''
  let groupLabel = ''
  let current = null
  for (const raw of (text || '').split('\n')) {
    const line = raw.replace(/\r/g, '')
    const trimmed = line.trim()
    if (!trimmed) continue
    if (trimmed.startsWith('近期事件')) {
      group = 'summary'
      groupLabel = trimmed.replace(/：$/, '')
      current = null
      continue
    }
    if (trimmed.startsWith('更早事件')) {
      group = 'index'
      groupLabel = trimmed.replace(/：$/, '')
      current = null
      continue
    }
    const head = trimmed.match(/^- (.*?)\s*\[event:([^\]]+)\]$/)
    if (head && !/^[ \t]/.test(line)) {
      current = {
        id: head[2].trim(), title: head[1].trim(), mode: group || 'summary',
        summary: '', memories: [], group, groupLabel,
      }
      items.push(current)
      continue
    }
    // 兼容旧紧凑格式：#id 标题 / 摘要行 / - m:id 记忆行
    const legacyHead = trimmed.match(/^#(\S+)(?:\s+(.*))?$/)
    if (legacyHead && !/^[ \t]/.test(line)) {
      current = {
        id: legacyHead[1], title: legacyHead[2] || '', mode: group || 'summary',
        summary: '', memories: [], group, groupLabel,
      }
      items.push(current)
      continue
    }
    if (!current) continue
    if (trimmed.startsWith('- m:')) {
      const rest = trimmed.slice(4).trim()
      const sp = rest.indexOf(' ')
      const id = sp >= 0 ? rest.slice(0, sp) : rest
      const content = sp >= 0 ? rest.slice(sp + 1).trim() : ''
      current.memories.push({ id, topic: '', date: '', content })
      continue
    }
    if (/^[ \t]+- /.test(line)) {
      current.memories.push({ id: '', topic: '', date: '', content: trimmed.slice(2).trim() })
      continue
    }
    if (trimmed.startsWith('摘要：')) {
      current.summary = trimmed.slice('摘要：'.length).trim()
      continue
    }
    if (!current.summary) current.summary = trimmed
    else current.summary += ' ' + trimmed
  }
  // 旧格式没有分组/模式信息：有摘要文本才算 summary，否则按 index 展示，避免空卡打「摘要」标。
  for (const it of items) {
    if (!it.group) it.mode = it.summary ? 'summary' : 'index'
  }
  return items
}

// parseProfileLines — 解析 system <profile> 紧凑行（`字段: 值`；旧 XML <field> 形态由组件兼容）。
export function parseProfileLines(text) {
  const items = []
  for (const raw of (text || '').split('\n')) {
    const trimmed = raw.replace(/\r/g, '').trim()
    if (!trimmed) continue
    const ci = trimmed.indexOf(':')
    const key = ci >= 0 ? trimmed.slice(0, ci).trim() : ''
    const value = ci >= 0 ? trimmed.slice(ci + 1).trim() : trimmed
    items.push({ key, updatedAt: '', source: '', value, extraAttrs: {} })
  }
  return items
}

// parseMemoryBlockLines — 解析 system <memories> 紧凑行（`- 主题：正文` / `- 正文`）。
export function parseMemoryBlockLines(text) {
  const items = []
  for (const raw of (text || '').split('\n')) {
    const trimmed = raw.replace(/\r/g, '').trim()
    if (!trimmed) continue
    const content = trimmed.startsWith('- ') ? trimmed.slice(2).trim() : trimmed
    items.push({ topic: '', date: '', score: 0, content, extraAttrs: {} })
  }
  return items
}
