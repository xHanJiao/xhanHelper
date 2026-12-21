<script setup>
import { computed, ref } from 'vue'
import { useMessage } from 'naive-ui'
import AuthImage from '@/components/media/AuthImage.vue'
import ImageLightbox from '@/components/media/ImageLightbox.vue'
import ChatCardStrip from '@/components/chat/ChatCardStrip.vue'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import { imageCardStatus } from '@/utils/imageCards'

const props = defineProps({
  items: { type: Array, default: () => [] }
})
const emit = defineEmits(['stop'])
const nMessage = useMessage()

const statusOf = imageCardStatus

function titleOf(card) {
  switch (statusOf(card)) {
    case 'generating': return '正在生成图片…'
    case 'error': return '这次没有生成成功'
    case 'unavailable': return '图片已清理'
    default: return '图片已生成'
  }
}

function subOf(card) {
  const status = statusOf(card)
  if (status === 'generating') return '模型正在出图…'
  if (status === 'error') return card.error || '生成失败'
  const meta = [card.resolution || '1K', card.ratio].filter(Boolean).join(' · ')
  if (status === 'unavailable') return meta || '超过保留期'
  return card.width && card.height ? `${meta} · ${card.width}×${card.height}` : meta
}

const readyCards = computed(() => props.items.filter((c) => statusOf(c) === 'ready'))
const sources = computed(() => readyCards.value.map((c) => c.url))
const previewIndex = ref(-1)

function open(card) {
  const i = readyCards.value.findIndex((c) => c.id === card.id)
  if (i >= 0) previewIndex.value = i
}

async function download(card) {
  try {
    const blob = await api.blob(card.url)
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `generated-${card.id}.${blob.type === 'image/png' ? 'png' : 'jpg'}`
    a.click()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  } catch (e) {
    console.error('Download generated image failed', e)
    nMessage.error(errorMessage(e, '下载失败，请稍后重试'))
  }
}
</script>

<template>
  <ChatCardStrip :items="items">
    <template #default="{ item }">
      <div
        class="gen-card"
        :class="{ clickable: statusOf(item) === 'ready' }"
        :role="statusOf(item) === 'ready' ? 'button' : undefined"
        :tabindex="statusOf(item) === 'ready' ? 0 : undefined"
        :aria-label="statusOf(item) === 'ready' ? '查看大图' : titleOf(item)"
        @click="statusOf(item) === 'ready' && open(item)"
        @keydown.enter="statusOf(item) === 'ready' && open(item)"
      >
        <div class="thumb">
          <AuthImage v-if="statusOf(item) === 'ready'" :src="item.url" />
          <div v-else-if="statusOf(item) === 'generating'" class="skeleton"><span class="spinner"></span></div>
          <div v-else-if="statusOf(item) === 'error'" class="error-mark">!</div>
          <div v-else class="cleared">图片已清理</div>
        </div>

        <div class="copy">
          <div class="card-title">{{ titleOf(item) }}</div>
          <div class="card-sub">{{ subOf(item) }}</div>
          <div class="card-foot">
            <span v-if="statusOf(item) === 'ready'">JPEG</span>
            <span v-else-if="statusOf(item) === 'error'">请求已结束</span>
            <span v-else-if="statusOf(item) === 'generating'">{{ [item.resolution || '1K', item.ratio].filter(Boolean).join(' · ') }}</span>
            <span class="spacer"></span>
            <button
              v-if="statusOf(item) === 'generating'"
              type="button"
              class="link-btn"
              @click.stop="emit('stop')"
            >停止</button>
            <button
              v-else-if="statusOf(item) === 'ready'"
              type="button"
              class="icon-btn"
              aria-label="下载原图"
              title="下载原图"
              @click.stop="download(item)"
            >↓</button>
          </div>
        </div>
      </div>
    </template>
  </ChatCardStrip>

  <ImageLightbox
    v-if="previewIndex >= 0"
    :sources="sources"
    :start-index="previewIndex"
    :visible="true"
    @close="previewIndex = -1"
  />
</template>

<style scoped>
.gen-card {
  flex: 0 0 auto;
  display: flex;
  gap: 10px;
  width: 220px;
  height: 96px;
  padding: 9px;
  border: 0.5px solid var(--color-border);
  border-radius: 11px;
  background: var(--color-input);
  text-align: left;
  box-shadow: 0 4px 14px rgba(0, 0, 0, 0.04);
}
.gen-card.clickable { cursor: zoom-in; }
.gen-card.clickable:hover {
  border-color: var(--color-border-strong);
  background: var(--color-primary-soft);
}
.thumb {
  position: relative;
  flex: 0 0 64px;
  width: 64px;
  height: 64px;
  border-radius: 8px;
  overflow: hidden;
  background: var(--color-tool);
}
.thumb :deep(.auth-image) { width: 100%; height: 100%; }
.skeleton {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  background:
    linear-gradient(110deg, transparent 20%, rgba(255, 255, 255, 0.4) 42%, transparent 64%),
    var(--color-tool);
  background-size: 220% 100%, 100% 100%;
  animation: shimmer 1.4s linear infinite;
}
@keyframes shimmer { to { background-position: -220% 0, 0 0; } }
.spinner {
  width: 15px;
  height: 15px;
  border-radius: 50%;
  border: 2px solid var(--color-border-strong);
  border-top-color: var(--color-primary);
  animation: spin 0.8s linear infinite;
}
@keyframes spin { to { transform: rotate(360deg); } }
.error-mark {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  color: var(--color-danger, #b34a3c);
  font-size: 20px;
  font-weight: 800;
  background: rgba(179, 74, 60, 0.1);
}
.cleared {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  padding: 6px;
  color: var(--color-text-muted);
  font-size: 10px;
  text-align: center;
  line-height: 1.3;
}
.copy {
  display: flex;
  min-width: 0;
  flex: 1;
  flex-direction: column;
  justify-content: center;
  gap: 3px;
}
.card-title {
  color: var(--color-text);
  font-size: 13.5px;
  font-weight: 600;
  line-height: 1.3;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.card-sub {
  color: var(--color-text-secondary);
  font-size: 11.5px;
  line-height: 1.35;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.card-foot {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--color-text-muted);
  font-size: 10px;
  line-height: 1.3;
  min-height: 16px;
}
.spacer { flex: 1; }
.link-btn {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  font: inherit;
  font-size: 10px;
  cursor: pointer;
}
.link-btn:hover { text-decoration: underline; }
.icon-btn {
  display: inline-grid;
  place-items: center;
  width: 18px;
  height: 18px;
  padding: 0;
  border: 0.5px solid var(--color-border);
  border-radius: 6px;
  background: transparent;
  color: var(--color-text-secondary);
  font-size: 11px;
  line-height: 1;
  cursor: pointer;
}
.icon-btn:hover { color: var(--color-primary); border-color: var(--color-border-strong); }
@media (max-width: 1099px) {
  .gen-card { width: 200px; }
}
</style>
