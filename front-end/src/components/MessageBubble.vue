<script setup>
import { computed, ref, inject } from 'vue'
import { useRouter } from 'vue-router'
import { useMessage } from 'naive-ui'
import ThinkingBlock from '@/components/ThinkingBlock.vue'
import WaitingAnimation from '@/components/WaitingAnimation.vue'
import AuthImage from '@/components/media/AuthImage.vue'
import ImageLightbox from '@/components/media/ImageLightbox.vue'
import ArtifactCards from '@/components/chat/ArtifactCards.vue'
import ImageCards from '@/components/chat/ImageCards.vue'
import md from '@/utils/markdown'
import { writeClipboard } from '@/utils/document'
import { buildUserActions } from '@/utils/forkRewind'
import { formatMessageTime, formatMessageCost } from '@/utils/messageAction'
import { errorMessage } from '@/api/response'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()
const auth = useAuthStore()
const isAdmin = computed(() => auth.isAdmin === true)
const nMessage = useMessage()

const props = defineProps({
  message: { type: Object, required: true },
  isHistory: { type: Boolean, default: true },
  // 句级朗读进度：{ sentences: string[], index: number }；只由正在念的那条消息传入
  speech: { type: Object, default: null },
  // Fork / Rewind 可用性（由 ChatView 统一计算，动作与 API 都在视图层）
  isEphemeral: { type: Boolean, default: false },
  isStreaming: { type: Boolean, default: false },
  actionBusy: { type: Boolean, default: false },
  actionsOpen: { type: Boolean, default: false },
  cost: { type: Object, default: null }
})

const emit = defineEmits(['fork-message', 'rewind-message', 'toggle-actions'])

const stopChatStream = inject('stopChatStream', () => {})

const isUser = computed(() => props.message.role === 'user')
const isTool = computed(() => props.message.role === 'tool')
const isAssistant = computed(() => props.message.role === 'assistant')

const contentHtml = computed(() => md.render(props.message.content || ''))

// 句子切片必须拼回原文才认（否则跨端切分规则不一致时退回 markdown，别丢字）
const speechActive = computed(() => {
  const s = props.speech
  const content = props.message.content || ''
  return !!s && Array.isArray(s.sentences) && s.sentences.length > 0 && s.sentences.join('') === content
})

// 用户消息附带的图片（后端存 JSON 数组字符串；本地刚发出的消息是数组）
const imageIds = computed(() => {
  const raw = props.message.imageIds ?? props.message.image_ids
  if (!raw) return []
  if (Array.isArray(raw)) return raw
  try {
    const parsed = JSON.parse(raw)
    return Array.isArray(parsed) ? parsed : []
  } catch {
    console.error('Failed to parse image_ids', props.message.id, raw)
    return []
  }
})

// 多图预览：值是被点的那张索引，-1 = 关闭
const previewIndex = ref(-1)
const imageSources = computed(() => imageIds.value.map((id) => `/api/images/${id}/file`))

// 本轮生成的图片卡（历史消息读 image_cards，流式消息读 imageCards）
const imageCards = computed(() => {
  const raw = props.message.imageCards ?? props.message.image_cards
  return Array.isArray(raw) ? raw : []
})

const assistantTimeText = computed(() => {
  if (!props.message.created_at) return ''
  return new Date(props.message.created_at).toLocaleString()
})
const userTimeText = computed(() => formatMessageTime(props.message.created_at))

function handleBubbleClick(e) {
  // 正文里的内链（xhanhelper://document/<id>）走应用内跳转，不做整页刷新
  const link = e?.target?.closest?.('a[data-route]')
  if (link) {
    e.preventDefault()
    router.push(link.getAttribute('data-route'))
  }
}

const memExpanded = ref(false)

const showCat = computed(() =>
  !props.isHistory && !contentHtml.value
)

const hasMemories = computed(() => {
  return props.message.role === 'user'
    && props.message.associatedMemories
    && props.message.associatedMemories.length > 0
})

const associatedMemories = computed(() => {
  return hasMemories.value ? props.message.associatedMemories : []
})

