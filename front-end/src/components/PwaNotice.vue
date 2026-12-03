<script setup>
import { usePWA } from '@/pwa'

defineProps({
  // 登录/分享这类裸路由没有 AppShell 的 flex 布局，只能浮在底部
  fixed: { type: Boolean, default: false }
})

const { needRefresh, offline, applyUpdate, dismissUpdate } = usePWA()
</script>

<template>
  <div
    v-if="needRefresh"
    class="pwa-notice"
    :class="{ 'is-fixed': fixed }"
    role="status"
    aria-live="polite"
  >
    <span class="pwa-notice-text">新版本已就绪</span>
    <button type="button" class="pwa-notice-primary" @click="applyUpdate">刷新</button>
    <button type="button" class="pwa-notice-ghost" @click="dismissUpdate">稍后</button>
  </div>
  <div
    v-else-if="offline"
    class="pwa-notice pwa-notice-offline"
    :class="{ 'is-fixed': fixed }"
    role="status"
    aria-live="polite"
  >
    <span class="pwa-notice-dot" aria-hidden="true"></span>
    <span class="pwa-notice-text">离线中 · 数据可能不是最新</span>
  </div>
</template>

<style scoped>
/* AppShell 里是普通 flex 行（压在底部 Tab 上方、聊天输入卡下方），不遮任何内容 */
.pwa-notice {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  flex-shrink: 0;
  padding: 8px 14px;
  background: var(--color-surface-strong);
  border-top: 0.5px solid var(--color-border);
  color: var(--color-text);
  font-size: 13px;
  line-height: 1.4;
}
.pwa-notice.is-fixed {
  position: fixed;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: 3000;
  padding-bottom: calc(var(--safe-bottom, 0px) + 8px);
  box-shadow: 0 -6px 18px rgba(59, 46, 31, 0.07);
}
.pwa-notice-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.pwa-notice button {
  flex: none;
  border: 0;
  border-radius: 999px;
  padding: 5px 12px;
  font-size: 12.5px;
  line-height: 1.4;
  cursor: pointer;
}
.pwa-notice-primary {
  background: var(--color-primary);
  color: #fff;
}
[data-theme="dark"] .pwa-notice-primary {
  color: #10221B;
}
.pwa-notice-ghost {
  background: transparent;
  color: var(--color-text-secondary);
  padding-right: 6px;
}
.pwa-notice-offline {
  gap: 8px;
  color: var(--color-text-secondary);
  font-size: 12.5px;
}
.pwa-notice-dot {
  flex: none;
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--color-warning);
}
</style>
