<script setup>
import { ref, onMounted } from 'vue'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import DataState from '@/components/DataState.vue'
import {
  NDataTable,
  NSelect,
  NDatePicker,
  NPagination,
  useMessage
} from 'naive-ui'
import PageHeader from '@/components/PageHeader.vue'

const message = useMessage()

const bills = ref([])
const loading = ref(false)
const loadError = ref('')
const page = ref(1)
const pageSize = 20
const total = ref(0)

const filterDateRange = ref(null)
const filterCategory = ref(null)
const draftStart = ref(null)
const draftEnd = ref(null)
const draftCategory = ref(null)

// 本地年月日拼串：toISOString() 是 UTC，东八区会整体差一天
function ymd(t) {
  const d = new Date(t)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

const categoryOptions = [
  { label: '全部', value: null },
  { label: '餐饮', value: '餐饮' },
  { label: '服装', value: '服装' },
  { label: '交通', value: '交通' },
  { label: '居住', value: '居住' },
  { label: '旅游', value: '旅游' },
  { label: '美容', value: '美容' },
  { label: '人情', value: '人情' },
  { label: '日用', value: '日用' },
  { label: '数码', value: '数码' },
  { label: '学习', value: '学习' },
  { label: '医疗', value: '医疗' },
  { label: '娱乐', value: '娱乐' }
]

const columns = [
  { title: '项目', key: 'item', width: 140, ellipsis: { tooltip: true } },
  { title: '金额', key: 'amount', width: 80, render: (row) => `¥${row.amount?.toFixed(2)}` },
  { title: '一级分类', key: 'category1', width: 90 },
  { title: '二级分类', key: 'category2', width: 90 },
  { title: '消费类型', key: 'consume_type', width: 90 },
  { title: '日期', key: 'date', width: 110 },
  { title: '支付方式', key: 'pay_type', width: 90 },
  { title: '归属人', key: 'owner', width: 80 },
  { title: '备注', key: 'remark', width: 120, ellipsis: { tooltip: true } }
]

function rowKey(row) { return row.id }

// 请求序号：快速改筛选/翻页时，慢的旧响应不许覆盖新结果
let listSeq = 0

async function fetchBills() {
  const my = ++listSeq
  loading.value = true
  try {
    const offset = (page.value - 1) * pageSize
    let url = `/api/bills?limit=${pageSize}&offset=${offset}`
    if (filterDateRange.value) {
      const [start, end] = filterDateRange.value
      if (start) url += `&start_date=${ymd(start)}`
      if (end) url += `&end_date=${ymd(end)}`
    }
    if (filterCategory.value) url += `&category=${encodeURIComponent(filterCategory.value)}`

    const res = await api.get(url)
    if (my !== listSeq) return
    bills.value = res.bills || []
    total.value = res.total || 0
    loadError.value = ''
  } catch (e) {
    if (my !== listSeq) return
    console.error('Failed to load bills', e)
    const msg = errorMessage(e, '加载账单列表失败')
    if (!bills.value.length) loadError.value = msg
    else message.error(msg)
  } finally {
    if (my === listSeq) loading.value = false
  }
}

function handleFilterChange() {
  page.value = 1
  fetchBills()
}

function openFilter() {
  draftStart.value = filterDateRange.value?.[0] ?? null
  draftEnd.value = filterDateRange.value?.[1] ?? null
  draftCategory.value = filterCategory.value
}

// 选反了就顺手把另一端挪过来，applyFilters 永远能提交（面板不会被关掉后丢草稿）
function onDraftStart(v) {
  draftStart.value = v
  if (v && draftEnd.value && v > draftEnd.value) draftEnd.value = v
}

function onDraftEnd(v) {
  draftEnd.value = v
  if (v && draftStart.value && v < draftStart.value) draftStart.value = v
}

function applyFilters() {
  filterDateRange.value = (draftStart.value || draftEnd.value) ? [draftStart.value, draftEnd.value] : null
  filterCategory.value = draftCategory.value
  handleFilterChange()
}

// 草稿式：只清面板里的草稿，点「查看结果」才提交，避免清一次拉一次
function clearFilters() {
  draftStart.value = null
  draftEnd.value = null
  draftCategory.value = null
}

// 胶囊行上的「清除」：已生效的筛选一次清掉
function resetFilters() {
  filterDateRange.value = null
  filterCategory.value = null
  handleFilterChange()
}

function formatRange(range) {
  if (!range) return ''
  const fmt = (t) => {
    const d = new Date(t)
    return `${d.getMonth() + 1}/${d.getDate()}`
  }
  // 允许只选一端；两端都有才画区间
  if (range[0] && range[1]) return `${fmt(range[0])} – ${fmt(range[1])}`
  return fmt(range[0] || range[1])
}

onMounted(fetchBills)
</script>

<template>
  <div style="height: 100%; display: flex; flex-direction: column; background: transparent;">
    <div class="page-scroll">
      <PageHeader
        title="账单"
        filterable
        :filter-count="(filterCategory ? 1 : 0) + (filterDateRange ? 1 : 0)"
        @open-filter="openFilter"
        @apply="applyFilters"
        @clear="clearFilters"
        @reset="resetFilters"
      >
        <template #pills>
          <span v-if="filterCategory" class="filter-pill">
            {{ filterCategory }}
            <button type="button" aria-label="移除分类筛选" @click="filterCategory = null; handleFilterChange()">×</button>
          </span>
          <span v-if="filterDateRange" class="filter-pill">
            {{ formatRange(filterDateRange) }}
            <button type="button" aria-label="移除日期筛选" @click="filterDateRange = null; handleFilterChange()">×</button>
          </span>
        </template>

        <template #filters>
          <div class="filter-label">分类</div>
          <NSelect
            v-model:value="draftCategory"
            :options="categoryOptions"
            size="small"
            clearable
            placeholder="全部分类"
            style="width: 100%; margin-bottom: 16px;"
          />
          <div class="filter-label">日期范围</div>
          <div style="display: flex; align-items: center; gap: 8px;">
            <NDatePicker
              :value="draftStart"
              type="date"
              clearable
              size="small"
              placeholder="开始日期"
              style="flex: 1; min-width: 0;"
              @update:value="onDraftStart"
            />
            <span style="color: var(--color-text-muted);">–</span>
            <NDatePicker
              :value="draftEnd"
              type="date"
              clearable
              size="small"
              placeholder="结束日期"
              style="flex: 1; min-width: 0;"
              @update:value="onDraftEnd"
            />
          </div>
        </template>
      </PageHeader>

      <DataState
        :loading="loading"
        :error="loadError"
        :empty="!bills.length"
        empty-text="暂无账单"
        @retry="fetchBills"
      >
        <NDataTable
          :columns="columns"
          :data="bills"
          :loading="loading"
          :row-key="rowKey"
          size="small"
          :scroll-x="800"
        />
      </DataState>
      <div v-if="total > pageSize" style="margin-top: var(--space-md); display: flex; justify-content: center;">
        <NPagination
          v-model:page="page"
          :page-count="Math.ceil(total / pageSize)"
          @update:page="fetchBills"
        />
      </div>
    </div>
  </div>
</template>
