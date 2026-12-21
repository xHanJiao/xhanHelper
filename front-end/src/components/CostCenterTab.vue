<script setup>
import { ref, computed, onMounted, onUnmounted } from 'vue'
import {
  NCard, NSelect, NButton, NCheckbox, NModal, NInput, NInputNumber,
  NEmpty, NAlert, NTag, useMessage
} from 'naive-ui'
import { Chart, registerables } from 'chart.js'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import {
  categoryLabel, scenarioLabel, chartPalette,
  fmtTokens, fmtCount, fmtMoney, fmtMs, fmtPercent
} from '@/utils/costLabels'

Chart.register(...registerables)

const message = useMessage()

const ranges = [
  { label: '1 天', value: 1 },
  { label: '3 天', value: 3 },
  { label: '7 天', value: 7 },
  { label: '15 天', value: 15 },
  { label: '30 天', value: 30 }
]
const rangeDays = ref(7)
const category = ref(null)
const models = ref([])
const users = ref([])
const categoryOptions = ref([])
const modelOptions = ref([])
const userOptions = ref([])

const summary = ref(null)
const expense = ref(null)
const spend7 = ref(null)
const statsByDate = ref({ groups: [], total: {} })
const statsBySub = ref({ groups: [], total: {} })
const details = ref([])
const detailsTotal = ref(0)
const detailPage = ref(1)
const detailSize = 20

const prices = ref([])
const priceOptions = ref([])
const priceEditingId = ref(null)
const priceSaving = ref(false)
const priceError = ref('')
const showPricing = ref(false)
const showPriceModal = ref(false)
const priceForm = ref(emptyPrice())

const loading = ref(false)
const breakdownView = ref('category')
const stack = ref({ hit: true, miss: true, completion: true })
const selectedDate = ref(null)
const hourly = ref(null)

let charts = []
let resizeTimer = null

function emptyPrice() {
  return {
    model: '', effective_date: '', price_hit: 0, price_miss: 0, price_output: 0,
    price_hit_off: 0, price_miss_off: 0, price_output_off: 0,
    weekend_all_off: false, peak_segments: ''
  }
}