// --- 用户消息操作栏（桌面 hover / 触屏点气泡切换） ---
const isImageOnly = computed(() => isUser.value && !String(props.message.content || '').trim())

const userActions = computed(() => buildUserActions({
  message: props.message,
  isAdmin: isAdmin.value,
  isHistory: props.isHistory,
  isEphemeral: props.isEphemeral,
  isStreaming: props.isStreaming,
  busy: props.actionBusy
}))

const costInfo = computed(() => formatMessageCost(props.cost))

function isCoarsePointer() {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(hover: none), (pointer: coarse)').matches
}

function onUserBubbleClick(e) {
  if (!isCoarsePointer()) return
  if (isImageOnly.value) return
  const target = e?.target
  if (target?.closest?.('a, button, img, .mem-toggle')) return
  const sel = typeof window !== 'undefined' ? window.getSelection?.() : null
  if (sel && !sel.isCollapsed) return
  emit('toggle-actions', props.message.id)
}

function copyContent() {
  // 局域网 http 或权限被拒时 clipboard API 不可用，utils/document 里有 execCommand 兜底
  writeClipboard(props.message.content || '')
    .then(() => nMessage.success('已复制'))
    .catch((e) => {
      console.error('Copy message failed', e)
      nMessage.error(errorMessage(e, '复制失败'))
    })
}

function onFork() {
  if (!userActions.value.fork.visible || userActions.value.fork.disabled) return
  emit('fork-message', props.message)
}

function onRewind() {
  if (!userActions.value.rewind.visible || userActions.value.rewind.disabled) return
  emit('rewind-message', props.message)
}

function openDebug() {
  if (!userActions.value.debug.visible) return
  router.push(`/admin/message-debug/${props.message.id}`)
}

function costTitle() {
  if (!costInfo.value) return ''
  if (costInfo.value.unpricedModels.length) return `含未定价模型：${costInfo.value.unpricedModels.join('、')}`
  return '本条消息消耗'
}
</script>

