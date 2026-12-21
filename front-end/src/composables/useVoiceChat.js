import { ref } from 'vue'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import { cutSentences } from '@/utils/speech'
import { readVoiceSpeaker, readVoiceNearField, readVoiceMode, setVoiceMode } from '@/utils/voicePref'
import {
  NEAR_FIELD_WINDOW_MS, nearFieldThreshold, shouldAccept, shouldKeepAlive, judgeHoldSpan,
  containsNearSpeech
} from '@/utils/nearFieldGate'
import { graphAction } from '@/utils/audioGraph'

// 首次点击麦克风时用它解锁 <audio>（浏览器自动播放策略）
const SILENT_WAV = 'data:audio/wav;base64,UklGRiQAAABXQVZFZm10IBAAAAABAAEAQB8AAEAfAAABAAgAZGF0YQAAAAA='
const CHUNK_SAMPLES = 3200 // 200ms @ 16k mono int16 = 6400 bytes
// 一直没人说话就收口：一条连续会话按音频时长计费（静音也计），别白占着豆包并发
const IDLE_STOP_MS = 30_000
// 播报结束后再压 600ms 麦克风门：收掉外放尾音
const GATE_TAIL_MS = 600
// 松手后等最后半句 definite：1.5s 静默提交，3s 硬上限（豆包判停 800ms + 二遍识别）
const HOLD_TAIL_MS = 1500
const HOLD_MAX_MS = 3000
// 长按说话：单次录音上限（16k mono int16 下 120 秒 ≈ 3.8MB）
const HOLD_TALK_MAX_SECONDS = 120
const HOLD_TALK_MIN_MS = 300
// 采集心跳：没人说话时 worklet 也每 ~46ms 上报一包，「一帧都没有」= 引擎没跑起来
const HOLD_READY_MS = 800
// 心跳第一档只变红提醒；再过这么久仍零帧就是真死了，自动收掉（合计 2.5 秒）
const HOLD_STALLED_ABORT_MS = 1700
// 首次授权弹窗会吞掉 pointerup：只量 getUserMedia 这一段，超时就当手势已被打断
// （与 ChatView 的 PTT 兜底同值）
const HOLD_GRANT_GRACE_MS = 1500
// 连续档只能靠采集包判断死活：静音时 worklet 也每 ~46ms 出包，5 秒没有一个 chunk = 采集图死了
const CONTINUOUS_STALL_MS = 5000
// 松手后整段灌入的兜底超时：底座覆盖建连 + 收尾，另按音频长度给上行留量
// （120 秒音频在本地实测 ~7 秒出 final，但 2Mbps 上行光传 3.8MB 就要 15 秒）
const HOLD_TRANSCRIBE_TIMEOUT_BASE_MS = 15_000
const HOLD_TRANSCRIBE_TIMEOUT_PER_SECOND_MS = 150

function resampleToInt16(input, inputRate) {
  if (inputRate === 16000) {
    const out = new Int16Array(input.length)
    for (let i = 0; i < input.length; i++) {
      const s = Math.max(-1, Math.min(1, input[i]))
      out[i] = s < 0 ? s * 0x8000 : s * 0x7fff
    }
    return out
  }
  const ratio = inputRate / 16000
  const length = Math.floor(input.length / ratio)
  const out = new Int16Array(length)
  for (let i = 0; i < length; i++) {
    const pos = i * ratio
    const i0 = Math.floor(pos)
    const frac = pos - i0
    const s = (input[i0] || 0) * (1 - frac) + (input[i0 + 1] || 0) * frac
    const clamped = Math.max(-1, Math.min(1, s))
    out[i] = clamped < 0 ? clamped * 0x8000 : clamped * 0x7fff
  }
  return out
}

// 纯表格（每行都是 |...|）逐格念出来没意义，当占位处理
function isTableOnly(text) {
  const lines = String(text || '').split('\n').map(l => l.trim()).filter(Boolean)
  if (lines.length < 2) return false
  return lines.every(l => l.startsWith('|') && l.endsWith('|'))
}

// 长按说话：把若干段 Int16 拼成整段
function concatInt16(chunks) {
  let total = 0
  for (const chunk of chunks) total += chunk.length
  const out = new Int16Array(total)
  let offset = 0
  for (const chunk of chunks) {
    out.set(chunk, offset)
    offset += chunk.length
  }
  return out
}

