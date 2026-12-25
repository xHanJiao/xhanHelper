<script setup>
import { ref, computed, onMounted, onUnmounted, watch } from 'vue'
import { NCard, NSpin, NSelect, NTabs, NTabPane } from 'naive-ui'
import { Chart, registerables } from 'chart.js'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import PageTopBar from '@/components/PageTopBar.vue'
import CostCenterTab from '@/components/CostCenterTab.vue'
import LLMIOAuditTab from '@/components/LLMIOAuditTab.vue'
import SubAgentTab from '@/components/SubAgentTab.vue'
import { isMacEmbedded } from '@/utils/embed'
import { tokenColor } from '@/styles/tokens'
import {
  categoryLabel, scenarioLabel, scenarioCategory, mergeScenarioRows,
  fmtTokens, fmtCount, fmtMoney, fmtMs, fmtPercent
} from '@/utils/costLabels'

Chart.register(...registerables)

const activeTab = ref('overview')
const health = ref(null)
const hooks = ref(null)
const error = ref(null)
const costSummary = ref(null)
const costExpense = ref(null)
const costExpenseToday = ref(null)
const costStats = ref(null)
const costError = ref('')
const lastUpdated = ref('')

const refreshOptions = [
  { label: '关闭', value: 0 },
  { label: '5 秒', value: 5000 },
  { label: '10 秒', value: 10000 },
  { label: '30 秒', value: 30000 },
  { label: '60 秒', value: 60000 }
]
const refreshInterval = ref(60000)
let timer = null
let charts = []

