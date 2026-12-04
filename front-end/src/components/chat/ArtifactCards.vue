<script setup>
import { useRouter } from 'vue-router'
import ChatCardStrip from '@/components/chat/ChatCardStrip.vue'

// 一轮多卡：收起只露第一张 + 「＋N」，点开横滑全部；展开后 8 秒自动收回。
const props = defineProps({
  items: { type: Array, default: () => [] }
})

const router = useRouter()

function open(id) {
  router.push(`/artifacts/${id}`)
}
</script>

<template>
  <ChatCardStrip :items="items">
    <template #default="{ item }">
      <button type="button" class="card" @click="open(item.id)">
        <span class="card-title">{{ item.title || '未命名页面' }}</span>
        <span v-if="item.summary" class="card-summary">{{ item.summary }}</span>
        <span class="card-meta">灵阅 · HTML</span>
      </button>
    </template>
  </ChatCardStrip>
</template>

<style scoped>
.card {
  flex: 0 0 auto;
  width: 220px;
  height: 96px;
  overflow: hidden;
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 10px 12px;
  border: 0.5px solid var(--color-border);
  border-radius: 11px;
  background: var(--color-input);
  text-align: left;
  cursor: pointer;
  transition: background var(--transition-fast), border-color var(--transition-fast);
}
.card:hover {
  background: var(--color-primary-soft);
  border-color: var(--color-border-strong);
}
.card-title {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--color-text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.card-summary {
  font-size: 11.5px;
  line-height: 1.5;
  color: var(--color-text-secondary);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.card-meta {
  margin-top: auto;
  font-size: 10px;
  color: var(--color-text-muted);
}
@media (max-width: 1099px) {
  .card { width: 200px; }
}
</style>