function cleanForSpeech(text) {
  if (isTableOnly(text)) return ''
  let s = String(text || '')
  s = s.replace(/```[\s\S]*?```/g, ' ')
  s = s.replace(/`[^`]*`/g, ' ')
  s = s.replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
  s = s.replace(/^\s{0,3}#{1,6}\s*/gm, '')
  s = s.replace(/^\s*[-*+]\s+/gm, '')
  s = s.replace(/^\s*\d+\.\s+/gm, '')
  s = s.replace(/[*_>#|]/g, '')
  s = s.replace(/\s+/g, ' ').trim()
  if (s.length < 2) return ''
  return s.slice(0, 2000)
}

function websocketURL(ticket) {
  const base = import.meta.env.VITE_API_BASE || window.location.origin
  const url = new URL('/api/voice/asr', base)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  url.searchParams.set('ticket', ticket)
  // 连续对话：一条连接连着送音频，服务端按判停分句下发 sentence
  url.searchParams.set('mode', 'continuous')
  return url.toString()
}

function log(...args) {
  console.info('[voice]', ...args)
}

/**
 * 连续语音对话：点一下开麦，之后判停一句就提交一轮，回复自动朗读。
 *
 * 难点是回声：浏览器没有 macOS 那样的可靠 AEC，所以播报期间不把真实音频发给 ASR
 * （门控），而是按原节拍发等长静音保活——豆包 8 秒收不到音频包会断会话（45000081）。
 * 代价是播报时听不到你开口，打断只能点按钮（PWA 不做自动打断）。
 */
export function useVoiceChat({ onSentence, onHoldSentence, onPushToTalk, onError, onNotice, isBusy } = {}) {
  const available = ref(false)
  // 会话开着（连 WS、录音、等回答、朗读都算）；浮层与按钮状态都看它
  const active = ref(false)
  // start 过渡中（按钮暂时禁用）
  const calling = ref(false)
  const level = ref(0)
  // TTS 正在播放（「说」态）
  const speaking = ref(false)
  // 回复已生成完、TTS 还在合成音频（还没开播）：「想」态要把它算进去，
  // 否则这段里会先闪回「听」（听→想→听→说）
  const preparing = ref(false)
  // 句级朗读进度：sentences = 已切开的句子 + 还没切开的流式尾巴；index = 正在播的句子
  const speechSentences = ref([])
  const speechIndex = ref(0)
  // 按住说：按住期间判停分句只暂存、不提交；松手后整段作为一轮
  const holding = ref(false)
  // 语音模式：continuous（连续对话）/ hold（长按说话）。两档互斥，靠它分流两条链路。
  const mode = ref(readVoiceMode())
  // 长按说话：正在录音 / 正在识别
  const holdRecording = ref(false)
  const holdTranscribing = ref(false)
  // 输入卡上的「按住说话」（与会话无关）：录音 / 识别中
  const pttRecording = ref(false)
  const pttTranscribing = ref(false)
  // 切档过渡：旧链路已拆、新档还没就绪（连续档要等 ticket + 建连）。界面靠它别把语音条拆掉
  const switching = ref(false)

  let socket = null
  let mediaStream = null
  let audioCtx = null
  let worklet = null
  let sourceNode = null
  let audioEl = null
  let objectUrl = null
  let pending = new Int16Array(0)
  let generation = 0
  let speakEpoch = 0
  let sessionSeconds = 600
  let maxTimer = null
  let idleTimer = null
  let endTimer = null
  let gateTailTimer = null
  let finished = true
  // 用户已点结束/服务端到上限：不再提交残句，等连接关掉
  let finishing = false
  // 播报期间压住上行（改发静音保活）
  let gated = false
  let lastActivity = 0
  // 连续档最近一次收到采集包的时刻（5 秒没有 = 采集图死了，见 docs/bugs/076）
  let lastChunkAt = 0
  let sentChunks = 0
  let sentBytes = 0
  let lastUpLog = 0
  // 近场闸：最近 2 秒的电平帧（带门控标记，播报期的 TTS 残留不能算用户说话）
  let levelFrames = []
  let lastNearFieldNoticeAt = 0
  // 本次发言期间出现过近处人声（任意 2 秒窗通过即记）。句子到达时用它放行：
  // 只看到达那一刻的窗口会误杀被背景噪声拖后的句子（docs/bugs/058）
  let nearFieldHeard = false
  // 证据锁存的时刻：超过 15 秒没有新的近场帧就作废（ASR 整句丢掉时不会有 sentence 来
  // 消费证据；但也不能设太短——058 里句子会被背景噪声拖后好几秒）
  let nearFieldHeardAt = 0
  let lastNearCheckAt = 0
  // 上一句提交的时刻：那之前的帧不能再给下一句当证据（否则清零后 2 秒窗里的本句帧
  // 会立刻把证据重新锁存）
  let lastSentenceAt = 0

  // 长按说话：本地采集（不建常驻连接），松手后整段灌进一条短连接
  let holdCtx = null
  let holdWorklet = null
  let holdGraphPromise = null
  let holdSink = null
  let holdSource = null
  let holdStream = null
  let holdSocket = null
  let holdChunks = []
  let holdSamples = 0
  let holdFrames = []
  let holdStartedAt = 0
  // 采集心跳看门狗：接上 source 后 HOLD_READY_MS 内一帧都没有 = 引擎没跑
  let holdWatchTimer = null
  // 看门狗已判定「引擎没出帧」：界面变红、松手时照实报「没录到音」
  const holdStalled = ref(false)
  // getUserMedia 上一次的耗时：只有它变长才说明撞上了授权弹窗（建 worklet 的耗时不算）
  let holdGrantMs = 0
  // 采集代次：弹窗期松手后立刻重按时，让前一次在飞的授权/建图作废
  let holdGen = 0
  // 权限是否已经要到手（进语音条时预热一次，之后长按不再被弹窗打断）
  let micPrimed = false
  // 这一轮采集归谁：voice = 语音条长按档，ptt = 输入卡按住说话（到上限兜底要分派收尾）
  let holdOwner = null
  // PTT 代次：取消/重按时让在飞的授权、识别结果失效
  let pttGen = 0

  // hold 暂存：holding = 按住中；awaitingTail = 已松手、还在等最后半句
  let heldSentences = []
  let heldAwaitingTail = false
  let heldTailTimer = null
  let heldCapTimer = null

  // 句级 TTS 流水线状态（代次用 speakEpoch）
  let speechFrozen = []      // 已切开的句子，每个对应一次 TTS 请求
  let speechTail = ''        // 还没切开的流式尾巴（只显示、不合成）
  let speechConsumed = 0     // 已从累积文本里消费掉的字符数
  let speechTasks = new Map() // index -> Promise<Blob|null>
  let speechEnded = true     // 本轮回复是否已结束（endReplyStream）
  let wakeResolve = null     // 泵等待「新句子/结束」的单槽信号

  async function refresh() {
    try {
      const cfg = await api.get('/api/voice/config')
      const Ctx = window.AudioContext || window.webkitAudioContext
      const hasCapture = !!navigator.mediaDevices?.getUserMedia &&
        !!Ctx && 'audioWorklet' in Ctx.prototype
      available.value = !!(cfg?.ready && hasCapture)
      sessionSeconds = Math.max(30, Number(cfg?.session_seconds) || 600)
    } catch {
      available.value = false
    }
  }

  function ensureAudio() {
    if (!audioEl) audioEl = new Audio()
    return audioEl
  }

  function unlockAudio() {
    const el = ensureAudio()
    if (el.dataset.unlocked === '1') return
    el.src = SILENT_WAV
    el.play().catch(() => {})
    el.dataset.unlocked = '1'
  }

  /**
   * 预热麦克风权限：进语音条那一下是有效手势，先把权限要到手再立刻放流。
   * 否则首次长按会被授权弹窗打断 —— 手指「消失」、AudioContext 被 iOS 打断，
   * 之后一帧都收不到（见 docs/bugs/071）。
   */
  async function primeMicPermission() {
    if (micPrimed || !navigator.mediaDevices?.getUserMedia) return
    // 只在触屏设备预热：桌面端没有「弹窗打断手势」这回事，别平白弹一次权限
    if (!window.matchMedia?.('(pointer: coarse)').matches) {
      micPrimed = true
      return
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1 } })
      stream.getTracks().forEach(t => t.stop())
      micPrimed = true
      log('mic permission primed')
    } catch (err) {
      // 拒绝/不支持：留给真正的长按去报错，这里不弹红
      console.warn('[voice] mic permission prime failed', err)
    }
  }

  function setGate(value) {
    if (gated === value) return
    gated = value
    log(`mic gate ${value ? 'on' : 'off'}`)
  }

  function sendControl(type) {
    if (socket && socket.readyState === WebSocket.OPEN) {
      socket.send(JSON.stringify({ type }))
    }
  }

  function sendPCM(buffer) {
    if (!socket || socket.readyState !== WebSocket.OPEN) return
    socket.send(buffer)
    sentChunks += 1
    sentBytes += buffer.byteLength
    const now = Date.now()
    if (now - lastUpLog >= 5000) {
      lastUpLog = now
      log(`asr up chunks=${sentChunks} bytes=${sentBytes}`)
    }
  }

  function pushSamples(int16) {
    if (!int16.length) return
    const merged = new Int16Array(pending.length + int16.length)
    merged.set(pending)
    merged.set(int16, pending.length)
    pending = merged
    while (pending.length >= CHUNK_SAMPLES) {
      const chunk = pending.slice(0, CHUNK_SAMPLES)
      pending = pending.slice(CHUNK_SAMPLES)
      sendPCM(chunk.buffer)
    }
  }

  /** 取用即清零：证据与「上一句提交时刻」都不能跨发言残留。 */
  function consumeNearFieldEvidence() {
    const heard = nearFieldHeard
    nearFieldHeard = false
    lastSentenceAt = Date.now()
    return heard
  }

  /** 近场闸：远处的声音不提交；关闭时恒放行（与加闸之前完全一致）。 */
  function acceptNearField() {
    const heard = consumeNearFieldEvidence()
    const threshold = nearFieldThreshold(readVoiceNearField())
    if (threshold == null) return true
    // 本次发言期间任意时刻出现过近处人声也算通过：豆包判停要等 800ms 静音，
    // 背景噪声会把句子拖后，到时人声早已滚出 2 秒窗（docs/bugs/058）
    if (heard || shouldAccept(levelFrames, threshold)) return true
    log(`sentence dropped: near-field gate frames=${levelFrames.length}`)
    // 误拒比误收难受：被吞掉时必须让人看见，限频 10 秒
    const now = Date.now()
    if (now - lastNearFieldNoticeAt >= 10_000) {
      lastNearFieldNoticeAt = now
      onNotice?.('已忽略：声音来自远处')
    }
    return false
  }

  function handleWorkletMessage(samples, sampleRate) {
    if (!samples || !samples.length) return
    let sum = 0
    for (let i = 0; i < samples.length; i++) sum += samples[i] * samples[i]
    // 和 macOS 一致 ×4：原始 RMS 只有 0.02~0.2，不放大浮层几乎看不出动静
    level.value = Math.min(1, Math.sqrt(sum / samples.length) * 4)
    const now = Date.now()
    lastChunkAt = now
    levelFrames.push({ t: now, level: level.value, gated })
    const cutoff = now - (NEAR_FIELD_WINDOW_MS + 500)
    while (levelFrames.length && levelFrames[0].t < cutoff) levelFrames.shift()
    // 提交闸的证据：任意 2 秒窗里有近处人声就记一笔（100ms 节流，不必每帧排序）
    if (nearFieldHeard && now - nearFieldHeardAt > 15_000) nearFieldHeard = false
    if (!nearFieldHeard && now - lastNearCheckAt >= 100) {
      lastNearCheckAt = now
      if (containsNearSpeech(levelFrames, nearFieldThreshold(readVoiceNearField()), now, lastSentenceAt)) {
        nearFieldHeard = true
        nearFieldHeardAt = now
      }
    }
    let pcm = resampleToInt16(samples, sampleRate)
    // 门控：真实音频不进 ASR（否则会把自己念的再识别一遍），但上行流不能空闲
    if (gated) pcm = new Int16Array(pcm.length)
    pushSamples(pcm)
  }

  function clearTimers() {
    if (maxTimer) { clearTimeout(maxTimer); maxTimer = null }
    if (endTimer) { clearTimeout(endTimer); endTimer = null }
    if (gateTailTimer) { clearTimeout(gateTailTimer); gateTailTimer = null }
    if (idleTimer) { clearInterval(idleTimer); idleTimer = null }
  }

  function cleanup() {
    // 出错/硬收口时朗读可能还在播：一并停掉，别让 speaking 挂成 true、声音继续出
    stopSpeaking()
    resetHeld()
    releaseHoldTalk()
    finished = true
    finishing = false
    active.value = false
    calling.value = false
    switching.value = false
    clearTimers()
    if (worklet) {
      worklet.port.onmessage = null
      worklet.disconnect()
      worklet = null
    }
    if (sourceNode) {
      sourceNode.disconnect()
      sourceNode = null
    }
    if (mediaStream) {
      mediaStream.getTracks().forEach(t => t.stop())
      mediaStream = null
    }
    if (audioCtx) {
      audioCtx.close().catch(() => {})
      audioCtx = null
    }
    if (socket) {
      const ws = socket
      socket = null
      try { ws.close() } catch { /* 已关闭 */ }
    }
    pending = new Int16Array(0)
    levelFrames = []
    nearFieldHeard = false
    nearFieldHeardAt = 0
    lastNearCheckAt = 0
    lastSentenceAt = 0
    level.value = 0
    gated = false
  }

  function fail(message) {
    log(`fail: ${message || '-'} active=${active.value}`)
    cleanup()
    if (message) {
      console.error('[voice]', message)
      onError?.(message)
    }
  }

  async function start() {
    if (active.value || calling.value) {
      // 切档过渡里再被叫起来：别把 switching 永久留在 true（语音条常开、却没会话）
      switching.value = false
      return
    }
    log('start requested (continuous)')
    generation += 1
    const gen = generation
    const isCurrent = () => gen === generation
    calling.value = true
    // 上一轮可能还在收尾（已发 end、等连接关）：直接拆掉，别让它的兜底计时器打到新会话
    clearTimers()
    resetHeld()
    if (socket) {
      const stale = socket
      socket = null
      try { stale.close() } catch { /* 已关闭 */ }
    }
    finished = false
    finishing = false
    sentChunks = 0
    sentBytes = 0
    lastUpLog = 0
    levelFrames = []
    nearFieldHeard = false
    nearFieldHeardAt = 0
    lastNearCheckAt = 0
    lastSentenceAt = 0
    lastActivity = Date.now()
    stopSpeaking()
    unlockAudio()

    // 登记到共享状态之前，资源只归本代次所有：连点/快速重启时用共享 cleanup()
    // 会把后来那一轮的东西一起拆掉。
    let stream = null
    let ctx = null
    let wk = null
    let src = null
    const discard = () => {
      if (wk) {
        wk.port.onmessage = null
        wk.disconnect()
      }
      if (src) src.disconnect()
      if (stream) stream.getTracks().forEach(t => t.stop())
      if (ctx) ctx.close().catch(() => {})
    }

    try {
      // iOS Safari：AudioContext 必须在用户手势的同一个任务里创建/恢复。await 过
      // getUserMedia（权限弹窗不算手势）之后再 new/resume，context 会一直 suspended，
      // worklet 的 process 永远不会跑 —— 表现就是「麦克风开着但一句也识别不到」。
      ctx = new (window.AudioContext || window.webkitAudioContext)()
      ctx.resume().catch(() => {})
      stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1 } })
      log('mic ok')
      if (!isCurrent()) { discard(); return }
      await ctx.audioWorklet.addModule('/voice-pcm-worklet.js')
      log(`worklet loaded, ctx=${ctx.sampleRate}Hz state=${ctx.state}`)
      if (!isCurrent()) { discard(); return }
      wk = new AudioWorkletNode(ctx, 'voice-pcm')
      wk.port.onmessage = (event) => handleWorkletMessage(event.data, ctx.sampleRate)
      // Safari 只从 destination 反向拉取音频图：输出不接任何东西的 worklet 不会执行
      // process（Chrome 会）。接一条零增益到 destination 保活，不影响录音。
      const sink = ctx.createGain()
      sink.gain.value = 0
      wk.connect(sink)
      sink.connect(ctx.destination)
      src = ctx.createMediaStreamSource(stream)

      const ticket = await api.post('/api/voice/asr-ticket', {})
      log('ticket ok')
      if (!isCurrent()) { discard(); return }

      // 到这里才交给共享状态，cleanup() 从此负责回收
      mediaStream = stream
      audioCtx = ctx
      worklet = wk
      sourceNode = src

      const ws = new WebSocket(websocketURL(ticket.ticket))
      ws.binaryType = 'arraybuffer'
      socket = ws
      ws.onmessage = (event) => {
        if (socket !== ws) return
        let msg
        try {
          msg = JSON.parse(event.data)
        } catch {
          return
        }
        if (msg.type === 'ready') {
          log('ws ready')
        } else if (msg.type === 'sentence') {
          if (!active.value || finishing) {
            log('sentence dropped (session ending)')
            return
          }
          const text = String(msg.text || '').trim()
          if (!text) {
            // 空句子也要把证据用掉，否则会跨发言残留
            consumeNearFieldEvidence()
            return
          }
          if (!acceptNearField()) return
          log(`sentence chars=${text.length}`)
          lastActivity = Date.now()
          // 按住 / 松手等尾巴：只暂存，不提交、不打断
          if (holding.value || heldAwaitingTail) {
            heldSentences.push(text)
            if (heldAwaitingTail) armHeldTail()
            return
          }
          onSentence?.(text)
        } else if (msg.type === 'voice') {
          // 服务端听到非空识别结果（含未判停的 partial）：只有近处的人声才顺延空闲收口。
          // 远处噪声（隔壁说话/嗑瓜子/收拾桌子）也会被 ASR 识别成文本，不能给它续命。
          if (shouldKeepAlive(levelFrames, nearFieldThreshold(readVoiceNearField()))) {
            lastActivity = Date.now()
          }
          // 松手后 partial 还在变，说明最后半句没吐完：重置 1.5s 尾巴窗口
          if (heldAwaitingTail) armHeldTail()
        } else if (msg.type === 'limit') {
          log('ws limit', msg.message || '')
          onNotice?.(msg.message || '语音会话已到上限')
          // 服务端已 Finish：停采集但不要再发 end，等它吐完最后一句并关连接
          if (active.value) {
            active.value = false
            finishing = true
            detachCapture()
            armEndTimeout()
          }
        } else if (msg.type === 'error') {
          // 已点结束/到上限属收尾阶段：这时补发的错误帧（如 45000081 等包超时）不再弹红
          if (!active.value || finishing) {
            log('ws error ignored (session ending)', msg.error)
            return
          }
          log('ws error', msg.error)
          fail(msg.error || '语音识别失败')
        }
      }
      ws.onerror = () => { if (socket === ws && active.value) fail('语音识别连接失败') }
      ws.onclose = (event) => {
        if (socket !== ws) return
        log(`ws closed code=${event.code} finishing=${finishing}`)
        if (finishing || !active.value) {
          cleanup()
          return
        }
        fail('语音识别连接断开')
      }

      active.value = true
      switching.value = false
      armSessionLimit()
      startIdleWatch()
      // 服务端要先连豆包（几百毫秒）才会 ready，采集不能等它：点完麦克风立刻开口的
      // 那几百毫秒由 socket 缓冲，服务端连上后照常读，等 ready 反而会吞掉开头。
      ws.onopen = () => { if (socket === ws) startCapture() }
    } catch (err) {
      if (isCurrent()) {
        // ctx 在 getUserMedia 之前就建好了：失败路径也要关掉，否则留一个空跑的音频上下文
        discard()
        cleanup()
        throw err
      }
    } finally {
      if (isCurrent()) calling.value = false
    }
  }

  function startCapture() {
    if (finished || !audioCtx || !worklet || !sourceNode) return
    sourceNode.connect(worklet)
    lastChunkAt = Date.now()
    log('capture started')
  }

  /** 停采集，返回不足 200ms 的尾巴（调用方决定发不发）。 */
  function detachCapture() {
    if (maxTimer) { clearTimeout(maxTimer); maxTimer = null }
    if (sourceNode) { sourceNode.disconnect(); sourceNode = null }
    if (mediaStream) {
      mediaStream.getTracks().forEach(t => t.stop())
      mediaStream = null
    }
    if (worklet) {
      worklet.port.onmessage = null
      worklet.disconnect()
      worklet = null
    }
    const tail = pending
    pending = new Int16Array(0)
    return tail
  }

  /** 结束会话（用户点麦克风）：发完尾巴和 end，等服务端收尾后关连接。 */
  function stop({ flush = true } = {}) {
    if (!active.value) {
      // 切档过渡期还没有会话：直接硬收口，别让在飞的 start() 把语音条又开起来
      if (switching.value) cancel()
      else log('stop ignored: not active')
      return
    }
    // 用户主动退出时先把暂存的话提交出去，不丢话；上限/空闲收口则不补发
    if (flush) flushHeld(true)
    // 连接还没开（服务端还在连豆包）：end 发不出去、采集也还没开始，直接拆，别白等 15 秒兜底
    if (!socket || socket.readyState !== WebSocket.OPEN) {
      log('stop before ws open, cleanup directly')
      cleanup()
      return
    }
    log(`stop requested up=${sentBytes}B pending=${pending.length}`)
    active.value = false
    finishing = true
    if (idleTimer) { clearInterval(idleTimer); idleTimer = null }
    stopSpeaking()
    const tail = detachCapture()
    if (tail.length) sendPCM(tail.buffer)
    sendControl('end')
    armEndTimeout()
  }

  /** 硬收口（组件卸载/出错）：不发 end，直接拆连接与麦克风。 */
  function cancel() {
    log(`cancel: active=${active.value} up=${sentBytes}B`)
    generation += 1
    stopSpeaking()
    cleanup()
  }

  function armEndTimeout() {
    if (endTimer) clearTimeout(endTimer)
    endTimer = setTimeout(() => {
      if (finished) return
      log('end timeout, forcing cleanup')
      cleanup()
    }, 15000)
  }

  /** 会话硬上限：按音频时长计费（静音也计时），到点必须收。 */
  function armSessionLimit() {
    if (maxTimer) clearTimeout(maxTimer)
    maxTimer = setTimeout(() => {
      if (!active.value) return
      const limitText = `语音会话已到上限（${Math.round(sessionSeconds / 60)} 分钟），已结束`
      // 正在回答/朗读时别硬切：给一次 15 秒宽限
      if (speaking.value || isBusy?.()) {
        maxTimer = setTimeout(() => {
          if (!active.value) return
          onNotice?.(limitText)
          stop({ flush: false })
        }, 15000)
        return
      }
      onNotice?.(limitText)
      stop({ flush: false })
    }, sessionSeconds * 1000)
  }

  /** 空闲收口：一直没人说话就结束会话，别白占并发与音频时长。 */
  function startIdleWatch() {
    if (idleTimer) clearInterval(idleTimer)
    idleTimer = setInterval(() => {
      if (!active.value) return
      // 系统打断（来电 / Siri）不一定经过 visibilitychange，连续档又没有帧心跳：
      // 图不在 running 就是已经收不到音了，直接收口，别让它假「听」（见 docs/bugs/076）
      if (audioCtx && graphAction(audioCtx.state) !== 'ok') {
        log(`continuous ctx ${audioCtx.state}, stopping`)
        onError?.('麦克风被系统收回，请重新点麦克风')
        cancel()
        return
      }
      // 设备可能仍报 running 但一帧都不出（切后台/被别的 app 抢麦）：
      // 静音时 worklet 也有包，5 秒一个 chunk 都没有就是采集真死了
      if (sourceNode && socket?.readyState === WebSocket.OPEN &&
          Date.now() - lastChunkAt > CONTINUOUS_STALL_MS) {
        log(`capture dead: no chunk for ${Date.now() - lastChunkAt}ms`)
        onError?.('麦克风断开，语音会话已结束，请重新点麦克风')
        cancel()
        return
      }
      // AI 正在回答/朗读、或用户按住说（可能正在想）也算会话仍在进行，顺延而不是收口
      if (speaking.value || isBusy?.() || holding.value) {
        lastActivity = Date.now()
        return
      }
      if (Date.now() - lastActivity < IDLE_STOP_MS) return
      log('idle limit reached, stopping')
      onNotice?.('30 秒没有听到说话，语音会话已结束')
      stop({ flush: false })
    }, 1000) // 1 秒一跳：采集心跳要在「5 秒没包」后就发现，5 秒一跳最迟要等 10 秒
  }

  // MARK: 按住说（hold 暂存）

  /** 是否有还没提交的暂存（退出语音时决定是否通知服务端停旧轮）。 */
  function hasHeld() {
    return heldSentences.length > 0
  }

  function clearHeldTimers() {
    if (heldTailTimer) { clearTimeout(heldTailTimer); heldTailTimer = null }
    if (heldCapTimer) { clearTimeout(heldCapTimer); heldCapTimer = null }
  }

  function resetHeld() {
    clearHeldTimers()
    holding.value = false
    heldAwaitingTail = false
    heldSentences = []
  }

  function startHold() {
    if (!active.value || finishing) return
    // 松手后的等尾巴窗口内再次按住：上一批暂存还没提交，先提交，别丢话
    if (heldSentences.length) flushHeld(true)
    clearHeldTimers()
    heldSentences = []
    heldAwaitingTail = false
    holding.value = true
    lastActivity = Date.now()
    stopSpeaking()
    log('hold start')
  }

  function endHold() {
    if (!holding.value) return
    holding.value = false
    heldAwaitingTail = true
    log('hold end')
    // 3s 硬上限从松手算起，不受后续 sentence/voice 重置影响
    if (heldCapTimer) clearTimeout(heldCapTimer)
    heldCapTimer = setTimeout(() => {
      heldCapTimer = null
      flushHeld()
    }, HOLD_MAX_MS)
    armHeldTail()
  }

  /** 尾巴窗口：每来一条 sentence/voice 就重置 1.5s 静默计时。 */
  function armHeldTail() {
    if (!heldAwaitingTail) return
    if (heldTailTimer) clearTimeout(heldTailTimer)
    heldTailTimer = setTimeout(() => {
      heldTailTimer = null
      flushHeld()
    }, HOLD_TAIL_MS)
  }

  function flushHeld(force = false) {
    if (holding.value) {
      if (!force) return
      holding.value = false
    }
    // 会话已结束/正在收尾（上限、断线、用户已退出）：清空暂存，不补发
    if (!active.value || finishing) {
      resetHeld()
      return
    }
    heldAwaitingTail = false
    clearHeldTimers()
    const text = heldSentences.join('').trim()
    heldSentences = []
    if (!text) return
    log(`hold flush chars=${text.length}`)
    lastActivity = Date.now()
    onSentence?.(text)
  }

  // MARK: 长按说话（本地录音 + 松手整段灌入）

  /** 进入语音条（按当前档位）。连续档要建连；长按档只开 UI，不碰麦克风。 */
  async function enter() {
    if (active.value || calling.value) return
    if (mode.value === 'hold') {
      generation += 1
      log('enter voice (hold)')
      active.value = true
      // 不 await：进语音条当口就要权限，别让随后的长按撞上弹窗
      primeMicPermission()
      return
    }
    await start()
  }

  /** 切档：两档互斥。语音条开着时直接拆旧链路，按新档位重开。 */
  function switchMode(next) {
    if (next !== 'continuous' && next !== 'hold') return
    if (mode.value === next) return
    mode.value = next
    setVoiceMode(next)
    log(`mode switched: ${next}`)
    // 切到一半再点另一段也要接得住（此时 active 已被 cancel 置 false）
    if (!active.value && !switching.value) return
    cancel()
    // 连续档要等 ticket + 建连才 active，这段里界面靠 switching 保持语音条不拆
    switching.value = true
    if (next === 'continuous') {
      start().catch((err) => fail(errorMessage(err, '无法开始语音对话')))
      return
    }
    generation += 1
    active.value = true
    switching.value = false
    // 切到长按档（默认档是连续档，老用户走这条）同样是有效手势：顺手把权限要到手
    primeMicPermission()
  }

  function ensureHoldGraph() {
    // iOS 切后台 / 被系统打断后会把 ctx 打成 interrupted（Safari 专有），resume 救不回来，
    // 只能丢掉；重建必须发生在这一次 pointerdown 的手势任务里（见 docs/bugs/076）。
    if (holdCtx) {
      const action = graphAction(holdCtx.state)
      if (action === 'rebuild') {
        log(`hold ctx ${holdCtx.state}, rebuilding`)
        resetHoldGraph()
      } else if (action === 'resume') {
        holdCtx.resume().catch((err) => console.warn('[voice] hold ctx resume failed', err))
      }
    }
    if (holdCtx) return holdCtx
    holdCtx = new (window.AudioContext || window.webkitAudioContext)()
    holdCtx.resume().catch((err) => console.warn('[voice] hold ctx resume failed', err))
    const ctx = holdCtx
    ctx.onstatechange = () => {
      // 录音中被打断：采集一定没帧了，立刻变红，不等 0.8 秒心跳
      if (graphAction(ctx.state) === 'rebuild') markMicStalled(`ctx ${ctx.state}`)
    }
    return holdCtx
  }

  /** 建 worklet 图（幂等）：极快「按-松-再按」时两次 begin 共用一个 in-flight，别各建一份。 */
  function ensureHoldWorklet(ctx) {
    if (holdWorklet) return Promise.resolve()
    if (!holdGraphPromise) {
      holdGraphPromise = ctx.audioWorklet.addModule('/voice-pcm-worklet.js')
        .then(() => {
          // ctx 已被 release 换掉（卸载/出错后重建）：别把节点挂到关掉的上下文上
          if (holdWorklet || holdCtx !== ctx) return
          holdWorklet = new AudioWorkletNode(ctx, 'voice-pcm')
          holdWorklet.port.onmessage = (event) => handleHoldSamples(event.data, ctx.sampleRate)
          // Safari 只从 destination 反向拉取音频图（见 start()）
          holdSink = ctx.createGain()
          holdSink.gain.value = 0
          holdWorklet.connect(holdSink)
          holdSink.connect(ctx.destination)
        })
        .catch((err) => {
          // 失败别把拒绝的 promise 永久缓存：下一次按住还能重试
          holdGraphPromise = null
          throw err
        })
    }
    return holdGraphPromise
  }

  /** 扔掉长按采集图。iOS 一旦把 ctx 打成 interrupted 就 resume 不回来，
   *  只能丢掉，让下一次 pointerdown（有效手势）重建。 */
  function resetHoldGraph() {
    holdGraphPromise = null
    if (holdWorklet) {
      holdWorklet.port.onmessage = null
      holdWorklet.disconnect()
      holdWorklet = null
    }
    if (holdSink) { holdSink.disconnect(); holdSink = null }
    if (holdCtx) {
      // 先摘监听：close() 会触发 onstatechange('closed')，别把它当「录音中被打断」
      holdCtx.onstatechange = null
      holdCtx.close().catch(() => {})
      holdCtx = null
    }
  }

  /** 判定没出帧：只把界面变红 + 记日志；`notify` 交给心跳档确认后再发提示，
   *  免得 iOS 起录瞬间的会话重配（几十毫秒后帧就到）误报一次收不回的 toast。 */
  function markMicStalled(reason, { notify = false } = {}) {
    if (!holdRecording.value && !pttRecording.value) return
    if (!holdStalled.value) {
      holdStalled.value = true
      log(`capture stalled: ${reason}`)
    }
    if (notify) onNotice?.('麦克风好像没工作，松手后再按一次')
  }

  /** 切回前台：iOS 会把挂着的 AudioContext 打成 interrupted，不在录音时丢掉重建。
   *  连续档没有手势可 resume，也没有帧心跳：图不在 running 就已经收不到音，直接收口
   *  （见 docs/bugs/076）。 */
  function resetMicGraph() {
    if (holdRecording.value || pttRecording.value) return
    resetHoldGraph()
    if (!active.value || !audioCtx || graphAction(audioCtx.state) === 'ok') return
    log(`continuous ctx ${audioCtx.state} after foreground, stopping`)
    onError?.('切到后台后麦克风被系统收回，请重新点麦克风')
    cancel()
  }

  /** 接上采集后看心跳：静音也有帧，所以一帧没有就是引擎没跑。 */
  function armHoldWatchdog() {
    if (holdWatchTimer) clearTimeout(holdWatchTimer)
    holdWatchTimer = setTimeout(() => {
      if (!holdRecording.value && !pttRecording.value) { holdWatchTimer = null; return }
      if (holdFrames.length) { holdWatchTimer = null; return }
      markMicStalled('no frames in 800ms', { notify: true })
      // 还不打断：冷启动/重建图可能只差几十毫秒；持续没帧再收掉，别让人对着空气说
      holdWatchTimer = setTimeout(() => {
        holdWatchTimer = null
        if (!holdRecording.value && !pttRecording.value) return
        if (holdFrames.length) return
        log('capture dead: aborting hold')
        const stalledOwner = holdOwner
        if (stalledOwner === 'ptt') cancelPushToTalk()
        else stopHoldTalk({ cancelled: true })
        resetHoldGraph()
        onError?.('麦克风没工作，请再按一次')
      }, HOLD_STALLED_ABORT_MS)
    }, HOLD_READY_MS)
  }

  /** 建长按采集图并开麦（语音条长按档与输入卡 PTT 共用）。返回 false = 中途放弃。 */
  async function beginHoldCapture({ aborted } = {}) {
    holdChunks = []
    holdSamples = 0
    holdFrames = []
    holdStalled.value = false
    holdStartedAt = Date.now()
    level.value = 0
    const ctx = ensureHoldGraph()
    await ensureHoldWorklet(ctx)
    ctx.resume().catch((err) => console.warn('[voice] hold ctx resume failed', err))
    const grantAt = Date.now()
    const stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1 } })
    holdGrantMs = Date.now() - grantAt
    if (aborted?.()) {
      stream.getTracks().forEach(t => t.stop())
      return false
    }
    holdStream = stream
    // 被别的 app 抢麦 / 系统收回时 track 会 mute/ended：比等心跳更快
    stream.getAudioTracks().forEach((track) => {
      track.onmute = () => markMicStalled('track muted')
      track.onended = () => markMicStalled('track ended')
    })
    holdSource = ctx.createMediaStreamSource(stream)
    holdSource.connect(holdWorklet)
    // 计时从真正开始采集算起：权限弹窗/建图耗时不算「按住时长」
    holdStartedAt = Date.now()
    armHoldWatchdog()
    return true
  }

  /** 按下：只本地录音（累积 PCM + 电平帧），不建连接。 */
  async function startHoldTalk({ isHeld } = {}) {
    if (!active.value || mode.value !== 'hold') return
    if (holdRecording.value || holdTranscribing.value || pttRecording.value) return
    holdRecording.value = true
    holdOwner = 'voice'
    holdGen += 1
    const gen = holdGen
    try {
      // 权限弹窗期间就松手了：别把麦克风留在后台。
      // gen：弹窗期松手后立刻重按时，前一次在飞的授权/建图不能把新一轮的流顶掉或收掉。
      if (!(await beginHoldCapture({
        aborted: () => gen !== holdGen || !holdRecording.value || (isHeld && !isHeld())
      }))) {
        if (gen === holdGen) {
          holdRecording.value = false
          holdOwner = null
        }
        return
      }
      if (gen !== holdGen) return
      // 首次授权弹窗会吞掉 pointerup：只量 getUserMedia 那一段，超长就当手势已被打断，
      // 否则会出现「没按住也在录」（橙点不灭）。弹窗期间建的图多半已被 iOS 打断，一并丢掉。
      if (isHeld && holdGrantMs > HOLD_GRANT_GRACE_MS) {
        stopHoldTalk({ cancelled: true })
        resetHoldGraph()
        onNotice?.('麦克风已允许，请再按住说一次')
        return
      }
      log('hold talk started')
    } catch (err) {
      console.error('[voice] hold capture failed', err)
      holdRecording.value = false
      holdOwner = null
      releaseHoldTalk()
      onError?.('麦克风启动失败')
    }
  }

  function handleHoldSamples(samples, sampleRate) {
    if ((!holdRecording.value && !pttRecording.value) || !samples || !samples.length) return
    if (holdStalled.value) {
      // 心跳后来才起来（重建图慢了几百毫秒）：撤销死麦判定，别让红态和「请重按」骗人
      holdStalled.value = false
      if (holdWatchTimer) { clearTimeout(holdWatchTimer); holdWatchTimer = null }
      log('capture frames arrived, stalled cleared')
    }
    let sum = 0
    for (let i = 0; i < samples.length; i++) sum += samples[i] * samples[i]
    level.value = Math.min(1, Math.sqrt(sum / samples.length) * 4)
    holdFrames.push({ t: Date.now(), level: level.value, gated: false })
    const pcm = resampleToInt16(samples, sampleRate)
    holdChunks.push(pcm)
    holdSamples += pcm.length
    if (holdSamples >= 16000 * HOLD_TALK_MAX_SECONDS) {
      log(`${holdOwner || 'hold'} reached ${HOLD_TALK_MAX_SECONDS}s, auto submit`)
      onNotice?.(`已到 ${HOLD_TALK_MAX_SECONDS} 秒，自动发送`)
      if (holdOwner === 'ptt') finishPushToTalk()
      else stopHoldTalk()
    }
  }

  /** 松手：整段判定 → 灌入流式 ASR → 出字提交。 */
  async function stopHoldTalk({ cancelled = false } = {}) {
    if (!holdRecording.value) return
    const gen = generation
    const frames = holdFrames
    const chunks = holdChunks
    const durationMs = Date.now() - holdStartedAt
    // 采集有没有真接上：授权弹窗期间就松手时为 false，不能把空采集当「说完了」
    const live = !!holdStream
    stopHoldCapture()
    holdOwner = null
    holdChunks = []
    holdSamples = 0
    holdFrames = []
    if (cancelled) {
      log('hold talk cancelled')
      return
    }
    if (!live) {
      log('hold talk dropped: capture never started')
      return
    }
    if (!frames.length && durationMs >= HOLD_TALK_MIN_MS) {
      // 引擎死了，边说边录都是空：扔掉坏图，并照实报「没录到音」——不能静默吞掉这一轮
      // （按一下就松的短按不算：那时还不足一帧，交给下面按「太短」处理）
      log('hold talk dropped: capture stalled')
      resetHoldGraph()
      onError?.('没录到音（麦克风被系统打断），请再按一次')
      return
    }
    if (!acceptHoldSpan(frames, durationMs)) return
    const pcm = concatInt16(chunks)
    if (!pcm.length) {
      onNotice?.('说话时间太短')
      return
    }
    await transcribeHold(gen, pcm)
  }

  /** 整段判定 + 提示（语音条长按档与输入卡 PTT 共用）。返回 true = 可以送 ASR。 */
  function acceptHoldSpan(frames, durationMs) {
    if (durationMs < HOLD_TALK_MIN_MS) {
      onNotice?.('说话时间太短')
      return false
    }
    const verdict = judgeHoldSpan(frames, nearFieldThreshold(readVoiceNearField()))
    if (verdict === 'tooShort') {
      log(`hold too short: frames=${frames.length} span=${durationMs}ms`)
      onNotice?.('说话时间太短')
      return false
    }
    if (verdict === 'reject') {
      log(`hold dropped: near-field gate frames=${frames.length}`)
      // 误拒比误收难受：被吞掉时必须让人看见，限频 10 秒
      const now = Date.now()
      if (now - lastNearFieldNoticeAt >= 10_000) {
        lastNearFieldNoticeAt = now
        onNotice?.('已忽略：声音来自远处')
      }
      return false
    }
    return true
  }

  async function transcribeHold(gen, pcm) {
    holdTranscribing.value = true
    try {
      const ticket = await api.post('/api/voice/asr-ticket', {})
      if (gen !== generation || !active.value) return
      const text = await injectAudio(ticket.ticket, pcm)
      if (gen !== generation || !active.value) return
      const trimmed = String(text || '').trim()
      log(`hold talk done chars=${trimmed.length} audio=${(pcm.length / 16000).toFixed(1)}s`)
      if (!trimmed) {
        onNotice?.('没有听清，请再说一次')
        return
      }
      lastActivity = Date.now()
      onHoldSentence?.(trimmed)
    } catch (err) {
      if (gen !== generation) return
      console.error('[voice] hold transcribe failed', err)
      onError?.('语音识别失败')
    } finally {
      if (gen === generation) holdTranscribing.value = false
    }
  }

  /** 把整段 PCM 灌进一条短连接：松手才建连，吐完即断。 */
  function injectAudio(ticket, pcm) {
    return new Promise((resolve, reject) => {
      const ws = new WebSocket(websocketURL(ticket))
      ws.binaryType = 'arraybuffer'
      holdSocket = ws
      let text = ''
      let done = false
      let timer = null
      const finish = (err) => {
        if (done) return
        done = true
        if (timer) clearTimeout(timer)
        if (holdSocket === ws) holdSocket = null
        try { ws.close() } catch { /* 已关闭 */ }
        // 已经拿到最终句就按成功算：服务端收尾是直接关 TCP（或关闭帧还没到），
        // WebKit 会先发 onerror 再 onclose，不能把识别出来的话当失败丢掉（docs/bugs/059）
        if (text) resolve(text)
        else if (err) reject(err)
        else resolve(text)
      }
      const timeoutMs = HOLD_TRANSCRIBE_TIMEOUT_BASE_MS
        + Math.ceil(pcm.length / 16000) * HOLD_TRANSCRIBE_TIMEOUT_PER_SECOND_MS
      timer = setTimeout(() => finish(new Error('语音识别超时')), timeoutMs)
      ws.onopen = () => {
        // 灌入不按实时节拍：豆包接受快于实时的音频（6.2s 音频 0.79s 出 final）
        for (let i = 0; i < pcm.length; i += CHUNK_SAMPLES) {
          ws.send(pcm.slice(i, i + CHUNK_SAMPLES).buffer)
        }
        ws.send(JSON.stringify({ type: 'end' }))
      }
      ws.onmessage = (event) => {
        let msg
        try {
          msg = JSON.parse(event.data)
        } catch {
          return
        }
        if (msg.type === 'sentence') {
          text += String(msg.text || '')
        } else if (msg.type === 'error') {
          finish(new Error(msg.error || '语音识别失败'))
        }
      }
      ws.onerror = () => finish(new Error('语音识别连接失败'))
      ws.onclose = () => finish()
    })
  }

  /** 停采集并释放本次录音（保留 AudioContext 供下次快速启动）。 */
  function stopHoldCapture() {
    holdRecording.value = false
    if (holdWatchTimer) { clearTimeout(holdWatchTimer); holdWatchTimer = null }
    if (holdSource) { holdSource.disconnect(); holdSource = null }
    if (holdStream) {
      // 先摘监听：stop() 会触发 ended，别把正常收尾报成「麦克风被打断」
      holdStream.getTracks().forEach((t) => {
        t.onmute = null
        t.onended = null
        t.stop()
      })
      holdStream = null
    }
    holdStalled.value = false
    level.value = 0
  }

  /** 彻底释放长按模式资源（退出语音 / 卸载 / 出错）。 */
  function releaseHoldTalk() {
    // 让在飞的 PTT 识别结果失效：外部拆掉采集（语音会话收口/卸载）时不能再落一条消息
    pttGen += 1
    stopHoldCapture()
    holdTranscribing.value = false
    pttRecording.value = false
    pttTranscribing.value = false
    holdOwner = null
    if (holdSocket) {
      const ws = holdSocket
      holdSocket = null
      try { ws.close() } catch { /* 已关闭 */ }
    }
    holdChunks = []
    holdSamples = 0
    holdFrames = []
    resetHoldGraph()
  }

  // MARK: 输入卡按住说话（与会话无关）

  /** 按下：只本地录音，不进语音条、不建常驻连接、不改档位偏好。 */
  async function startPushToTalk({ isHeld } = {}) {
    if (pttRecording.value || pttTranscribing.value) return
    if (holdRecording.value || holdTranscribing.value) return
    pttGen += 1
    const gen = pttGen
    holdOwner = 'ptt'
    pttRecording.value = true
    try {
      // isHeld：首次授权弹窗会把手势打断，松手后别把麦克风留在后台。
      // gen：极快「按-松-再按」时，前一次还在等授权，别让它把流接进新一轮。
      if (!(await beginHoldCapture({ aborted: () => gen !== pttGen || !pttRecording.value || (isHeld && !isHeld()) }))) {
        // 只有还是本轮才收自己的状态：极快重按时，新一轮已经在录了
        if (gen === pttGen) {
          pttRecording.value = false
          holdOwner = null
        }
        return false
      }
      log('ptt started')
      return true
    } catch (err) {
      if (gen !== pttGen) return false
      console.error('[voice] ptt capture failed', err)
      pttRecording.value = false
      holdOwner = null
      releaseHoldTalk()
      onError?.('麦克风启动失败')
      return false
    }
  }

  /** 松手：整段判定 → 一次性识别 → onPushToTalk。 */
  function finishPushToTalk({ cancelled = false } = {}) {
    if (!pttRecording.value) return
    const gen = pttGen
    const frames = holdFrames
    const chunks = holdChunks
    const durationMs = Date.now() - holdStartedAt
    const live = !!holdStream
    stopHoldCapture()
    holdChunks = []
    holdSamples = 0
    holdFrames = []
    pttRecording.value = false
    holdOwner = null
    if (cancelled) {
      log('ptt cancelled')
      return
    }
    // 采集还没真正开始（首次授权弹窗期间就松手）：静默收掉，不报「太短」
    if (!live) return
    if (!frames.length && durationMs >= HOLD_TALK_MIN_MS) {
      // 引擎被 iOS 打断：一帧都没采到，扔掉坏图，照实报「没录到音」（短按交给「太短」）
      log('ptt dropped: capture stalled')
      resetHoldGraph()
      onError?.('没录到音（麦克风被系统打断），请再按住说话')
      return
    }
    if (!acceptHoldSpan(frames, durationMs)) return
    const pcm = concatInt16(chunks)
    if (!pcm.length) {
      onNotice?.('说话时间太短')
      return
    }
    transcribePushToTalk(gen, pcm)
  }

  async function transcribePushToTalk(gen, pcm) {
    const isCurrent = () => gen === pttGen
    pttTranscribing.value = true
    try {
      const ticket = await api.post('/api/voice/asr-ticket', {})
      if (!isCurrent()) return
      const text = await injectAudio(ticket.ticket, pcm)
      if (!isCurrent()) return
      const trimmed = String(text || '').trim()
      log(`ptt done chars=${trimmed.length} audio=${(pcm.length / 16000).toFixed(1)}s`)
      if (!trimmed) {
        onNotice?.('没有听清，请再说一次')
        return
      }
      lastActivity = Date.now()
      onPushToTalk?.(trimmed)
    } catch (err) {
      if (!isCurrent()) return
      console.error('[voice] ptt transcribe failed', err)
      onError?.('语音识别失败')
    } finally {
      if (isCurrent()) pttTranscribing.value = false
    }
  }

  /** 取消（上滑松手 / 切后台 / 卸载）：丢音频，并让在飞的识别结果失效。 */
  function cancelPushToTalk() {
    if (!pttRecording.value && !pttTranscribing.value) return
    pttGen += 1
    holdOwner = null
    pttRecording.value = false
    pttTranscribing.value = false
    stopHoldCapture()
    holdChunks = []
    holdSamples = 0
    holdFrames = []
    if (holdSocket) {
      const ws = holdSocket
      holdSocket = null
      try { ws.close() } catch { /* 已关闭 */ }
    }
  }

  // MARK: 句级朗读流水线

  function wake() {
    const resolve = wakeResolve
    wakeResolve = null
    if (resolve) resolve()
  }

  function waitWake() {
    return new Promise((resolve) => { wakeResolve = resolve })
  }

  function freezeSentence(sentence) {
    const index = speechFrozen.length
    speechFrozen.push(sentence)
    const speech = cleanForSpeech(sentence)
    const speaker = readVoiceSpeaker()
    speechTasks.set(index, speech
      ? api.postBlob('/api/voice/tts', speaker ? { text: speech, speaker } : { text: speech }).catch((err) => {
          console.error('[voice] tts failed', err)
          return null
        })
      : Promise.resolve(null))
  }

  /** 新一轮语音回复：先收掉上一轮（含还在念的）。 */
  function beginReplyStream() {
    stopSpeaking()
    // 本轮发言已结束：证据不能留到下一句（近场那句被 ASR 丢掉时，不会有 sentence 来消费它）
    nearFieldHeard = false
    nearFieldHeardAt = 0
    lastSentenceAt = Date.now()
    speakEpoch += 1
    speechFrozen = []
    speechTail = ''
    speechConsumed = 0
    speechTasks = new Map()
    speechSentences.value = []
    speechIndex.value = 0
    speechEnded = false
    preparing.value = true
    lastActivity = Date.now()
    runSpeechPump(speakEpoch)
  }

  /** 流式正文（累积全文）：切出的句子立刻排队合成，尾巴只显示不合成。 */
  function appendReplyDelta(text) {
    if (speechEnded) beginReplyStream()
    const full = String(text || '')
    if (full.length <= speechConsumed) return
    const cut = cutSentences(full, speechConsumed, speechFrozen.length === 0)
    cut.sentences.forEach(freezeSentence)
    speechConsumed = cut.consumed
    speechTail = full.slice(speechConsumed)
    speechSentences.value = speechTail ? [...speechFrozen, speechTail] : speechFrozen.slice()
    lastActivity = Date.now()
    if (cut.sentences.length) wake()
  }

  /** 本轮回复结束：尾巴整句合成，播完即收。 */
  function endReplyStream(text) {
    if (speechEnded) {
      // 极端情况：一条 delta 回调都没走（正常流式不会），收尾时整段补上
      if (!String(text || '').trim()) return
      beginReplyStream()
    }
    if (text) appendReplyDelta(text)
    if (speechTail) {
      freezeSentence(speechTail)
      speechTail = ''
      speechSentences.value = speechFrozen.slice()
    }
    speechEnded = true
    wake()
  }

  function playBlob(el, blob) {
    return new Promise((resolve, reject) => {
      let settled = false
      const finish = (err) => {
        if (settled) return
        settled = true
        el.removeEventListener('ended', onEnded)
        el.removeEventListener('pause', onPause)
        el.removeEventListener('error', onError)
        if (err) reject(err)
        else resolve()
      }
      const onEnded = () => finish()
      const onPause = () => finish() // stopSpeaking 打断：直接收尾，泵看代次退出
      const onError = () => finish(new Error('audio element error'))
      el.addEventListener('ended', onEnded)
      el.addEventListener('pause', onPause)
      el.addEventListener('error', onError)
      if (objectUrl) URL.revokeObjectURL(objectUrl)
      objectUrl = URL.createObjectURL(blob)
      el.src = objectUrl
      el.play().catch(finish)
    })
  }

  async function runSpeechPump(epoch) {
    const el = ensureAudio()
    let index = 0
    let playing = false
    // 连续几句都放不出来（设备/浏览器级故障）才整轮中断；单句音频坏了只跳过这句
    let brokenInRow = 0
    try {
      for (;;) {
        if (epoch !== speakEpoch) return
        if (index < speechFrozen.length) {
          const blob = await (speechTasks.get(index) || Promise.resolve(null))
          if (epoch !== speakEpoch) return
          speechIndex.value = index
          if (blob) {
            if (!playing) { setGate(true); playing = true }
            preparing.value = false
            speaking.value = true
            try {
              await playBlob(el, blob)
              brokenInRow = 0
            } catch (err) {
              if (epoch !== speakEpoch) return
              brokenInRow += 1
              if (brokenInRow >= 2) throw err
              console.error('[voice] sentence playback skipped', err)
            }
            if (epoch !== speakEpoch) return
          }
          index += 1
          continue
        }
        if (speechEnded) break
        await waitWake()
      }
      speaking.value = false
      preparing.value = false
      speechSentences.value = []
      speechIndex.value = 0
      if (playing) {
        if (gateTailTimer) clearTimeout(gateTailTimer)
        gateTailTimer = setTimeout(() => {
          gateTailTimer = null
          if (epoch === speakEpoch && !speaking.value) setGate(false)
        }, GATE_TAIL_MS)
      }
    } catch (err) {
      if (epoch !== speakEpoch) return
      console.error('[voice] playback failed', err)
      speaking.value = false
      preparing.value = false
      setGate(false)
      onError?.('语音播放失败')
    }
  }

  function stopSpeaking() {
    speakEpoch += 1
    speechEnded = true
    speechFrozen = []
    speechTail = ''
    speechConsumed = 0
    speechTasks = new Map()
    speechSentences.value = []
    speechIndex.value = 0
    preparing.value = false
    speaking.value = false
    wake()
    if (gateTailTimer) { clearTimeout(gateTailTimer); gateTailTimer = null }
    // 只要门还关着就开：只在 speaking 为真时才开，会卡在「播放结束到门关」这段里
    setGate(false)
    if (!audioEl) return
    audioEl.pause()
    audioEl.currentTime = 0
  }

  return {
    available,
    active,
    calling,
    level,
    speaking,
    preparing,
    speechSentences,
    speechIndex,
    holding,
    mode,
    holdRecording,
    holdStalled,
    holdTranscribing,
    pttRecording,
    pttTranscribing,
    switching,
    hasHeld,
    refresh,
    enter,
    switchMode,
    resetMicGraph,
    start,
    startHold,
    endHold,
    startHoldTalk,
    stopHoldTalk,
    startPushToTalk,
    finishPushToTalk,
    cancelPushToTalk,
    stop,
    cancel,
    appendReplyDelta,
    endReplyStream,
    stopSpeaking
  }
}