<template>
  <div
    class="msg-wrapper"
    :style="{ display: 'flex', marginBottom: isTool ? '0' : 'var(--space-md)' }"
    @click="handleBubbleClick"
  >

    <!-- 用户消息 -->
    <div v-if="isUser" style="width: 100%; display: flex; justify-content: flex-end;">
      <div style="display: flex; flex-direction: column; align-items: flex-end; max-width: 85%;">
        <div class="user-bubble" style="border-radius: 16px 16px 4px 16px; padding: 10px 14px; font-size: var(--chat-font-size); line-height: 1.6; position: relative;" @click="onUserBubbleClick">
          <div v-if="imageIds.length" class="user-images" :class="{ single: imageIds.length === 1 }">
            <button
              v-for="(id, i) in imageIds"
              :key="id"
              type="button"
              class="user-image-btn"
              @click.stop="previewIndex = i"
            >
              <AuthImage :src="`/api/images/${id}/file`" />
            </button>
          </div>
          <div v-if="message.content" class="message-content" v-html="contentHtml" style="margin: 0; overflow-wrap: break-word;"></div>
        </div>
        <div v-if="hasMemories" class="associated-memories">
          <div class="mem-toggle" @click="memExpanded = !memExpanded">
            <span class="mem-toggle-icon">{{ memExpanded ? '▾' : '▸' }}</span>
            关联了 {{ associatedMemories.length }} 条记忆
          </div>
          <div v-if="memExpanded" class="mem-list">
            <div v-for="mem in associatedMemories" :key="mem.id" class="mem-card">
              <div class="mem-key">{{ mem.memory_key }}</div>
              <div class="mem-value">{{ mem.memory_value }}</div>
            </div>
          </div>
        </div>
        <div
          class="user-action-bar"
          :class="{ open: actionsOpen, 'image-only': isImageOnly }"
        >
          <button
            v-if="userActions.copy.visible"
            type="button"
            class="action-btn"
            aria-label="复制内容"
            title="复制内容"
            @click.stop="copyContent"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>
          </button>
          <button
            v-if="userActions.fork.visible"
            type="button"
            class="action-btn"
            aria-label="从此消息分叉"
            title="从此消息分叉"
            :disabled="userActions.fork.disabled"
            @click.stop="onFork"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 4v10a4 4 0 0 0 4 4h8"/><path d="M14 14l4 4-4 4"/></svg>
          </button>
          <button
            v-if="userActions.rewind.visible"
            type="button"
            class="action-btn danger"
            aria-label="回退到此消息"
            title="回退到此消息"
            :disabled="userActions.rewind.disabled"
            @click.stop="onRewind"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 14L4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/></svg>
          </button>
          <span
            v-if="costInfo"
            class="action-cost"
            :title="costTitle()"
            :aria-label="costTitle()"
          >{{ costInfo.text }}</span>
          <span v-if="userTimeText" class="action-time">{{ userTimeText }}</span>
          <button
            v-if="userActions.debug.visible"
            type="button"
            class="action-btn"
            aria-label="调试此消息"
            title="调试此消息"
            @click.stop="openDebug"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 8a4 4 0 0 1 8 0v6a4 4 0 0 1-8 0z"/><path d="M4 10h4M16 10h4M4 15h4M16 15h4M12 4V2"/></svg>
          </button>
        </div>
      </div>
    </div>

    <!-- 工具结果消息 -->
    <div v-else-if="isTool" style="width: 100%; display: flex;">
      <div style="flex: 1; min-width: 0; max-width: 100%; padding: 0 var(--space-sm);">
        <div class="tool-result-line">
          <span class="tool-check">✅</span>
          <span class="tool-summary-text">{{ message.content }}</span>
        </div>
      </div>
    </div>

    <!-- AI 消息 -->
    <div v-else style="width: 100%; display: flex;">
      <div style="flex: 1; min-width: 0; max-width: 100%; border-radius: var(--radius-lg); padding: var(--space-xs) var(--space-sm);">
        <div v-if="speechActive || contentHtml" class="assistant-content" style="font-size: var(--chat-font-size); line-height: 1.7; color: var(--color-text);">
          <div v-if="speechActive" class="message-content speech-content" style="margin: 0; white-space: pre-wrap; overflow-wrap: break-word;"><span
            v-for="(sentence, i) in speech.sentences"
            :key="i"
            :class="i < speech.index ? 'speech-done' : (i === speech.index ? 'speech-now' : 'speech-todo')"
          >{{ sentence }}</span></div>
          <div v-else class="message-content" v-html="contentHtml" style="margin: 0; overflow-wrap: break-word;"></div>
        </div>
        <ArtifactCards :items="message.artifacts || []" />
        <!-- 生成图是私有的，读取接口要求鉴权 + owner -->
        <ImageCards v-if="imageCards.length" :items="imageCards" @stop="stopChatStream" />
        <WaitingAnimation v-if="showCat" class="bubble-cat" />
        <ThinkingBlock :reasoning="message.reasoning" :done="message.reasoningDone" :is-history="isHistory" :has-content="!!(message.content)" />
        <div v-if="assistantTimeText" class="msg-time assistant-time">{{ assistantTimeText }}</div>
      </div>
    </div>

    <ImageLightbox
      v-if="previewIndex >= 0"
      :sources="imageSources"
      :start-index="previewIndex"
      :visible="true"
      @close="previewIndex = -1"
    />
  </div>
</template>

<style scoped>
.speech-todo { opacity: 0.45; }
.speech-now { font-weight: 600; color: var(--app-accent); }
.speech-done { opacity: 1; }

