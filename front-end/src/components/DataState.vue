<script setup>
import { computed } from 'vue'
import { NButton, NEmpty, NSpin } from 'naive-ui'
import { resolveDataState } from '@/utils/dataState'

const props = defineProps({
  loading: { type: Boolean, default: false },
  error: { type: String, default: '' },
  // 不做 Boolean 强转：漏传/非布尔时 resolveDataState 抛 TypeError，避免 loading/error 被吞成 content
  empty: { required: true, validator: (v) => typeof v === 'boolean' },
  emptyText: { type: String, default: '暂无数据' },
  retryText: { type: String, default: '重试' }
})

defineEmits(['retry'])

const state = computed(() => resolveDataState({
  loading: props.loading,
  error: props.error,
  empty: props.empty
}))
</script>

<template>
  <div class="data-state" :class="`is-${state}`" :aria-busy="state === 'loading' ? 'true' : undefined">
    <div v-if="state === 'loading'" class="state-center">
      <NSpin size="small" />
    </div>
    <div v-else-if="state === 'error'" class="state-center state-error" role="alert">
      <p class="state-msg">{{ error }}</p>
      <NButton v-if="retryText" size="small" secondary @click="$emit('retry')">{{ retryText }}</NButton>
    </div>
    <slot v-else-if="state === 'empty'" name="empty">
      <div class="state-center state-empty">
        <NEmpty :description="emptyText" />
      </div>
    </slot>
    <slot v-else />
  </div>
</template>

<style scoped>
.state-center {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 40px 12px;
}
.state-msg {
  margin: 0;
  max-width: 420px;
  font-size: 12.5px;
  line-height: 1.6;
  color: var(--color-text-secondary);
  text-align: center;
}
</style>