function localDay(d) {
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${day}`
}

function dateRange() {
  const end = new Date()
  const start = new Date()
  start.setDate(start.getDate() - (rangeDays.value - 1))
  return { start: localDay(start), end: localDay(end) }
}

function filterParams() {
  const p = []
  if (category.value) p.push(`category=${category.value}`)
  if (models.value.length) p.push(...models.value.map(m => `model=${m}`))
  if (users.value.length) p.push(...users.value.map(id => `user_id=${id}`))
  return p
}

async function fetchOptions() {
  try {
    const list = await api.get('/api/admin/cost/categories') || []
    categoryOptions.value = list.map(c => ({ label: categoryLabel(c), value: c }))
  } catch (e) { console.error('[cost] categories:', e) }
  try {
    const list = await api.get('/api/admin/cost/models') || []
    modelOptions.value = list.map(m => ({ label: m, value: m }))
    priceOptions.value = modelOptions.value
  } catch (e) { console.error('[cost] models:', e) }
  try {
    const list = await api.get('/api/admin/cost/users') || []
    userOptions.value = list.map(u => ({ label: u.user_id.slice(0, 8) + '…', value: u.user_id }))
  } catch (e) { console.error('[cost] users:', e) }
}

async function fetchSummary() {
  const qs = filterParams().length ? '?' + filterParams().join('&') : ''
  summary.value = await api.get('/api/admin/cost/summary' + qs)
}

async function fetchExpense() {
  const { start, end } = dateRange()
  const qs = [`start=${start}`, `end=${end}`, ...filterParams()].join('&')
  expense.value = await api.get('/api/admin/cost/expense?' + qs) || { days: [], categories: [], sub_categories: [], models: [], unpriced_models: [] }
}

async function fetchSpend7() {
  const end = new Date()
  const start = new Date()
  start.setDate(start.getDate() - 6)
  const qs = [`start=${localDay(start)}`, `end=${localDay(end)}`, ...filterParams()].join('&')
  return await api.get('/api/admin/cost/expense?' + qs) || { days: [] }
}

async function fetchStats(groupBy) {
  const { start, end } = selectedDate.value
    ? { start: selectedDate.value, end: selectedDate.value }
    : dateRange()
  const qs = [`start=${start}`, `end=${end}`, `group_by=${groupBy}`, ...filterParams()].join('&')
  return await api.get('/api/admin/cost/stats?' + qs) || { total: {}, groups: [] }
}

async function fetchDetails(page = 1) {
  detailPage.value = page
  const { start, end } = selectedDate.value
    ? { start: selectedDate.value, end: selectedDate.value }
    : dateRange()
  const qs = [
    `start=${start}`, `end=${end}`, `page=${page}`, `page_size=${detailSize}`,
    ...filterParams()
  ].join('&')
  const res = await api.get('/api/admin/cost/details?' + qs)
  details.value = res.rows || []
  detailsTotal.value = res.total || 0
}

async function fetchHourly(date) {
  const qs = [`date=${date}`, ...filterParams()].join('&')
  hourly.value = await api.get('/api/admin/cost/hourly?' + qs) || { hours: [], totals: {} }
}

async function refresh() {
  loading.value = true
  try {
    const jobs = [
      fetchSummary(), fetchExpense(), fetchDetails(1)
    ]
    if (selectedDate.value) jobs.push(fetchHourly(selectedDate.value))
    await Promise.all(jobs)
    // 默认 7 天范围直接复用同一份 expense 响应，避免重复请求
    spend7.value = rangeDays.value === 7 && !selectedDate.value ? expense.value : await fetchSpend7()
    statsByDate.value = await fetchStats('date')
    statsBySub.value = await fetchStats('sub_category')
    renderCharts()
  } catch (e) {
    console.error('[cost] refresh:', e)
    message.error(errorMessage(e, '成本数据加载失败'))
  } finally {
    loading.value = false
  }
}

function destroyCharts() {
  charts.forEach(c => c.destroy?.())
  charts = []
}

function palette() {
  return chartPalette()
}

function baseOptions(extra = {}) {
  const p = palette()
  return {
    responsive: true,
    maintainAspectRatio: false,
    interaction: { mode: 'index' },
    plugins: {
      legend: { position: 'top', labels: { boxWidth: 10, font: { size: 11 }, color: p.text } }
    },
    scales: {
      x: { stacked: true, ticks: { color: p.text } },
      y: { stacked: true, beginAtZero: true, ticks: { color: p.text } }
    },
    ...extra
  }
}

function mountChart(id, config) {
  const canvas = document.getElementById(id)
  if (!canvas) return null
  Chart.getChart(id)?.destroy()
  const ch = new Chart(canvas, config)
  charts.push(ch)
  return ch
}

function stackDatasets(rows, keySet) {
  const p = palette()
  const ds = []
  if (stack.value.hit) ds.push({ label: '命中', data: rows.map(r => r[keySet.hit]), backgroundColor: p.hit })
  if (stack.value.miss) ds.push({ label: '未命中', data: rows.map(r => r[keySet.miss]), backgroundColor: p.miss })
  if (stack.value.completion) ds.push({ label: '生成', data: rows.map(r => r[keySet.completion]), backgroundColor: p.output })
  return ds
}

function renderCharts() {
  destroyCharts()
  renderBreakdown()
  if (selectedDate.value && hourly.value) {
    const rows = hourly.value.hours || []
    mountChart('cost-token-chart', {
      type: 'bar',
      data: { labels: rows.map(r => r.hour + ':00'), datasets: stackDatasets(rows, { hit: 'hit', miss: 'miss', completion: 'output' }) },
      options: baseOptions()
    })
    mountChart('cost-expense-chart', {
      type: 'bar',
      data: { labels: rows.map(r => r.hour + ':00'), datasets: stackDatasets(rows, { hit: 'cost_hit', miss: 'cost_miss', completion: 'cost_output' }) },
      options: baseOptions({ scales: { x: { stacked: true, ticks: { color: palette().text } }, y: { stacked: true, beginAtZero: true, ticks: { color: palette().text, callback: v => '¥' + v } } } })
    })
    return
  }

  const daily = statsByDate.value.groups || []
  mountChart('cost-token-chart', {
    type: 'bar',
    data: { labels: daily.map(g => (g.key || '').slice(5)), datasets: stackDatasets(daily, { hit: 'prompt_cache_hit', miss: 'prompt_cache_miss', completion: 'completion' }) },
    options: baseOptions({
      onClick: (_e, el) => {
        if (!el?.length) return
        const date = daily[el[0].index]?.key
        if (date) selectDate(date)
      }
    })
  })

  const days = expense.value?.days || []
  mountChart('cost-expense-chart', {
    type: 'bar',
    data: { labels: days.map(d => (d.date || '').slice(5)), datasets: stackDatasets(days, { hit: 'cost_hit', miss: 'cost_miss', completion: 'cost_output' }) },
    options: baseOptions({
      scales: { x: { stacked: true, ticks: { color: palette().text } }, y: { stacked: true, beginAtZero: true, ticks: { color: palette().text, callback: v => '¥' + v } } },
      onClick: (_e, el) => {
        if (!el?.length) return
        const date = days[el[0].index]?.date
        if (date) selectDate(date)
      }
    })
  })
}

const breakdownRows = computed(() => {
  const e = expense.value
  if (!e) return []
  if (breakdownView.value === 'subcategory') return e.sub_categories || []
  if (breakdownView.value === 'model') return e.models || []
  return e.categories || []
})

function renderBreakdown() {
  const rows = breakdownRows.value
  if (!rows.length) {
    Chart.getChart('cost-breakdown-chart')?.destroy()
    return
  }
  const p = palette()
  const colors = [p.hit, p.miss, p.output, p.other, p.muted]
  mountChart('cost-breakdown-chart', {
    type: 'doughnut',
    data: {
      labels: rows.map(r => breakdownLabel(r.key)),
      datasets: [{ data: rows.map(r => r.cost), backgroundColor: rows.map((_, i) => colors[i % colors.length]), borderWidth: 0 }]
    },
    options: {
      responsive: true,
      maintainAspectRatio: false,
      cutout: '64%',
      plugins: { legend: { display: false } }
    }
  })
}

function breakdownLabel(key) {
  if (breakdownView.value === 'subcategory') return scenarioLabel(key)
  if (breakdownView.value === 'category') return categoryLabel(key)
  return key || '未定价'
}

function breakdownTotal() {
  return breakdownRows.value.reduce((s, r) => s + (r.cost || 0), 0)
}

function switchBreakdown(v) {
  breakdownView.value = v
  renderBreakdown()
}

function selectDate(date) {
  selectedDate.value = selectedDate.value === date ? null : date
  refresh()
}

function clearDate() {
  selectedDate.value = null
  hourly.value = null
  refresh()
}

function toggleStack(key) {
  const next = { ...stack.value, [key]: !stack.value[key] }
  if (!next.hit && !next.miss && !next.completion) {
    message.warning('至少保留一个展示维度')
    return
  }
  stack.value = next
  renderCharts()
}

function spendWindow(n) {
  const start = new Date()
  start.setDate(start.getDate() - (n - 1))
  const s = localDay(start)
  return (spend7.value?.days || [])
    .filter(d => d.date >= s)
    .reduce((sum, d) => sum + (d.cost || 0), 0)
}

const todaySpend = computed(() => {
  const today = localDay(new Date())
  return (spend7.value?.days || []).find(d => d.date === today)?.cost || 0
})

const yesterdaySpend = computed(() => {
  const d = new Date()
  d.setDate(d.getDate() - 1)
  const key = localDay(d)
  return (spend7.value?.days || []).find(x => x.date === key)?.cost || 0
})

const spendDelta = computed(() => {
  if (!yesterdaySpend.value) return null
  return ((todaySpend.value - yesterdaySpend.value) / yesterdaySpend.value) * 100
})

const slowScenarios = computed(() => {
  return [...(statsBySub.value.groups || [])]
    .filter(g => g.avg_latency_ms > 0)
    .sort((a, b) => b.avg_latency_ms - a.avg_latency_ms)
    .slice(0, 3)
})

const cacheHit = computed(() => {
  const t = summary.value?.this_month
  if (!t) return 0
  const denom = (t.prompt_cache_hit || 0) + (t.prompt_cache_miss || 0)
  return denom ? t.prompt_cache_hit / denom : 0
})

function detailPageCount() {
  return Math.max(1, Math.ceil(detailsTotal.value / detailSize))
}

function fmtTime(ts) {
  if (!ts) return '-'
  const d = new Date(ts)
  const p = n => String(n).padStart(2, '0')
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

function fmtPeakSegments(s) {
  if (!s) return '全天谷'
  try {
    const segs = JSON.parse(s)
    return segs.length ? segs.map(x => `${x[0]}-${x[1]}`).join(', ') : '全天谷'
  } catch { return s }
}

async function fetchPrices() {
  try {
    prices.value = await api.get('/api/admin/cost/prices') || []
    priceError.value = ''
  } catch (e) {
    console.error('[cost] prices:', e)
    priceError.value = errorMessage(e, '定价加载失败')
  }
}

function openCreatePrice() {
  priceEditingId.value = null
  priceForm.value = emptyPrice()
  showPriceModal.value = true
}

function editPrice(p) {
  priceEditingId.value = p.id
  priceForm.value = {
    model: p.model,
    effective_date: p.effective_date,
    price_hit: p.price_hit,
    price_miss: p.price_miss,
    price_output: p.price_output,
    price_hit_off: p.price_hit_off,
    price_miss_off: p.price_miss_off,
    price_output_off: p.price_output_off,
    weekend_all_off: !!p.weekend_all_off,
    peak_segments: fmtPeakSegments(p.peak_segments) === '全天谷' ? '' : fmtPeakSegments(p.peak_segments)
  }
  showPriceModal.value = true
}

async function savePrice() {
  const f = priceForm.value
  if (!f.model || !f.effective_date) {
    message.warning('请填写模型名和生效日期')
    return
  }
  priceSaving.value = true
  try {
    await api.post('/api/admin/cost/prices', f)
    message.success(priceEditingId.value ? '已更新' : '已保存')
    showPriceModal.value = false
    await Promise.all([fetchPrices(), fetchExpense()])
    spend7.value = await fetchSpend7()
    renderCharts()
  } catch (e) {
    message.error(errorMessage(e, '保存失败'))
  } finally {
    priceSaving.value = false
  }
}

async function deletePrice(id) {
  try {
    await api.delete(`/api/admin/cost/prices/${id}`)
    message.success('已删除')
    await Promise.all([fetchPrices(), fetchExpense()])
    spend7.value = await fetchSpend7()
    renderCharts()
  } catch (e) {
    message.error(errorMessage(e, '删除失败'))
  }
}

function onResize() {
  clearTimeout(resizeTimer)
  resizeTimer = setTimeout(() => {
    charts.forEach(c => c.resize?.())
  }, 150)
}

onMounted(async () => {
  await Promise.all([fetchOptions(), fetchPrices()])
  await refresh()
  window.addEventListener('resize', onResize)
})

onUnmounted(() => {
  clearTimeout(resizeTimer)
  window.removeEventListener('resize', onResize)
  destroyCharts()
})
</script>

<template>
  <div class="cost-page">
    <div class="cost-toolbar">
      <span class="filter-label">范围</span>
      <NSelect v-model:value="rangeDays" :options="ranges" size="small" style="width: 104px;" @update:value="refresh" />
      <span class="filter-label">用户</span>
      <NSelect v-model:value="users" :options="userOptions" size="small" multiple clearable style="width: 180px;" placeholder="全部用户" @update:value="refresh" />
      <span class="filter-label">分类（含历史）</span>
      <NSelect v-model:value="category" :options="categoryOptions" size="small" clearable style="width: 140px;" placeholder="全部分类" @update:value="refresh" />
      <span class="filter-label">模型</span>
      <NSelect v-model:value="models" :options="modelOptions" size="small" multiple clearable style="width: 200px;" placeholder="全部模型" @update:value="refresh" />
      <div class="cost-toolbar-right">
        <span class="stack-label">堆叠:</span>
        <NCheckbox :checked="stack.hit" @update:checked="toggleStack('hit')">命中</NCheckbox>
        <NCheckbox :checked="stack.miss" @update:checked="toggleStack('miss')">未命中</NCheckbox>
        <NCheckbox :checked="stack.completion" @update:checked="toggleStack('completion')">生成</NCheckbox>
        <NButton size="small" :loading="loading" @click="refresh">刷新</NButton>
      </div>
    </div>

    <div class="cost-kpis">
      <NCard size="small" class="cost-kpi">
        <div class="kpi-label">今日 Token</div>
        <div class="kpi-value">{{ fmtTokens(summary?.today?.total_tokens) }}</div>
        <div class="kpi-sub">{{ fmtCount(summary?.today?.call_count) }} 次调用 · 命中 {{ fmtPercent(summary?.today?.cache_hit_rate) }}</div>
      </NCard>
      <NCard size="small" class="cost-kpi">
        <div class="kpi-label">今日花费</div>
        <div class="kpi-value">{{ fmtMoney(todaySpend) }}</div>
        <div class="kpi-sub">
          较昨日
          <span v-if="spendDelta !== null" :class="spendDelta <= 0 ? 'delta-down' : 'delta-up'">
            {{ spendDelta <= 0 ? '↓' : '↑' }} {{ Math.abs(spendDelta).toFixed(1) }}%
          </span>
          <span v-else class="muted">—</span>
        </div>
      </NCard>
      <NCard size="small" class="cost-kpi">
        <div class="kpi-label">本月 Token</div>
        <div class="kpi-value">{{ fmtTokens(summary?.this_month?.total_tokens) }}</div>
        <div class="kpi-sub">{{ fmtCount(summary?.this_month?.call_count) }} 次调用</div>
      </NCard>
      <NCard size="small" class="cost-kpi">
        <div class="kpi-label">近 7 日花费</div>
        <div class="kpi-value">{{ fmtMoney(spendWindow(7)) }}</div>
        <div class="kpi-sub">今日 {{ fmtMoney(todaySpend) }}</div>
      </NCard>
      <NCard size="small" class="cost-kpi">
        <div class="kpi-label">缓存命中</div>
        <div class="kpi-value">{{ fmtPercent(cacheHit) }}</div>
        <div class="kpi-sub">命中 {{ fmtTokens(summary?.this_month?.prompt_cache_hit) }} · 未命中 {{ fmtTokens(summary?.this_month?.prompt_cache_miss) }}</div>
      </NCard>
    </div>

    <div v-if="selectedDate" class="date-back">
      <NButton size="small" @click="clearDate">← 返回按日</NButton>
      <span>{{ selectedDate }} 分时详情（24 小时，北京时间）</span>
    </div>

    <div class="cost-charts">
      <div class="chart-grid">
        <NCard size="small" :title="selectedDate ? '分时 Token 消耗' : '每日 Token 消耗'">
          <div class="chart-box"><canvas id="cost-token-chart" /></div>
        </NCard>
        <NCard size="small" :title="selectedDate ? '分时花销' : '每日花销'">
          <div class="chart-head">
            <span class="chart-total">{{ fmtMoney(selectedDate ? hourly?.totals?.cost : expense?.total) }}</span>
            <span class="muted">峰 {{ fmtMoney(selectedDate ? hourly?.totals?.cost_peak : expense?.total_peak) }} / 谷 {{ fmtMoney(selectedDate ? hourly?.totals?.cost_off : expense?.total_off) }}</span>
          </div>
          <NAlert v-if="(selectedDate ? hourly?.unpriced_models : expense?.unpriced_models)?.length" type="warning" style="margin-bottom: 10px;">
            以下模型无有效价格，按 0 计：{{ (selectedDate ? hourly.unpriced_models : expense.unpriced_models).join(', ') }}
          </NAlert>
          <div class="chart-box"><canvas id="cost-expense-chart" /></div>
        </NCard>
      </div>

      <div class="breakdown-grid">
        <NCard size="small" title="成本构成">
          <div class="segmented">
            <button :class="{ on: breakdownView === 'category' }" @click="switchBreakdown('category')">分类</button>
            <button :class="{ on: breakdownView === 'subcategory' }" @click="switchBreakdown('subcategory')">子类</button>
            <button :class="{ on: breakdownView === 'model' }" @click="switchBreakdown('model')">模型</button>
          </div>
          <div class="breakdown-body">
            <div class="donut-box">
              <canvas id="cost-breakdown-chart" />
              <div class="donut-hole">
                <b>{{ fmtMoney(breakdownTotal()) }}</b>
                <span>总花费</span>
              </div>
            </div>
            <div class="legend">
              <div v-for="(r, i) in breakdownRows" :key="r.key" class="legend-row">
                <i :style="{ background: [chartPalette().hit, chartPalette().miss, chartPalette().output, chartPalette().other][i % 4] }"></i>
                <span class="legend-name">{{ breakdownLabel(r.key) }}</span>
                <span class="legend-cost">{{ fmtMoney(r.cost) }}</span>
                <span class="legend-pct">{{ breakdownTotal() ? ((r.cost / breakdownTotal()) * 100).toFixed(1) : '0.0' }}%</span>
              </div>
              <NEmpty v-if="!breakdownRows.length" size="small" description="当前范围无已定价消费" />
            </div>
          </div>
        </NCard>

        <NCard size="small" title="缓存与效率">
          <div class="eff-row">
            <span>缓存命中率</span>
            <b>{{ fmtPercent(cacheHit) }}</b>
          </div>
          <div class="hit-bar">
            <i :style="{ width: (cacheHit * 100) + '%', background: chartPalette().hit }"></i>
          </div>
          <div class="eff-row muted">
            <span>命中 {{ fmtTokens(summary?.this_month?.prompt_cache_hit) }}</span>
            <span>未命中 {{ fmtTokens(summary?.this_month?.prompt_cache_miss) }}</span>
          </div>
          <div class="eff-title">最慢场景 Top 3</div>
          <div v-for="g in slowScenarios" :key="g.key" class="eff-row">
            <span>{{ scenarioLabel(g.key) }}</span>
            <b>{{ fmtMs(g.avg_latency_ms) }}</b>
          </div>
          <NEmpty v-if="!slowScenarios.length" size="small" description="暂无耗时数据（仅统计新调用）" />
          <div v-if="expense?.unpriced_models?.length" class="unpriced">
            未定价模型：{{ expense.unpriced_models.join(', ') }}
          </div>
        </NCard>
      </div>

      <NCard size="small" title="调用明细">
        <div class="detail-head">
          <span class="muted">共 {{ detailsTotal }} 条 · 每页 {{ detailSize }} 条</span>
          <div class="detail-pager">
            <NButton size="tiny" :disabled="detailPage <= 1" @click="fetchDetails(detailPage - 1)">上一页</NButton>
            <span>{{ detailPage }} / {{ detailPageCount() }}</span>
            <NButton size="tiny" :disabled="detailPage >= detailPageCount()" @click="fetchDetails(detailPage + 1)">下一页</NButton>
          </div>
        </div>
        <div class="table-scroll">
          <table class="data-table">
            <thead>
              <tr>
                <th>时间</th><th>场景</th><th>模型</th>
                <th class="num">命中</th><th class="num">未命中</th><th class="num">生成</th>
                <th class="num">耗时</th><th>状态</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in details" :key="r.id">
                <td class="muted">{{ fmtTime(r.created_at) }}</td>
                <td>{{ scenarioLabel(r.sub_category) }}</td>
                <td class="muted">{{ r.model || '-' }}</td>
                <td class="num">{{ fmtTokens(r.prompt_cache_hit) }}</td>
                <td class="num">{{ fmtTokens(r.prompt_cache_miss) }}</td>
                <td class="num">{{ fmtTokens(r.completion) }}</td>
                <td class="num">{{ r.latency_ms ? fmtMs(r.latency_ms) : '—' }}</td>
                <td><span class="status" :class="r.status || 'ok'">{{ r.status === 'error' ? '失败' : r.status === 'cancel' ? '取消' : '成功' }}</span></td>
              </tr>
            </tbody>
          </table>
          <NEmpty v-if="!details.length" description="暂无调用明细" style="padding: 28px 0;" />
        </div>
      </NCard>

      <NCard size="small">
        <template #header>
          <div class="price-head">
            <span>模型定价</span>
            <div class="price-actions">
              <span class="muted">元 / 1M tokens · 北京时间</span>
              <NButton size="tiny" quaternary @click="showPricing = !showPricing">{{ showPricing ? '收起' : '展开' }}</NButton>
              <NButton size="tiny" @click="openCreatePrice">新增 / 编辑</NButton>
            </div>
          </div>
        </template>
        <div v-if="showPricing" class="price-list">
          <NAlert v-if="priceError" type="error" style="margin-bottom: 8px;">{{ priceError }}</NAlert>
          <div v-for="p in prices" :key="p.id" class="price-row">
            <span class="price-model">{{ p.model }}</span>
            <NTag size="tiny">{{ p.effective_date }}</NTag>
            <span class="muted">峰 {{ p.price_hit }}/{{ p.price_miss }}/{{ p.price_output }}</span>
            <span class="muted">谷 {{ p.price_hit_off }}/{{ p.price_miss_off }}/{{ p.price_output_off }}</span>
            <span class="muted">{{ fmtPeakSegments(p.peak_segments) }}</span>
            <NTag v-if="p.weekend_all_off" size="tiny" type="success">周末全天谷</NTag>
            <div class="price-row-actions">
              <NButton size="tiny" quaternary @click="editPrice(p)">编辑</NButton>
              <NButton size="tiny" quaternary type="error" @click="deletePrice(p.id)">删除</NButton>
            </div>
          </div>
          <NEmpty v-if="!prices.length && !priceError" size="small" description="暂无定价记录" />
        </div>
        <div v-else class="muted" :class="{ 'err-text': priceError }">{{ priceError || `${prices.length} 条定价记录 · 展开后管理` }}</div>
      </NCard>
    </div>

    <NModal v-model:show="showPriceModal" preset="card" :title="priceEditingId ? '编辑定价' : '新增定价'" style="width: 620px;">
      <div class="price-form">
        <div class="field"><label>模型名</label><NSelect v-model:value="priceForm.model" :options="priceOptions" filterable clearable placeholder="选择模型" size="small" /></div>
        <div class="field"><label>生效日期</label><NInput v-model:value="priceForm.effective_date" type="date" size="small" /></div>
        <div class="field"><label>峰·命中</label><NInputNumber v-model:value="priceForm.price_hit" :min="0" :precision="4" size="small" /></div>
        <div class="field"><label>峰·未命中</label><NInputNumber v-model:value="priceForm.price_miss" :min="0" :precision="4" size="small" /></div>
        <div class="field"><label>峰·生成</label><NInputNumber v-model:value="priceForm.price_output" :min="0" :precision="4" size="small" /></div>
        <div class="field"><label>谷·命中</label><NInputNumber v-model:value="priceForm.price_hit_off" :min="0" :precision="4" size="small" /></div>
        <div class="field"><label>谷·未命中</label><NInputNumber v-model:value="priceForm.price_miss_off" :min="0" :precision="4" size="small" /></div>
        <div class="field"><label>谷·生成</label><NInputNumber v-model:value="priceForm.price_output_off" :min="0" :precision="4" size="small" /></div>
        <div class="field wide"><label>峰时段</label><NInput v-model:value="priceForm.peak_segments" placeholder="08:30-12:00,14:00-17:00 留空=全天谷" size="small" /></div>
        <div class="field"><label>周末</label><NCheckbox v-model:checked="priceForm.weekend_all_off" size="small">周末全天谷</NCheckbox></div>
      </div>
      <div class="price-hint">峰段格式 HH:MM-HH:MM，多段用英文逗号分隔；段开始含、结束不含。勾选周末全天谷后周六/周日恒按谷价。</div>
      <template #footer>
        <div class="modal-footer">
          <NButton size="small" @click="showPriceModal = false">取消</NButton>
          <NButton size="small" type="primary" :loading="priceSaving" @click="savePrice">{{ priceEditingId ? '更新' : '保存' }}</NButton>
        </div>
      </template>
    </NModal>
  </div>
</template>

<style scoped>
.cost-page { display: flex; flex-direction: column; gap: var(--space-lg); }
.cost-charts { display: flex; flex-direction: column; gap: var(--space-lg); }
.cost-toolbar { display: flex; gap: var(--space-md); align-items: center; flex-wrap: wrap; }
.cost-toolbar-right { display: flex; gap: var(--space-sm); align-items: center; margin-left: auto; }
.stack-label { font-size: 12px; color: var(--color-text-muted); }
.filter-label { font-size: 11px; color: var(--color-text-muted); }
.cost-kpis { display: grid; grid-template-columns: repeat(5, 1fr); gap: var(--space-lg); }
.cost-kpi .kpi-label { font-size: 12px; color: var(--color-text-muted); }
.cost-kpi .kpi-value { font-size: 26px; font-weight: 650; margin-top: 4px; font-variant-numeric: tabular-nums; }
.cost-kpi .kpi-sub { font-size: 12px; color: var(--color-text-muted); margin-top: 3px; }
.delta-down { color: var(--color-primary); }
.delta-up { color: var(--color-danger); }
.date-back { display: flex; align-items: center; gap: var(--space-sm); font-size: 13px; font-weight: 600; }
.chart-grid { display: grid; grid-template-columns: 1fr 1fr; gap: var(--space-lg); }
.chart-box { height: 240px; }
.chart-head { display: flex; gap: var(--space-sm); align-items: baseline; margin-bottom: 8px; }
.chart-total { font-size: 20px; font-weight: 650; }
.muted { color: var(--color-text-muted); font-size: 12px; }
.err-text { color: var(--color-danger); }
.breakdown-grid { display: grid; grid-template-columns: 1.35fr 1fr; gap: var(--space-lg); }
.segmented { display: inline-flex; border: 1px solid var(--color-border); border-radius: 8px; overflow: hidden; }
.segmented button { border: 0; background: transparent; color: var(--color-text-muted); font-size: 12px; padding: 5px 12px; cursor: pointer; }
.segmented button.on { background: var(--color-primary-soft); color: var(--color-primary); font-weight: 600; }
.breakdown-body { display: grid; grid-template-columns: 180px 1fr; gap: var(--space-lg); align-items: center; margin-top: var(--space-md); }
.donut-box { position: relative; height: 180px; }
.donut-hole { position: absolute; inset: 0; display: flex; flex-direction: column; align-items: center; justify-content: center; pointer-events: none; }
.donut-hole b { font-size: 18px; }
.donut-hole span { font-size: 11px; color: var(--color-text-muted); }
.legend { display: flex; flex-direction: column; gap: 6px; max-height: 220px; overflow: auto; }
.legend-row { display: grid; grid-template-columns: 8px 1fr auto 50px; gap: 8px; align-items: center; font-size: 12px; }
.legend-row i { width: 8px; height: 8px; border-radius: 50%; }
.legend-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.legend-cost { font-variant-numeric: tabular-nums; }
.legend-pct { color: var(--color-text-muted); text-align: right; font-variant-numeric: tabular-nums; }
.eff-row { display: flex; justify-content: space-between; align-items: center; gap: 8px; font-size: 13px; padding: 5px 0; }
.eff-title { font-size: 12px; font-weight: 600; margin: 12px 0 2px; }
.hit-bar { height: 7px; border-radius: 4px; background: var(--color-border); overflow: hidden; margin: 4px 0; }
.hit-bar i { display: block; height: 100%; }
.unpriced { margin-top: 10px; font-size: 12px; color: var(--color-warning); }
.detail-head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 8px; }
.detail-pager { display: flex; align-items: center; gap: 8px; font-size: 12px; }
.table-scroll { overflow-x: auto; }
.data-table { width: 100%; border-collapse: collapse; font-size: 12px; }
.data-table th { text-align: left; color: var(--color-text-muted); font-weight: 500; padding: 8px 6px; border-bottom: 1px solid var(--color-border); white-space: nowrap; }
.data-table td { padding: 8px 6px; border-bottom: 1px solid var(--color-border); }
.data-table tr:hover td { background: color-mix(in srgb, var(--color-primary) 4%, transparent); }
.num { text-align: right; font-variant-numeric: tabular-nums; }
.status { display: inline-flex; align-items: center; padding: 1px 7px; border-radius: 999px; font-size: 11px; background: var(--color-primary-soft); color: var(--color-primary); }
.status.error { background: color-mix(in srgb, var(--color-danger) 14%, transparent); color: var(--color-danger); }
.status.cancel { background: var(--color-border); color: var(--color-text-muted); }
.price-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.price-actions { display: flex; align-items: center; gap: 10px; }
.price-list { display: flex; flex-direction: column; gap: 4px; }
.price-row { display: flex; align-items: center; gap: 10px; padding: 7px 0; border-top: 1px solid var(--color-border); font-size: 12px; }
.price-model { min-width: 140px; font-weight: 600; }
.price-row-actions { margin-left: auto; display: flex; gap: 4px; }
.price-form { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
.field { display: flex; flex-direction: column; gap: 5px; }
.field label { font-size: 12px; color: var(--color-text-muted); }
.field.wide { grid-column: 1 / -1; }
.price-hint { font-size: 11px; color: var(--color-text-muted); margin-top: 12px; }
.modal-footer { display: flex; justify-content: flex-end; gap: 8px; }
@media (max-width: 1100px) {
  .cost-kpis { grid-template-columns: repeat(3, 1fr); }
  .chart-grid, .breakdown-grid { grid-template-columns: 1fr; }
}
@media (max-width: 720px) {
  .cost-kpis { grid-template-columns: 1fr 1fr; }
  .breakdown-body { grid-template-columns: 1fr; }
}
</style>
