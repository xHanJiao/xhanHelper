<script setup>
import { computed, onBeforeUnmount, ref } from 'vue'

// 通用卡片条：收起只露第一张 + 「＋N」，展开横向滚动，8 秒自动收回；
// 鼠标/焦点在条子里时暂停计时。卡片内容由默认插槽按 item 渲染。
const props = defineProps({
  items: { type: Array, default: () => [] },
  autoCollapseMs: { type: Number, default: 8000 }
})

const expanded = ref(false)
let timer = null

const visible = computed(() => (expanded.value ? props.items : props.items.slice(0, 1)))

function clearTimer() {
  if (timer) {
    clearTimeout(timer)
    timer = null
  }
}

function startTimer() {
  clearTimer()
  timer = setTimeout(() => { expanded.value = false }, props.autoCollapseMs)
}

function toggle() {
  expanded.value = !expanded.value
  if (expanded.value) startTimer()
  else clearTimer()
}

function pause() {
  if (expanded.value) clearTimer()
}

function resume() {
  if (expanded.value && !timer) startTimer()
}

onBeforeUnmount(clearTimer)
</script>

<template>
  <div
    v-if="items.length"
    class="cards"
    :class="{ expanded }"
    @mouseenter="pause"
    @mouseleave="resume"
    @focusin="pause"
    @focusout="resume"
  >
    <template v-for="item in visible" :key="item.id">
      <slot :item="item" />
    </template>

    <button v-if="items.length > 1" type="button" class="more" @click="toggle">
      {{ expanded ? '收起' : `＋${items.length - 1}` }}
    </button>
  </div>
</template>

<style scoped>
.cards {
  display: flex;
  align-items: stretch;
  gap: 8px;
  margin-top: 8px;
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: none;
}
.cards::-webkit-scrollbar { display: none; }
.more {
  flex: 0 0 auto;
  width: 46px;
  height: 96px;
  border: 0.5px dashed var(--color-border-strong);
  border-radius: 11px;
  background: transparent;
  color: var(--color-text-muted);
  font-size: 12px;
  cursor: pointer;
}
.more:hover { background: var(--color-primary-soft); color: var(--color-primary); }
</style>
