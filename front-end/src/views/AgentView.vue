<script setup>
import { ref, onMounted } from 'vue'
import { useRouter } from 'vue-router'
import { api } from '@/api/client'
import { errorMessage } from '@/api/response'
import DataState from '@/components/DataState.vue'
import { useConversationsStore } from '@/stores/conversations'
import {
  NButton,
  NModal,
  NForm,
  NFormItem,
  NInput,
  NSwitch,
  NGi,
  NGrid,
  useMessage
} from 'naive-ui'
import { useMobile } from '@/composables/useMobile'
import ListItemCard from '@/components/ListItemCard.vue'
import PageHeader from '@/components/PageHeader.vue'

const message = useMessage()
const { isMobile } = useMobile()
const router = useRouter()
const convs = useConversationsStore()

const agents = ref([])
const loading = ref(false)
const loadError = ref('')
const modalVisible = ref(false)
const editing = ref(null)
const formValue = ref({ name: '', system_prompt: '', deep_mode: false, temperature: null, max_tokens: null, thinking: true })
const submitting = ref(false)

// 请求序号：连续刷新时，慢的旧响应不许覆盖新结果
let listSeq = 0

async function fetchAgents() {
  const my = ++listSeq
  loading.value = true
  try {
    const res = await api.get('/api/agents')
    if (my !== listSeq) return
    agents.value = res.agents || []
    loadError.value = ''
  } catch (e) {
    if (my !== listSeq) return
    console.error('Failed to load agents', e)
    const msg = errorMessage(e, '加载智能体列表失败')
    if (!agents.value.length) loadError.value = msg
    else message.error(msg)
  } finally {
    if (my === listSeq) loading.value = false
  }
}

function openCreate() {
  editing.value = null
  formValue.value = { name: '', system_prompt: '', deep_mode: false, temperature: null, max_tokens: null, thinking: true }
  modalVisible.value = true
}

function openEdit(agent) {
  editing.value = agent
  let temperature = null, maxTokens = null, thinking = true, deepMode = false
  if (agent.params_json) {
    try {
      const p = JSON.parse(agent.params_json)
      temperature = p.temperature ?? null
      maxTokens = p.max_tokens ?? null
      thinking = p.thinking ?? true
      deepMode = p.deep_mode ?? false
    } catch (e) {
      console.warn('[agent] bad params_json, fallback to defaults', e)
    }
  }
  formValue.value = {
    name: agent.name,
    system_prompt: agent.system_prompt,
    deep_mode: deepMode,
    temperature,
    max_tokens: maxTokens,
    thinking
  }
  modalVisible.value = true
}

function buildAgentPayload(fv) {
  const p = { name: fv.name, system_prompt: fv.system_prompt }
  const params = {}
  if (fv.temperature !== null && fv.temperature !== undefined && fv.temperature !== '') {
    params.temperature = Number(fv.temperature)
  }
  if (fv.max_tokens !== null && fv.max_tokens !== undefined && fv.max_tokens !== '') {
    params.max_tokens = Number(fv.max_tokens)
  }
  if (fv.thinking !== null && fv.thinking !== undefined) {
    params.thinking = fv.thinking
  }
  if (fv.deep_mode !== null && fv.deep_mode !== undefined) {
    params.deep_mode = fv.deep_mode
  }
  if (Object.keys(params).length > 0) {
    p.params_json = JSON.stringify(params)
  }
  return p
}

async function handleSubmit() {
  submitting.value = true
  try {
    const payload = buildAgentPayload(formValue.value)
    if (editing.value) {
      await api.patch(`/api/agents/${editing.value.id}`, payload)
      message.success('更新成功')
    } else {
      await api.post('/api/agents', payload)
      message.success('创建成功')
    }
    modalVisible.value = false
    fetchAgents()
  } catch (e) {
    message.error(errorMessage(e, '操作失败'))
  } finally {
    submitting.value = false
  }
}

async function handleDelete(agent) {
  try {
    await api.delete(`/api/agents/${agent.id}`)
    message.success('删除成功')
    fetchAgents()
  } catch (e) {
    message.error(errorMessage(e, '删除失败'))
  }
}

async function handleStartChat(agent) {
  try {
    const conv = await convs.create(agent.id)
    router.push(`/chat/${conv.id}`)
  } catch (e) {
    console.error('Failed to create conversation', e)
    message.error(errorMessage(e, '创建对话失败'))
  }
}

function getCardActions(agent) {
  return [
    { key: 'edit', label: '编辑', onClick: () => openEdit(agent) },
    { key: 'delete', label: '删除', type: 'error', confirm: '确认删除此智能体？', onClick: () => handleDelete(agent) }
  ]
}

function getCardPrimaryActions(agent) {
  return [
    { key: 'chat', label: '开始对话', type: 'tertiary', onClick: () => handleStartChat(agent) }
  ]
}

onMounted(fetchAgents)
</script>

<template>
  <div style="height: 100%; display: flex; flex-direction: column; background: transparent;">
    <div class="page-scroll">
      <PageHeader title="智能体">
        <template #actions>
          <button class="icon-btn" type="button" aria-label="新建" title="新建" @click="openCreate">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M12 5v14M5 12h14"/></svg>
          </button>
        </template>
      </PageHeader>
      <DataState
        :loading="loading"
        :error="loadError"
        :empty="!agents.length"
        empty-text="还没有智能体"
        @retry="fetchAgents"
      >
        <NGrid :cols="isMobile ? 1 : 3" :x-gap="16" :y-gap="16">
          <NGi v-for="agent in agents" :key="agent.id">
            <ListItemCard
              :title="agent.name"
              :content="agent.system_prompt"
              :metadata="`创建于 ${new Date(agent.created_at).toLocaleDateString()}`"
              :actions="getCardActions(agent)"
              :primary-actions="getCardPrimaryActions(agent)"
              max-content-height="120px"
            />
          </NGi>
        </NGrid>
      </DataState>
    </div>

    <NModal v-model:show="modalVisible" :title="editing ? '编辑智能体' : '创建智能体'" preset="card" style="width: 560px;">
      <NForm label-placement="top">
        <NFormItem label="名称" required>
          <NInput v-model:value="formValue.name" placeholder="智能体名称" maxlength="50" />
        </NFormItem>
        <NFormItem label="System Prompt" required>
          <NInput
            v-model:value="formValue.system_prompt"
            type="textarea"
            placeholder="定义智能体的行为和角色"
            :autosize="{ minRows: 4, maxRows: 10 }"
            maxlength="3000"
          />
        </NFormItem>
        <!-- <NFormItem label="默认 Pro 模式">
          <NSwitch v-model:value="formValue.deep_mode" />
        </NFormItem>
        <NFormItem label="思考模式">
          <NSwitch v-model:value="formValue.thinking" />
        </NFormItem>
        <NFormItem label="Temperature (0~2)">
          <NInput v-model:value="formValue.temperature" placeholder="默认 1.0" />
        </NFormItem>
        <NFormItem label="Max Tokens">
          <NInput v-model:value="formValue.max_tokens" placeholder="默认 4096" />
        </NFormItem> -->
      </NForm>
      <div style="margin-top: var(--space-md); text-align: right;">
        <NButton style="margin-right: 8px;" @click="modalVisible = false">取消</NButton>
        <NButton type="primary" :loading="submitting" @click="handleSubmit">确定</NButton>
      </div>
    </NModal>
  </div>
</template>
