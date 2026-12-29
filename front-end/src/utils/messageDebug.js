// 消息 debug 的纯逻辑：原始 XML 标签高亮 + 资源取舍明细批量 lookup 收集。

export const DEBUG_XML_TAG_RE = /&lt;(\/?)(memories|notes|topics|history|summaries|events|current_datetime|profile|notice|user_query|reminders|recent|conversation-checkpoint|summary|recent-context|resource_zone|people|core_relations|person)&gt;/g

// highlightDebugXmlTags — 对已 HTML 转义的文本给已知检索/资源标签套高亮 span。
export function highlightDebugXmlTags(escapedHtml) {
  return (escapedHtml || '').replace(DEBUG_XML_TAG_RE,
    '<span style="color:var(--color-primary);font-weight:600">&lt;$1$2&gt;</span>')
}

// collectBatchLookupItems — 收集所有尚未查过缓存的 near-miss 资源项；
// person 项必须带当前消息 id（后端据此校验消息归属并只认 active 卡）。
export function collectBatchLookupItems(providers, msgId, lookupCache) {
  const items = []
  for (const prov of (providers || [])) {
    for (const item of (prov.items || [])) {
      if (item.discard_reason && !lookupCache?.[`${prov.name}:${item.id}`]) {
        const entry = { type: prov.name, id: item.id }
        if (prov.name === 'person') entry.message_id = msgId
        items.push(entry)
      }
    }
  }
  return items
}
