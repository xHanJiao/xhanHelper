<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, useMessage } from 'naive-ui'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import DataState from '@/components/DataState.vue'
import PageTopBar from '@/components/PageTopBar.vue'

// 灵阅详情：整页 HTML 放进 iframe，背景全透明交给纸张底。
// 安全：产物入库时已清洗（script/iframe/form 删除、on* 与外部 URL 过滤）并内嵌 CSP
// （default-src 'none'），iframe 只给 allow-same-origin，不给 allow-scripts / forms /
// top-navigation。
// 为什么不用 srcdoc + sandbox=""：产物自带的 CSS `:target` 放大层靠点 `#锚点` 跳转，
// srcdoc 里点它会导航到 about:srcdoc#… 把文档卸载成白屏；sandbox="" 的不透明源又不让
// 跳到 blob: 文档。所以内容走 blob URL、sandbox 放开 allow-same-origin —— 锚点是同文档
// 跳转，放大层就能像 macOS 客户端一样展开。
const route = useRoute()
const router = useRouter()
const message = useMessage()

const artifact = ref(null)
const frameSrc = ref('')
const loading = ref(false)
const failed = ref('')
let frameUrl = ''
// 灵阅正文里的 image:<id> 换成 objectURL 后要记得撤销（换篇/卸载时）
const imageObjectURLs = []

const title = computed(() => artifact.value?.title || '灵阅')

function setFrame(markup, imageURLs = []) {
  clearFrame()
  imageObjectURLs.push(...imageURLs)
  if (!markup) return
  // 老页面入库时没有 <meta charset>，blob 头显式声明编码，别让浏览器按西文猜
  frameUrl = URL.createObjectURL(new Blob([markup], { type: 'text/html;charset=utf-8' }))
  frameSrc.value = frameUrl
}

function clearFrame() {
  if (frameUrl) URL.revokeObjectURL(frameUrl)
  frameUrl = ''
  frameSrc.value = ''
  for (const url of imageObjectURLs) URL.revokeObjectURL(url)
  imageObjectURLs.length = 0
}

// 私有图要带 Bearer：blob 文档里既没有相对 URL 解析（实测 Invalid），也带不了头，
// 所以先逐张 fetch 成 objectURL，再替换 src 塞进 iframe。
// 属性名大小写不敏感、单双引号都认（模型手写 HTML 不保证小写）。
const IMG_REF_RE = /\bsrc\s*=\s*["']image:([^"']+)["']/gi
let loadSeq = 0

async function materializeImages(markup) {
  const ids = [...new Set([...markup.matchAll(IMG_REF_RE)].map((m) => m[1]))]
  if (!ids.length) return { markup, urls: [] }
  const urls = new Map()
  await Promise.all(ids.map(async (id) => {
    try {
      const blob = await api.blob(`/api/images/${id}/file?fit=1`)
      // api.blob 只对 401 抛错；404/500 拿回来的是 JSON，别把它当图片塞进 src
      if (!blob.type.startsWith('image/')) throw new Error(`unexpected content-type: ${blob.type}`)
      urls.set(id, URL.createObjectURL(blob))
    } catch (e) {
      // 单张失败只留裂图，不拖垮整页（服务端已按引用 pin 住，正常不会走到这里）
      console.warn('灵阅图片加载失败', id, e)
    }
  }))
  return {
    markup: markup.replace(IMG_REF_RE, (m, id) => (urls.has(id) ? `src="${urls.get(id)}"` : m)),
    urls: [...urls.values()],
  }
}

async function load() {
  const seq = ++loadSeq
  loading.value = true
  failed.value = ''
  // 起手清掉旧正文/iframe：切换 id 失败时不能把旧内容当 content 留在页面上
  artifact.value = null
  clearFrame()
  try {
    const res = await api.get(`/api/artifacts/${route.params.id}`)
    const page = await materializeImages(res.html || '')
    // 快速切换：旧请求晚到就丢弃，别覆盖新页（顺手把这次建好的 objectURL 撤掉）
    if (seq !== loadSeq) {
      for (const url of page.urls) URL.revokeObjectURL(url)
      return
    }
    artifact.value = res
    setFrame(page.markup, page.urls)
  } catch (e) {
    if (seq !== loadSeq) return
    console.error('Failed to load artifact', e)
    artifact.value = null
    clearFrame()
    failed.value = errorMessage(e, '加载失败')
  } finally {
    if (seq === loadSeq) loading.value = false
  }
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
  // 卸载后晚到的 load 不能再 setFrame（否则新建的 blob/objectURL 再也没人撤销）
  loadSeq++
  clearFrame()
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
      <DataState class="artifact-state" :loading="loading" :error="failed" :empty="!artifact" @retry="load">
        <iframe
          v-if="frameSrc"
          class="frame"
          :src="frameSrc"
          sandbox="allow-same-origin"
          referrerpolicy="no-referrer"
          :title="title"
        ></iframe>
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
@media (max-width: 1099px) {
  .body { padding: 0 8px 8px; }
  .frame { border-radius: 10px; }
}
</style>