function localDay(d) {
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${day}`
}

function restartTimer() {
  clearInterval(timer)
  if (refreshInterval.value > 0) {
    timer = setInterval(() => {
      fetchHealth()
      fetchHooks()
      fetchOverviewCost()
    }, refreshInterval.value)
  }
}
watch(refreshInterval, restartTimer)

async function fetchHealth() {
  try {
    health.value = await api.get('/api/admin/health')
    error.value = null
    lastUpdated.value = new Date().toLocaleTimeString('zh-CN', { hour12: false })
  } catch (e) {
    error.value = errorMessage(e, '获取失败')
  }
}

async function fetchHooks() {
  try { hooks.value = await api.get('/api/admin/hooks') }
  catch (e) { console.error('[admin] hooks:', e) }
}

async function fetchOverviewCost() {
  const today = localDay(new Date())
  const start = new Date()
  start.setDate(start.getDate() - 6)
  try {
    const [summary, expense, expenseToday, stats] = await Promise.all([
      api.get('/api/admin/cost/summary'),
      api.get(`/api/admin/cost/expense?start=${localDay(start)}&end=${today}`),
      api.get(`/api/admin/cost/expense?start=${today}&end=${today}`),
      api.get(`/api/admin/cost/stats?start=${today}&end=${today}&group_by=sub_category`)
    ])
    costSummary.value = summary
    costExpense.value = expense
    costExpenseToday.value = expenseToday
    costStats.value = stats
    costError.value = ''
  } catch (e) {
    console.error('[admin] overview cost:', e)
    costError.value = errorMessage(e, '获取失败')
  }
}

const panicTotal = computed(() => {
  const m = health.value?.counters?.panic_counts || {}
  return Object.values(m).reduce((s, x) => s + (x.calls || 0), 0)
})

const activeConversations = computed(() => {
  const v = health.value?.snapshots?.active_conversations
  return v == null ? '—' : v
})

const today = computed(() => costSummary.value?.today || {})
const todaySpend = computed(() => costExpenseToday.value?.total || 0)
const yesterdaySpend = computed(() => {
  const d = new Date()
  d.setDate(d.getDate() - 1)
  const key = localDay(d)
  return (costExpense.value?.days || []).find(x => x.date === key)?.cost || 0
})
const spendDelta = computed(() => {
  if (!yesterdaySpend.value) return null
  return ((todaySpend.value - yesterdaySpend.value) / yesterdaySpend.value) * 100
})

const avgLatency = computed(() => costStats.value?.total?.avg_latency_ms || 0)
const errorCount = computed(() => costStats.value?.total?.error_count || 0)
const errorRate = computed(() => costStats.value?.total?.error_rate || 0)

const scenarioRows = computed(() => {
  return mergeScenarioRows(costStats.value?.groups || [], costExpenseToday.value?.sub_categories || [])
    .map(g => ({
      key: g.key,
      name: scenarioLabel(g.key),
      category: categoryLabel(scenarioCategory(g.key)),
      calls: g.call_count || 0,
      tokens: g.total_tokens || 0,
      cost: g.cost || 0,
      avg: g.avg_latency_ms || 0,
      errorRate: g.error_rate || 0
    }))
    .filter(r => r.calls > 0)
    .sort((a, b) => b.cost - a.cost || b.calls - a.calls)
})

const slowest = computed(() => {
  return [...scenarioRows.value].sort((a, b) => b.avg - a.avg)[0]
})

const maxScenarioLatency = computed(() => Math.max(1, ...scenarioRows.value.map(r => r.avg)))

const queueStats = computed(() => health.value?.snapshots?.task_queues || hooks.value?.task_queues || [])

const tasks = computed(() => {
  const h = hooks.value || {}
  return [
    { name: '会话归档', time: h.archive_remaining },
    { name: '图片清理', time: h.image_cleanup_remaining },
    { name: '向量逐出', time: h.vector_evict_remaining },
    { name: '回收站清理', time: h.doc_cleanup_remaining },
    { name: '画像重写', time: h.profile_rewrite_remaining }
  ]
})

const debugQueue = computed(() => health.value?.snapshots?.debug_json_queue || null)
const costQueue = computed(() => health.value?.snapshots?.llm_cost_queue || null)
const localBackup = computed(() => health.value?.snapshots?.local_backup || null)
const vectorStore = computed(() => health.value?.snapshots?.vector_store || null)

const toolRows = computed(() => {
  const m = health.value?.counters?.tool_calls || {}
  const rows = []
  for (const [tool, funcs] of Object.entries(m)) {
    let calls = 0
    let errors = 0
    for (const c of Object.values(funcs || {})) {
      calls += c.calls || 0
      errors += c.errors || 0
    }
    if (calls) rows.push({ tool, calls, errors, rate: calls ? (calls - errors) / calls : 0 })
  }
  return rows.sort((a, b) => b.calls - a.calls).slice(0, 5)
})
const maxToolCalls = computed(() => Math.max(1, ...toolRows.value.map(r => r.calls)))

function fmtMB(v) { if (v == null || v === -1) return 'N/A'; return Number(v).toFixed(1) + ' MB' }
function fmtKB(v) { if (v == null) return '0 KB'; return (v / 1024).toFixed(0) + ' KB' }
function fmtBytes(v) { if (v == null) return '0 MB'; return (v / 1048576).toFixed(1) + ' MB' }
function uptime(s) {
  const total = s || 0
  const d = Math.floor(total / 86400)
  const h = Math.floor((total % 86400) / 3600)
  const m = Math.floor((total % 3600) / 60)
  return d > 0 ? `${d}d ${h}h` : h > 0 ? `${h}h ${m}m` : `${m}m`
}
function latSummary(s) {
  if (!s || !s.count) return '暂无数据'
  return `avg ${fmtMs(s.avg_ms)} · P99 ${fmtMs(s.p99_ms)} · ${s.count} 次`
}

function renderCharts() {
  charts.forEach(c => c.destroy?.())
  charts = []
  const h = health.value
  if (!h) return
  const dark = document.documentElement.getAttribute('data-theme') === 'dark'
  const colors = {
    req: tokenColor('appAccent', dark),
    emb: tokenColor('accentSecondary', dark),
    text: tokenColor('textSecondary', dark)
  }

  const makeLine = (id, label, samples, color) => {
    const canvas = document.getElementById(id)
    if (!canvas) return
    Chart.getChart(id)?.destroy()
    charts.push(new Chart(canvas, {
      type: 'line',
      data: {
        labels: samples.map((_, i) => i + 1),
        datasets: [{ label, data: samples, borderColor: color, backgroundColor: color + '22', fill: true, pointRadius: 0, tension: 0.3 }]
      },
      options: {
        responsive: true,
        maintainAspectRatio: false,
        plugins: { legend: { display: false } },
        scales: {
          x: { display: false },
          y: { beginAtZero: true, ticks: { color: colors.text, callback: v => fmtMs(v) } }
        }
      }
    }))
  }
  if (h.latency?.request?.recent?.length) makeLine('request-lat-chart', '端到端', h.latency.request.recent, colors.req)
  if (h.latency?.embedding?.recent?.length) makeLine('embedding-chart', 'Embedding', h.latency.embedding.recent, colors.emb)
}

watch(health, () => { if (health.value) setTimeout(renderCharts, 80) }, { deep: true })
watch(activeTab, (tab) => { if (tab === 'overview') setTimeout(renderCharts, 50) })

onMounted(() => {
  fetchHealth()
  fetchHooks()
  fetchOverviewCost()
  restartTimer()
})
onUnmounted(() => {
  clearInterval(timer)
  charts.forEach(c => c.destroy?.())
  charts = []
})
</script>

<template>
  <div class="admin-page">
    <PageTopBar v-if="!isMacEmbedded()" title="系统监控" :visible="true">
      <template #right>
        <NSelect v-if="activeTab === 'overview'" v-model:value="refreshInterval" :options="refreshOptions" size="small" style="width: 100px;" />
      </template>
    </PageTopBar>
    <NTabs v-model:value="activeTab" type="line" class="admin-tabs">
      <NTabPane name="overview" tab="概览" />
      <NTabPane name="cost" tab="成本中心" />
      <NTabPane name="llm-io" tab="后处理审计" />
      <NTabPane name="subagent" tab="子任务" />
    </NTabs>

    <div class="admin-body">
      <template v-if="activeTab === 'overview'">
        <NSpin v-if="!health && !error" />
        <div v-if="error" class="error-banner">{{ error }}</div>
        <div v-if="costError" class="error-banner">成本数据获取失败：{{ costError }}</div>

        <template v-if="health">
          <div class="health-bar">
            <div class="health-status">
              <i class="status-dot"></i>
              <div>
                <div class="health-label">服务状态</div>
                <div class="health-value small">{{ error ? '异常' : '正常' }}</div>
                <div class="health-sub">最后更新 {{ lastUpdated || '—' }}</div>
              </div>
            </div>
            <div class="health-item">
              <div class="health-label">运行时间</div>
              <div class="health-value">{{ uptime(health.uptime_seconds) }}</div>
              <div class="health-sub">进程内计时</div>
            </div>
            <div class="health-item">
              <div class="health-label">goroutines</div>
              <div class="health-value">{{ health.goroutines ?? '—' }}</div>
              <div class="health-sub">实时</div>
            </div>
            <div class="health-item">
              <div class="health-label">堆内存</div>
              <div class="health-value">{{ fmtMB(health.memory?.heap_alloc_mb) }}</div>
              <div class="health-sub">RSS: {{ fmtMB(health.memory?.os_rss_mb) }}</div>
            </div>
            <div class="health-item">
              <div class="health-label">活跃会话</div>
              <div class="health-value">{{ activeConversations }}</div>
              <div class="health-sub">最近 1h</div>
            </div>
            <div class="health-item">
              <div class="health-label">SSE 连接</div>
              <div class="health-value">{{ health.counters?.sse_connections ?? 0 }}</div>
              <div class="health-sub">当前</div>
            </div>
            <div class="health-item" :class="{ panic: panicTotal > 0 }">
              <div class="health-label">Panic</div>
              <div class="health-value">{{ panicTotal }}</div>
              <div class="health-sub">{{ panicTotal > 0 ? '需要排查' : '无' }}</div>
            </div>
          </div>

          <div class="kpi-grid">
            <NCard size="small" class="kpi">
              <div class="kpi-label"><i class="kpi-dot"></i>今日调用</div>
              <div class="kpi-value">{{ fmtCount(today.call_count) }}</div>
              <div class="kpi-sub">失败 <span :class="{ warn: errorCount > 0 }">{{ errorCount }}</span> · 失败率 {{ fmtPercent(errorRate) }}</div>
            </NCard>
            <NCard size="small" class="kpi">
              <div class="kpi-label"><i class="kpi-dot accent-2"></i>今日 Token</div>
              <div class="kpi-value">{{ fmtTokens(today.total_tokens) }}</div>
              <div class="kpi-sub">缓存命中 {{ fmtPercent(today.cache_hit_rate) }} · 生成 {{ fmtTokens(today.completion) }}</div>
            </NCard>
            <NCard size="small" class="kpi">
              <div class="kpi-label"><i class="kpi-dot warn-dot"></i>今日花费</div>
              <div class="kpi-value">{{ fmtMoney(todaySpend) }}</div>
              <div class="kpi-sub">
                较昨日
                <span v-if="spendDelta !== null" :class="spendDelta <= 0 ? 'delta-down' : 'delta-up'">
                  {{ spendDelta <= 0 ? '↓' : '↑' }} {{ Math.abs(spendDelta).toFixed(1) }}%
                </span>
                <span v-else class="muted">—</span>
              </div>
            </NCard>
            <NCard size="small" class="kpi">
              <div class="kpi-label"><i class="kpi-dot neutral-dot"></i>平均耗时</div>
              <div class="kpi-value">{{ avgLatency ? fmtMs(avgLatency) : '—' }}</div>
              <div class="kpi-sub">{{ slowest ? `最慢：${slowest.name} ${fmtMs(slowest.avg)}` : '暂无新调用耗时' }}</div>
            </NCard>
          </div>

          <div class="main-grid">
            <NCard size="small">
              <template #header>
                <div class="card-head">
                  <div>
                    <div class="card-title">LLM 按场景</div>
                    <div class="card-sub">今日 · 按花费排序 · {{ scenarioRows.length }} 个场景</div>
                  </div>
                  <button class="link" @click="activeTab = 'cost'">查看成本明细 →</button>
                </div>
              </template>
              <div class="table-scroll">
                <table class="data-table scenario-table">
                  <thead>
                    <tr>
                      <th>场景</th><th class="num">调用</th><th class="num">Token</th>
                      <th class="num">花费</th><th class="num">平均耗时</th><th class="num">失败率</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr v-for="r in scenarioRows.slice(0, 9)" :key="r.key">
                      <td>
                        <span class="scenario-name">{{ r.name }}</span>
                        <span class="scenario-cat">{{ r.category }}</span>
                      </td>
                      <td class="num">{{ fmtCount(r.calls) }}</td>
                      <td class="num">{{ fmtTokens(r.tokens) }}</td>
                      <td class="num">{{ fmtMoney(r.cost) }}</td>
                      <td>
                        <div class="lat-cell">
                          <span>{{ r.avg ? fmtMs(r.avg) : '—' }}</span>
                          <span class="lat-bar"><i :style="{ width: Math.max(3, (r.avg / maxScenarioLatency) * 100) + '%' }"></i></span>
                        </div>
                      </td>
                      <td class="num" :class="r.errorRate >= 0.01 ? 'err-text' : r.errorRate > 0 ? 'warn-text' : 'muted'">{{ fmtPercent(r.errorRate) }}</td>
                    </tr>
                  </tbody>
                </table>
                <div v-if="!scenarioRows.length" class="empty-row">今日暂无 LLM 调用</div>
              </div>
              <div class="foot-note">统计口径：按场景 · 今日 00:00 起 · 共 {{ fmtCount(today.call_count) }} 次调用</div>
            </NCard>

            <NCard size="small">
              <template #header>
                <div class="card-head">
                  <div>
                    <div class="card-title">后台任务</div>
                    <div class="card-sub">定时任务{{ hooks?.next_delayed_task_at ? ` · 最近到期 ${hooks.next_delayed_task_at}` : '' }}</div>
                  </div>
                  <span class="chip" :class="{ warn: (hooks?.pending_delayed_tasks || 0) > 0 }">待处理 {{ hooks?.pending_delayed_tasks ?? 0 }}</span>
                </div>
              </template>
              <div class="task-queue">
                <span class="chip" v-for="q in queueStats" :key="q.task_type">{{ q.task_type }} ×{{ q.pending }}</span>
                <span class="chip ok">成本写入 {{ costQueue?.queued ?? 0 }} 排队</span>
              </div>
              <div class="task-grid">
                <div v-for="t in tasks" :key="t.name" class="task-item">
                  <span class="task-name"><i class="task-dot" :class="{ off: !t.time || t.time === 'disabled' }"></i>{{ t.name }}</span>
                  <span class="task-time">{{ !t.time || t.time === 'disabled' ? '未启用' : t.time }}</span>
                </div>
                <div class="task-item">
                  <span class="task-name"><i class="task-dot" :class="{ off: !localBackup }"></i>本地备份</span>
                  <span class="task-time">{{ localBackup ? '已接入' : '未启用' }}</span>
                </div>
                <div class="task-item">
                  <span class="task-name"><i class="task-dot" :class="{ off: !debugQueue }"></i>调试队列</span>
                  <span class="task-time">{{ debugQueue ? `${debugQueue.pending ?? 0} 排队` : '未启用' }}</span>
                </div>
              </div>
              <div class="queue-bars">
                <div class="queue-head">延迟任务队列</div>
                <div v-for="q in queueStats" :key="q.task_type" class="queue-row">
                  <span>{{ q.task_type }}</span>
                  <span class="mini-bar"><i :style="{ width: Math.min(100, (q.pending / Math.max(1, hooks?.pending_delayed_tasks || q.pending)) * 100) + '%' }"></i></span>
                  <b>{{ q.pending }}</b>
                </div>
                <div class="queue-foot">最近到期 {{ hooks?.next_delayed_task_at || '—' }} · 自动刷新 {{ refreshInterval ? refreshInterval / 1000 + 's' : '关闭' }}</div>
              </div>
            </NCard>
          </div>

          <div class="tri-grid">
            <NCard size="small">
              <template #header>
                <div class="card-head">
                  <div class="card-title">向量存储</div>
                  <span class="chip">{{ vectorStore ? fmtCount(vectorStore.total_entries) : '—' }} 条目</span>
                </div>
              </template>
              <div class="big-line">
                <span class="big-num">{{ vectorStore ? fmtCount(vectorStore.total_entries) : '—' }}</span>
                <span class="muted">条目 · ≈ {{ vectorStore ? fmtKB(vectorStore.estimated_bytes) : '—' }}</span>
              </div>
              <div class="mini-bars">
                <div v-for="(count, type) in (vectorStore?.by_type || {})" :key="type" class="mini-bar-row">
                  <span>{{ type }}</span>
                  <span class="mini-bar"><i :style="{ width: Math.min(100, (count / Math.max(1, vectorStore.total_entries)) * 100) + '%' }"></i></span>
                  <b>{{ fmtCount(count) }}</b>
                </div>
              </div>
              <div class="foot-note vector-foot">内存索引 · 启动时从 embedding 表重建</div>
            </NCard>

            <NCard size="small">
              <template #header>
                <div class="card-head"><div class="card-title">调试与写入</div><span class="card-sub">实时</span></div>
              </template>
              <div class="ops-list">
                <div class="ops-row"><span>Debug JSON 队列</span><span><b>{{ debugQueue?.pending ?? 0 }}</b> 排队 · 已刷 {{ fmtTokens(debugQueue?.processed) }} · <span :class="{ warn: (debugQueue?.dropped_full || 0) + (debugQueue?.dropped_oversize || 0) > 0 }">丢弃 {{ (debugQueue?.dropped_full || 0) + (debugQueue?.dropped_oversize || 0) }}</span></span></div>
                <div class="ops-row"><span>成本写入队列</span><span><b>{{ costQueue?.queued ?? 0 }}</b> 排队 · 丢弃 <b>{{ costQueue?.dropped ?? 0 }}</b> · 失败 <b>{{ costQueue?.failed ?? 0 }}</b></span></div>
                <div class="ops-row"><span>本地备份</span><span>{{ localBackup ? `${localBackup.runs ?? 0} 次 · 最近 ${localBackup.last_run || '—'}${localBackup.last_err ? ' · ' + localBackup.last_err : ''}` : '未启用' }}</span></div>
                <div class="ops-row"><span>Panic</span><span :class="panicTotal > 0 ? 'err-text' : 'ok-text'"><b>{{ panicTotal }}</b> 次</span></div>
                <div class="ops-row"><span>调试 JSON 失败批次</span><span><b>{{ debugQueue?.process_errors ?? 0 }}</b></span></div>
              </div>
            </NCard>

            <NCard size="small">
              <template #header>
                <div class="card-head"><div class="card-title">工具调用 Top 5</div><span class="card-sub">今日</span></div>
              </template>
              <div class="tool-list">
                <div v-for="t in toolRows" :key="t.tool" class="tool-row">
                  <span class="tool-name">{{ t.tool }}</span>
                  <span class="tool-bar"><i :style="{ width: Math.max(4, (t.calls / maxToolCalls) * 100) + '%' }"></i></span>
                  <span class="tool-num">{{ t.calls }}</span>
                  <span class="tool-rate">{{ fmtPercent(t.rate) }}</span>
                </div>
                <div v-if="!toolRows.length" class="empty-row">今日暂无工具调用</div>
              </div>
            </NCard>
          </div>

          <NCard size="small" class="latency-card">
            <template #header>
              <div class="card-head">
                <div>
                  <div class="card-title">延迟趋势</div>
                  <div class="card-sub">最近 100 次 · 请求端到端 / Embedding</div>
                </div>
                <button class="link" @click="activeTab = 'cost'">LLM 延迟见成本中心 →</button>
              </div>
            </template>
            <div class="spark-wrap">
              <div class="spark-box">
                <div class="spark-title"><span>主聊天端到端</span><b>{{ latSummary(health.latency?.request) }}</b></div>
                <div class="chart-box"><canvas id="request-lat-chart" /></div>
              </div>
              <div class="spark-box">
                <div class="spark-title"><span>Embedding</span><b>{{ latSummary(health.latency?.embedding) }}</b></div>
                <div class="chart-box"><canvas id="embedding-chart" /></div>
              </div>
            </div>
            <div class="foot-note">此处只保留请求端到端与 Embedding；LLM 按场景的延迟见成本中心。</div>
          </NCard>
        </template>
      </template>

      <CostCenterTab v-else-if="activeTab === 'cost'" />
      <div v-else-if="activeTab === 'llm-io'" class="tab-pane"><LLMIOAuditTab /></div>
      <div v-else-if="activeTab === 'subagent'" class="tab-pane"><SubAgentTab /></div>
    </div>
  </div>
</template>

<style scoped>
.admin-page { display: flex; flex-direction: column; height: 100%; background: transparent; min-width: 0; }
.admin-tabs { padding: 0 var(--space-lg); background: var(--color-surface); flex-shrink: 0; }
.admin-body { flex: 1; overflow-y: auto; padding: var(--space-lg); display: flex; flex-direction: column; gap: var(--space-lg); }
.admin-body > * { flex-shrink: 0; }
.tab-pane { padding-top: var(--space-sm); }
.error-banner { color: var(--color-danger); padding: var(--space-md); }

.health-bar { display: grid; grid-template-columns: 1.2fr repeat(6, 1fr); border: 1px solid var(--color-border); border-radius: 14px; background: var(--color-surface-strong); overflow: hidden; }
.health-status, .health-item { padding: 14px 16px; border-right: 1px solid var(--color-border); }
.health-status { display: flex; align-items: center; gap: 10px; }
.health-status:last-child, .health-item:last-child { border-right: none; }
.status-dot { width: 8px; height: 8px; border-radius: 50%; background: var(--color-primary); box-shadow: 0 0 0 4px var(--color-primary-soft); }
.health-label { font-size: 11px; color: var(--color-text-muted); }
.health-value { font-size: 17px; font-weight: 650; margin-top: 1px; font-variant-numeric: tabular-nums; }
.health-value.small { font-size: 14px; }
.health-sub { font-size: 10px; color: var(--color-text-muted); margin-top: 1px; }
.health-item.panic .health-value { color: var(--color-danger); }

.kpi-grid { display: grid; grid-template-columns: repeat(4, 1fr); gap: var(--space-lg); }
.kpi-label { font-size: 11px; color: var(--color-text-muted); display: flex; align-items: center; gap: 6px; }
.kpi-dot { width: 5px; height: 5px; border-radius: 50%; background: var(--color-primary); }
.kpi-dot.accent-2 { background: var(--color-accent-secondary); }
.kpi-dot.warn-dot { background: var(--color-warning); }
.kpi-dot.neutral-dot { background: var(--color-chart-other); }
.kpi-value { font-size: 26px; font-weight: 650; margin-top: 6px; font-variant-numeric: tabular-nums; }
.kpi-sub { font-size: 11px; color: var(--color-text-muted); margin-top: 3px; }
.delta-down { color: var(--color-primary); }
.delta-up, .err-text { color: var(--color-danger); }
.warn-text, .warn { color: var(--color-warning); }

.main-grid { display: grid; grid-template-columns: 1.55fr 1fr; gap: var(--space-lg); }
.card-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
.card-title { font-size: 14px; font-weight: 650; }
.card-sub { font-size: 11px; color: var(--color-text-muted); margin-top: 2px; }
.link { border: 0; background: none; color: var(--color-primary); font-size: 12px; cursor: pointer; padding: 0; }
.chip { display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px; background: var(--color-bg); color: var(--color-text-muted); font-size: 11px; }
.chip.warn { background: color-mix(in srgb, var(--color-warning) 14%, transparent); color: var(--color-warning); }
.chip.ok { background: var(--color-primary-soft); color: var(--color-primary); }

.table-scroll { overflow-x: auto; }
.data-table { width: 100%; border-collapse: collapse; font-size: 12px; }
.data-table th { text-align: left; color: var(--color-text-muted); font-weight: 500; padding: 8px 6px; border-bottom: 1px solid var(--color-border); white-space: nowrap; }
.data-table td { padding: 8px 6px; border-bottom: 1px solid var(--color-border); }
.data-table tr:hover td { background: color-mix(in srgb, var(--color-primary) 4%, transparent); }
.num { text-align: right; font-variant-numeric: tabular-nums; }
.scenario-name { font-weight: 600; }
.scenario-cat { margin-left: 6px; padding: 1px 6px; border-radius: 4px; background: var(--color-bg); color: var(--color-text-muted); font-size: 10px; }
.lat-cell { display: flex; align-items: center; gap: 8px; justify-content: flex-end; }
.lat-bar { width: 64px; height: 4px; border-radius: 2px; background: var(--color-border); overflow: hidden; }
.lat-bar i { display: block; height: 100%; background: var(--color-primary); }
.foot-note { font-size: 10px; color: var(--color-text-muted); margin-top: 8px; }
.empty-row { padding: 24px 0; text-align: center; font-size: 12px; color: var(--color-text-muted); }

.task-queue { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 10px; }
.task-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 8px 16px; }
.task-item { display: flex; justify-content: space-between; align-items: center; font-size: 12px; }
.task-name { display: flex; align-items: center; gap: 6px; }
.task-dot { width: 5px; height: 5px; border-radius: 50%; background: var(--color-primary); }
.task-dot.off { background: var(--color-text-muted); opacity: 0.5; }
.task-time { color: var(--color-text-muted); font-variant-numeric: tabular-nums; }
.queue-bars { margin-top: 12px; padding-top: 10px; border-top: 1px solid var(--color-border); }
.queue-head { font-size: 11px; color: var(--color-text-muted); margin-bottom: 6px; }
.queue-row { display: grid; grid-template-columns: 1fr 1.2fr 24px; gap: 8px; align-items: center; font-size: 11px; margin-bottom: 4px; }
.queue-row b { text-align: right; }
.queue-foot { font-size: 10px; color: var(--color-text-muted); margin-top: 6px; }
.mini-bar { display: block; height: 4px; border-radius: 2px; background: var(--color-border); overflow: hidden; }
.mini-bar i { display: block; height: 100%; background: var(--color-primary); }

.tri-grid { display: grid; grid-template-columns: 1fr 1fr 1fr; gap: var(--space-lg); }
.big-line { display: flex; align-items: baseline; gap: 8px; margin-bottom: 10px; }
.big-num { font-size: 22px; font-weight: 650; }
.muted { color: var(--color-text-muted); font-size: 12px; }
.mini-bars { display: flex; flex-direction: column; gap: 6px; }
.mini-bar-row { display: grid; grid-template-columns: 70px 1fr 56px; gap: 8px; align-items: center; font-size: 11px; }
.mini-bar-row b { text-align: right; font-variant-numeric: tabular-nums; }
.vector-foot { margin-top: 10px; }
.ops-list { display: flex; flex-direction: column; gap: 8px; font-size: 12px; }
.ops-row { display: flex; justify-content: space-between; gap: 12px; }
.ok-text { color: var(--color-primary); }
.tool-list { display: flex; flex-direction: column; gap: 8px; }
.tool-row { display: grid; grid-template-columns: 108px 1fr 40px 48px; gap: 8px; align-items: center; font-size: 11px; }
.tool-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.tool-bar { height: 4px; border-radius: 2px; background: var(--color-border); overflow: hidden; }
.tool-bar i { display: block; height: 100%; background: var(--color-primary); }
.tool-num, .tool-rate { text-align: right; font-variant-numeric: tabular-nums; }
.tool-rate { color: var(--color-text-muted); }

.latency-card { margin-bottom: var(--space-lg); }
.spark-wrap { display: grid; grid-template-columns: 1fr 1fr; gap: var(--space-lg); }
.spark-title { display: flex; justify-content: space-between; font-size: 12px; margin-bottom: 8px; }
.spark-title b { font-weight: 500; color: var(--color-text-muted); }
.chart-box { height: 160px; }

@media (max-width: 1100px) {
  .health-bar { grid-template-columns: 1fr 1fr 1fr; }
  .health-item, .health-status { border-right: none; border-bottom: 1px solid var(--color-border); }
  .kpi-grid, .tri-grid { grid-template-columns: 1fr 1fr; }
  .main-grid { grid-template-columns: 1fr; }
}
@media (max-width: 760px) {
  .health-bar { grid-template-columns: 1fr 1fr; }
  .kpi-grid, .tri-grid, .spark-wrap { grid-template-columns: 1fr; }
}
</style>
