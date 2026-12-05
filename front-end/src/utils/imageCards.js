// 生图卡片的纯状态合并逻辑：SSE 逐张到达、tool_result 确认、done 收尾都走这里。
// 不依赖 Vue，便于 node --test 单独验。

export function imageCardStatus(card) {
  if (card?.status) return card.status
  return card?.available === false ? 'unavailable' : 'ready'
}

export function normalizeImageCard(card, status) {
  return {
    ...card,
    status: status || card?.status || (card?.available === false ? 'unavailable' : 'ready')
  }
}

// 按 id 合并：后到的覆盖，保持首次出现顺序。
export function mergeImageCardList(base = [], incoming = []) {
  const out = [...base]
  const idx = new Map(out.map((c, i) => [c.id, i]))
  for (const raw of incoming) {
    const card = normalizeImageCard(raw)
    if (!card.id) continue
    if (idx.has(card.id)) {
      out[idx.get(card.id)] = card
      continue
    }
    idx.set(card.id, out.length)
    out.push(card)
  }
  return out
}

// image_card 逐张进度：占位卡（pending:<tool_call_id>）原地换成真卡，没有占位就追加。
export function applyImageCardEvent(list = [], toolCallId, card) {
  if (!card?.id) return list
  const pendingID = toolCallId ? `pending:${toolCallId}` : ''
  const next = normalizeImageCard(card)
  const at = list.findIndex((c) => c.id === next.id || (pendingID && c.id === pendingID))
  if (at < 0) return [...list, next]
  return list.map((c, i) => (i === at ? next : c))
}

// tool_result 确认：成功用权威卡片替换占位；失败把占位标成 error。
export function applyImageToolResult(list = [], toolCallId, success, cards, error) {
  if (!toolCallId) return list
  const pendingID = `pending:${toolCallId}`
  const at = list.findIndex((c) => c.id === pendingID)
  const incoming = (Array.isArray(cards) ? cards : []).map((c) => normalizeImageCard(c))

  if (at >= 0) {
    if (success && incoming.length) {
      return [...list.slice(0, at), ...incoming, ...list.slice(at + 1)]
    }
    if (success) {
      // 契约漂移（成功但没有卡片）不能把 spinner 留到 done，直接标失败。
      return list.map((c, i) => (i === at ? { ...c, status: 'error', error: '未收到图片' } : c))
    }
    return list.map((c, i) => (i === at ? { ...c, status: 'error', error: error || '生成失败' } : c))
  }
  // 逐张事件已经把占位替换掉了：按 id 去重补一次（tool_result 是权威值）。
  if (success && incoming.length) return mergeImageCardList(list, incoming)
  return list
}

// 停止 / 断流 / done 未确认：把还在转的卡标失败，别留 spinner。
export function markGeneratingAsError(list = [], message = '生成未完成') {
  return list.map((c) =>
    imageCardStatus(c) === 'generating'
      ? { ...c, status: 'error', error: c.error || message }
      : c
  )
}

// done 收尾：服务端列表为准，但保留本地失败卡（否则失败一闪就没）。
export function mergeImageCardsForDone(streamingCards = [], serverCards = []) {
  const errors = streamingCards.filter((c) => imageCardStatus(c) === 'error')
  let base = serverCards.length
    ? serverCards.map((c) => normalizeImageCard(c))
    : streamingCards.filter((c) => imageCardStatus(c) !== 'error')
  // 服务端 done 没确认的占位卡不能再转：标失败，避免 spinner 永久残留。
  return mergeImageCardList(markGeneratingAsError(base), errors)
}
