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
// #event 行 + 紧随摘要行、- m: 记忆行、- p: 人物行、缩进 - fact 行、其余原样 raw。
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
      if (!p) continue
      const person = { ...p, kind: 'person', facts: [] }
      items.push(person)
      lastPerson = person
      continue
    }
    if (/^\s+- /.test(line) && lastPerson) {
      const factLine = trimmed.slice(2).trim()
      lastPerson.facts.push(factLine)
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
