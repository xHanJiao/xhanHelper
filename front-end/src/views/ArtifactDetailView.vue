<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, useMessage } from 'naive-ui'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import DataState from '@/components/DataState.vue'
import PageTopBar from '@/components/PageTopBar.vue'
import { buildArtifactFrame, createFrameLoadGuard } from '@/utils/artifactFrame'

// 灵阅详情（Web 登录态）：iframe 指向低权限内容域（content_origin /a/<id>?t=<短时 token>）。
// 安全：sandbox 只有 allow-scripts（不透明源），无 allow-same-origin / forms / popups / top-navigation，
// 不传 allow；内容域响应头另有硬编码 CSP（零网络）+ sandbox allow-scripts + frame-ancestors。
// 页面如果自导航（离开受控内容域），iframe 会触发第二次 load —— 只允许首次 load，非首次即移除 iframe
// 并提示；点「重新打开」会重新请求 render-url 取新 token（TTL 60s，不能复用旧 src）。
const route = useRoute()
const router = useRouter()
const message = useMessage()

const artifact = ref(null)
const frame = ref(null)
const loading = ref(false)
const failed = ref('')
const frameReset = ref(false)
const guard = createFrameLoadGuard()
let loadSeq = 0
let frameKey = 0

const title = computed(() => artifact.value?.title || '灵阅')

async function load() {
  const seq = ++loadSeq
  loading.value = true
  failed.value = ''
  frameReset.value = false
  artifact.value = null
  frame.value = null
  guard.reset()
  try {
    const id = route.params.id
    const [meta, render] = await Promise.all([
      api.get(`/api/artifacts/${id}`),
      api.get(`/api/artifacts/${id}/render-url`)
    ])
    if (seq !== loadSeq) return
    artifact.value = meta
    frame.value = buildArtifactFrame(render, meta?.title || '灵阅')
    frameKey += 1
  } catch (e) {
    if (seq !== loadSeq) return
    console.error('Failed to load artifact', e)
    artifact.value = null
    frame.value = null
    failed.value = errorMessage(e, '加载失败')
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

function onFrameLoad() {
  if (!frame.value) return
  if (guard.onLoad() === 'reset') {
    frame.value = null
    frameReset.value = true
    guard.reset()
  }
}

// 重新打开：必须重新调用 render-url（新 token，TTL 60s），不能复用旧 src。
async function reopen() {
  await load()
}

async function share() {
  try {
    const res = await api.post(`/api/artifacts/${route.params.id}/share`, {})
    const url = window.location.origin + (res.url || '')
    await navigator.clipboard.writeText(url)
    message.success('分享链接已复制（30 天内有效）')
  } catch (e) {
    console.error('Failed to share artifact', e)
    message.error(errorMessage(e, '创建分享链接失败'))
  }
}

async function remove() {
  if (!window.confirm(`删除「${title.value}」？删除后不可恢复。`)) return
  try {
    await api.delete(`/api/artifacts/${route.params.id}`)
    message.success('已删除')
    router.replace('/artifacts')
  } catch (e) {
    console.error('Failed to delete artifact', e)
    message.error(errorMessage(e, '删除失败'))
  }
}

onMounted(load)
watch(() => route.params.id, (id) => { if (id) load() })
onBeforeUnmount(() => {
  loadSeq++
  frame.value = null
  guard.reset()
})
</script>

<template>
  <div class="page">
    <PageTopBar :title="title">
      <template #right>
        <NButton v-if="artifact" size="small" quaternary @click="share">分享</NButton>
        <NButton v-if="artifact" size="small" quaternary style="color: var(--color-danger)" @click="remove">删除</NButton>
      </template>
    </PageTopBar>

    <div class="body">
      <DataState class="artifact-state" :loading="loading" :error="failed" :empty="!artifact && !frameReset" @retry="load">
        <iframe
          v-if="frame"
          :key="frameKey"
          class="frame"
          :src="frame.src"
          :title="frame.title"
          :sandbox="frame.sandbox"
          :referrerpolicy="frame.referrerpolicy"
          @load="onFrameLoad"
        ></iframe>
        <div v-else-if="frameReset" class="frame-reset">
          <p>页面已离开受控内容，为保护账号已停止显示。</p>
          <NButton size="small" type="primary" @click="reopen">重新打开</NButton>
        </div>
      </DataState>
    </div>
  </div>
</template>

<style scoped>
.page { height: 100%; display: flex; flex-direction: column; min-height: 0; }
.body { flex: 1; min-height: 0; display: flex; padding: 0 12px 12px; }
.frame {
  flex: 1;
  width: 100%;
  border: 0.5px solid var(--color-border);
  border-radius: 12px;
  background: #fff;
  box-shadow: var(--shadow-md);
}
[data-theme="dark"] .frame { background: #FBF6EC; }
.artifact-state { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.artifact-state :deep(.state-center) { flex: 1; justify-content: center; }
.frame-reset {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 12px;
  text-align: center;
  color: var(--color-text-secondary);
}
@media (max-width: 1099px) {
  .body { padding: 0 8px 8px; }
  .frame { border-radius: 10px; }
}
</style>