.user-bubble {
  /* flex item 按 fit-content 定宽，长 URL 的 min-content 会顶穿 85% 父列（overflow-wrap 不改善 min-content），必须自己封顶 */
  max-width: 100%;
  background: var(--color-user-bubble);
  color: var(--color-user-text);
  border: 0.5px solid rgba(42, 127, 88, 0.12);
}
.user-bubble :deep(p) { margin: 0; }
.user-images {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin-bottom: 6px;
}
.user-images.single { display: block; }
.user-image-btn {
  width: 84px;
  height: 84px;
  padding: 0;
  border: 0;
  border-radius: 10px;
  overflow: hidden;
  cursor: zoom-in;
  background: var(--color-tool);
}
.user-images.single .user-image-btn { width: 168px; height: 168px; }
.user-image-btn:hover { opacity: 0.92; }
.user-bubble .message-content:last-child { margin-bottom: 0; }
.assistant-content :deep(p) { margin: 0; }
[data-theme="dark"] .user-bubble {
  background: var(--color-user-bubble);
  color: var(--color-user-text);
  border-color: rgba(144, 212, 168, 0.16);
}
.status-badge { margin-top: var(--space-sm); }
.msg-time {
  font-size: 11px;
  color: var(--color-text-muted);
  margin-top: 2px;
  opacity: 0;
  transition: opacity 0.2s;
}
.msg-wrapper:hover .msg-time { opacity: 1; }

.user-action-bar {
  display: flex;
  align-items: center;
  gap: 4px;
  margin-top: 2px;
  margin-right: 2px;
  min-height: 18px;
  color: var(--color-text-muted);
  font-size: 11px;
  opacity: 0;
  pointer-events: none;
  transition: opacity 0.2s;
}
.user-action-bar.open {
  opacity: 1;
  pointer-events: auto;
}
/* hover 显示只对真正能 hover 的精细指针生效，避免触屏 sticky hover / 焦点压过 .open */
@media (hover: hover) and (pointer: fine) {
  .msg-wrapper:hover .user-action-bar,
  .msg-wrapper:focus-within .user-action-bar {
    opacity: 1;
    pointer-events: auto;
  }
}
.action-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: inherit;
  cursor: pointer;
}
.action-btn svg { width: 15px; height: 15px; }
.action-btn:hover:not(:disabled) { color: var(--color-text); background: var(--color-surface); }
.action-btn.danger:hover:not(:disabled) { color: var(--color-danger); }
.action-btn:disabled { opacity: 0.4; cursor: not-allowed; }
.action-cost, .action-time { white-space: nowrap; line-height: 1; }
.action-cost { color: var(--color-text-muted); }

.bubble-cat {
  width: 34px;
  margin-top: 4px;
}
.bubble-cat :deep(svg) {
  transform: scale(0.4);
  transform-origin: top left;
}
.assistant-time { margin-left: 2px; }

.msg-wrapper {
  cursor: default;
}

.associated-memories {
  margin-top: 6px;
  max-width: 280px;
}
.mem-toggle {
  font-size: 12px;
  color: var(--color-text-muted);
  cursor: pointer;
  user-select: none;
  padding: 2px 0;
}
.mem-toggle:hover {
  color: var(--color-primary);
}
.mem-toggle-icon {
  display: inline-block;
  width: 12px;
}
.mem-list {
  margin-top: 4px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.mem-card {
  background: var(--color-surface);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  padding: 6px 10px;
  text-align: left;
}
.mem-key {
  font-size: 12px;
  font-weight: 600;
  color: var(--color-text);
  margin-bottom: 2px;
}
.mem-value {
  font-size: 12px;
  color: var(--color-text-muted);
  line-height: 1.5;
}

.tool-result-line {
  display: flex;
  align-items: baseline;
  gap: 6px;
  padding: 0;
}
.tool-check {
  font-size: 11px;
  flex-shrink: 0;
}
.tool-summary-text {
  font-size: 12px;
  color: var(--color-text-muted);
  line-height: 1.5;
}
.tool-time {
  margin-left: auto;
  padding-left: 12px;
  flex-shrink: 0;
}

@media (hover: none), (pointer: coarse) {
  .user-action-bar {
    min-height: 32px;
    gap: 2px;
  }
  .user-action-bar.open,
  .user-action-bar.image-only {
    opacity: 1;
    pointer-events: auto;
  }
  .action-btn {
    width: 32px;
    height: 32px;
  }
}
</style>
