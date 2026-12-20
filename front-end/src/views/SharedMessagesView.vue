<script setup>
// 公开分享兜底页：消息分享已下线（保留路由），文档分享仍可查看。

</script>

<template>
  <div class="offline-page">
    <header class="offline-top">
      <b>xhanHelper · 分享</b>
      <span>/s/messages/•••••••••</span>
    </header>
    <main class="offline-body">
      <div class="offline-card">
        <div class="offline-icon" aria-hidden="true">↗</div>
        <h2>消息分享已下线</h2>
        <p>该分享链接已无法查看。<br>你仍可以打开 xhanHelper 继续对话。</p>
        <router-link class="offline-btn" to="/chat">打开 xhanHelper</router-link>
      </div>
    </main>
  </div>
</template>

<style scoped>
.offline-page {
  min-height: 100dvh;
  display: flex;
  flex-direction: column;
  background: var(--color-bg-page);
  color: var(--color-text);
}

.offline-top {
  height: 46px;
  padding: 0 20px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  border-bottom: 0.5px solid var(--color-border);
  color: var(--color-text-secondary);
  font-size: 12px;
}

.offline-top b {
  color: var(--color-text);
  font-size: 13px;
}

.offline-body {
  flex: 1;
  display: grid;
  place-items: center;
  padding: 36px 24px;
}

.offline-card {
  width: min(420px, 100%);
  text-align: center;
  padding: 34px 28px 30px;
  border-radius: 16px;
  background: var(--color-surface-strong);
  border: 0.5px solid var(--color-border);
  box-shadow: var(--shadow-md);
}

.offline-icon {
  width: 46px;
  height: 46px;
  margin: 0 auto 12px;
  border-radius: 14px;
  display: grid;
  place-items: center;
  background: var(--color-primary-soft);
  color: var(--color-primary);
  font-size: 21px;
}

.offline-card h2 {
  margin: 0 0 8px;
  font-size: 17px;
  font-weight: 600;
  color: var(--color-text);
}

.offline-card p {
  margin: 0 0 18px;
  font-size: 13px;
  color: var(--color-text-secondary);
  line-height: 1.65;
}

.offline-btn {
  display: inline-flex;
  align-items: center;
  height: 34px;
  padding: 0 18px;
  border-radius: 999px;
  background: var(--color-primary);
  color: #fff;
  font-size: 13px;
  font-weight: 600;
  text-decoration: none;
}

[data-theme="dark"] .offline-btn {
  color: #10221B;
}
</style>
