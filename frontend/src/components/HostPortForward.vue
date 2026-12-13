<template>
  <div class="pf-pane">
    <a-alert
      v-if="local" type="info" show-icon class="mb"
      :message="t('hosts.portForward.localHint')"
    />
    <a-alert
      v-else-if="!online" type="warning" show-icon class="mb"
      :message="t('hosts.portForward.offline')"
    />
    <a-alert
      v-else-if="view.status === 'agent_too_old'" type="warning" show-icon class="mb"
      :message="t('hosts.portForward.agentTooOld', { min: view.minAgentVersion || '1.0.69' })"
    />
    <a-alert
      v-if="view.status === 'sync_required'" type="warning" show-icon class="mb"
      :message="t('hosts.portForward.syncRequired')"
    />
    <a-alert
      v-if="view.lastError" type="error" show-icon class="mb" :message="view.lastError" />

    <div class="pf-head">
      <div class="pf-title-wrap">
        <div class="pf-title">
          <span>{{ t('hosts.portForward.title') }}</span>
          <a-tag :color="summaryColor">{{ summaryLabel }}</a-tag>
          <span class="rev mono">{{ t('hosts.portForward.revision', { rev: view.revision || 0, applied: view.appliedRevision || 0 }) }}</span>
        </div>
        <div class="hint">
          {{ t('hosts.portForward.hint1') }}<span class="mono">nftables pf_allow</span>{{ t('hosts.portForward.hint2') }}<span class="mono">{{ t('hosts.portForward.windowsFirewall') }}</span>{{ t('hosts.portForward.hint3') }}
        </div>
      </div>
      <a-space wrap>
        <a-button size="small" :loading="loading" @click="load">{{ t('common.refresh') }}</a-button>
        <a-button size="small" :loading="syncing" :disabled="!canEdit" @click="resync">{{ t('hosts.portForward.resync') }}</a-button>
        <a-button size="small" type="primary" :disabled="!canEdit" @click="openCreate">{{ t('hosts.portForward.create') }}</a-button>
      </a-space>
    </div>

    <a-table
      v-if="!narrow"
      :data-source="items" :columns="columns" row-key="id" size="small"
      :pagination="false" :loading="loading" :scroll="{ x: 1180 }" class="pf-table"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'name'">
          <div class="name-cell">
            <span class="pf-name">{{ record.name || t('hosts.portForward.mappingName', { id: record.id }) }}</span>
            <a-tag v-if="record.relay" color="blue">{{ t('hosts.portForward.relay') }}</a-tag>
            <a-tag v-if="!record.enabled" color="default">{{ t('common.disabled') }}</a-tag>
          </div>
        </template>
        <template v-else-if="column.key === 'listen'">
          <div class="mono">{{ record.listenAddr }}:{{ record.listenPort }}</div>
          <div class="sub">{{ record.protocol.toUpperCase() }}</div>
        </template>
        <template v-else-if="column.key === 'target'">
          <div class="mono">{{ record.relay ? (record.dstAddr || '127.0.0.1') : record.targetAddr }}:{{ record.targetPort }}</div>
          <div v-if="record.relay" class="sub">{{ t('hosts.portForward.relayTarget', { addr: record.targetAddr || '—' }) }}</div>
          <div v-else class="sub">{{ record.proxyProtocol && record.proxyProtocol !== 'none' ? `PROXY ${record.proxyProtocol}` : t('hosts.common.direct') }}<span v-if="record.maxConns">{{ t('hosts.portForward.maxConns', { n: record.maxConns }) }}</span></div>
        </template>
        <template v-else-if="column.key === 'source'">
          <div v-if="record.sourceCidrs?.length" class="sources">
            <a-tag v-for="s in record.sourceCidrs" :key="s" class="mono source-tag">{{ s }}</a-tag>
          </div>
          <span v-else class="sub">{{ t('hosts.portForward.anySource') }}</span>
          <a-tag v-if="record.openToInternet" color="red">{{ t('hosts.portForward.openToInternet') }}</a-tag>
        </template>
        <template v-else-if="column.key === 'status'">
          <div class="status-cell">
            <a-tag :color="statusColor(record.runtime?.status)">{{ statusLabel(record.runtime?.status) }}</a-tag>
            <a-tag
              v-for="ls in record.runtime?.listeners || []" :key="ls.key"
              :color="listenerColor(ls.state)" class="mono listener-tag"
              :title="ls.error || ''"
            >{{ listenerName(ls.key) }} {{ listenerLabel(ls.state) }}</a-tag>
          </div>
        </template>
        <template v-else-if="column.key === 'traffic'">
          <div class="mono">{{ t('hosts.portForward.connections', { n: record.runtime?.activeConns || 0 }) }}</div>
          <div class="sub">↓ {{ fmtBytes(record.runtime?.bytesIn || 0) }} · ↑ {{ fmtBytes(record.runtime?.bytesOut || 0) }}</div>
        </template>
        <template v-else-if="column.key === 'actions'">
          <a-space size="small" wrap>
            <template v-if="record.relay">
              <a-button size="small" type="link" @click="goMesh">{{ t('hosts.portForward.manageInMesh') }}</a-button>
            </template>
            <template v-else>
              <a-button size="small" type="link" :disabled="!canEdit" @click="openEdit(record)">{{ t('common.edit') }}</a-button>
              <a-popconfirm
                :title="record.enabled ? t('hosts.portForward.disableConfirm') : t('hosts.portForward.enableConfirm')"
                :ok-text="t('common.confirm')" :cancel-text="t('common.cancel')" @confirm="toggle(record)"
              >
                <a-button size="small" type="link" :disabled="!canEdit">{{ record.enabled ? t('hosts.common.stop') : t('common.enable') }}</a-button>
              </a-popconfirm>
            </template>
            <a-popconfirm :title="t('hosts.portForward.deleteConfirm')" :ok-text="t('common.delete')" :cancel-text="t('common.cancel')" @confirm="remove(record)">
              <a-button size="small" type="link" danger :disabled="!canEdit">{{ t('common.delete') }}</a-button>
            </a-popconfirm>
          </a-space>
        </template>
      </template>
    </a-table>

    <!-- 手机端：映射改成卡片列表，状态/来源/操作一眼可见，不用横向滚动找按钮 -->
    <div v-else class="pf-cards">
      <div v-for="row in items" :key="row.id" class="pf-card">
        <div class="pf-card-head">
          <div class="pf-card-name">
            <span class="pf-name">{{ row.name || t('hosts.portForward.mappingName', { id: row.id }) }}</span>
            <a-tag v-if="row.relay" color="blue">{{ t('hosts.portForward.relay') }}</a-tag>
            <a-tag v-if="!row.enabled" color="default">{{ t('common.disabled') }}</a-tag>
          </div>
          <a-tag :color="statusColor(row.runtime?.status)">{{ statusLabel(row.runtime?.status) }}</a-tag>
        </div>
        <div class="pf-line">
          <span class="pf-k">{{ t('hosts.portForward.listen') }}</span>
          <span class="mono">{{ row.listenAddr }}:{{ row.listenPort }}</span>
          <span class="sub">{{ row.protocol.toUpperCase() }}</span>
        </div>
        <div class="pf-line">
          <span class="pf-k">{{ t('hosts.portForward.target') }}</span>
          <span class="mono">{{ row.relay ? (row.dstAddr || '127.0.0.1') : row.targetAddr }}:{{ row.targetPort }}</span>
          <span v-if="row.relay" class="sub">{{ t('hosts.portForward.relayTargetShort', { addr: row.targetAddr || '—' }) }}</span>
          <span v-else class="sub">{{ row.proxyProtocol && row.proxyProtocol !== 'none' ? `PROXY ${row.proxyProtocol}` : t('hosts.common.direct') }}<span v-if="row.maxConns">{{ t('hosts.portForward.maxConns', { n: row.maxConns }) }}</span></span>
        </div>
        <div class="pf-line">
          <span class="pf-k">{{ t('hosts.portForward.source') }}</span>
          <a-tag v-for="s in row.sourceCidrs || []" :key="s" class="mono source-tag">{{ s }}</a-tag>
          <span v-if="!row.sourceCidrs?.length" class="sub">{{ t('hosts.portForward.anySource') }}</span>
          <a-tag v-if="row.openToInternet" color="red">{{ t('hosts.portForward.openToInternet') }}</a-tag>
        </div>
        <div class="pf-card-foot">
          <span class="sub">{{ t('hosts.portForward.connections', { n: row.runtime?.activeConns || 0 }) }} · ↓ {{ fmtBytes(row.runtime?.bytesIn || 0) }} · ↑ {{ fmtBytes(row.runtime?.bytesOut || 0) }}</span>
          <a-space size="small" wrap>
            <a-button v-if="row.relay" size="small" type="link" @click="goMesh">{{ t('hosts.portForward.manageInMesh') }}</a-button>
            <a-button v-else size="small" type="link" :disabled="!canEdit" @click="openEdit(row)">{{ t('common.edit') }}</a-button>
            <a-popconfirm
              :title="row.enabled ? t('hosts.portForward.disableConfirm') : t('hosts.portForward.enableConfirm')"
              :ok-text="t('common.confirm')" :cancel-text="t('common.cancel')" @confirm="toggle(row)"
            >
              <a-button size="small" type="link" :disabled="!canEdit">{{ row.enabled ? t('hosts.common.stop') : t('common.enable') }}</a-button>
            </a-popconfirm>
            <a-popconfirm :title="t('hosts.portForward.deleteConfirm')" :ok-text="t('common.delete')" :cancel-text="t('common.cancel')" @confirm="remove(row)">
              <a-button size="small" type="link" danger :disabled="!canEdit">{{ t('common.delete') }}</a-button>
            </a-popconfirm>
          </a-space>
        </div>
      </div>
      <a-empty v-if="!items.length" :description="t('hosts.portForward.empty')" />
    </div>

    <a-modal
      v-model:open="modalOpen" :title="editingId ? t('hosts.portForward.editTitle') : t('hosts.portForward.createTitle')"
      :width="narrow ? '94vw' : 640" :confirm-loading="saving" @ok="save" :ok-text="t('hosts.portForward.saveAndPush')"
    >
      <a-form layout="vertical" class="pf-form">
        <a-form-item :label="t('common.name')">
          <a-input v-model:value="form.name" :placeholder="t('hosts.portForward.namePlaceholder')" :maxlength="64" />
        </a-form-item>
        <a-row :gutter="12">
          <a-col :span="14">
            <a-form-item :label="t('hosts.portForward.listenAddr')">
              <a-auto-complete
                v-model:value="form.listenAddr" :options="listenOptions"
                :placeholder="t('hosts.portForward.listenAddrPlaceholder')" class="mono"
              />
            </a-form-item>
          </a-col>
          <a-col :span="10">
            <a-form-item :label="t('hosts.portForward.listenPort')">
              <a-input-number v-model:value="form.listenPort" :min="1" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-row :gutter="12">
          <a-col :span="14">
            <a-form-item :label="t('hosts.portForward.targetAddr')">
              <a-input v-model:value="form.targetAddr" :placeholder="t('hosts.portForward.targetAddrPlaceholder')" class="mono" />
            </a-form-item>
          </a-col>
          <a-col :span="10">
            <a-form-item :label="t('hosts.portForward.targetPort')">
              <a-input-number v-model:value="form.targetPort" :min="1" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-row :gutter="12">
          <a-col :span="10">
            <a-form-item :label="t('hosts.portForward.protocol')">
              <a-select v-model:value="form.protocol">
                <a-select-option value="tcp">TCP</a-select-option>
                <a-select-option value="udp">UDP</a-select-option>
                <a-select-option value="both">TCP + UDP</a-select-option>
              </a-select>
            </a-form-item>
          </a-col>
          <a-col :span="7">
            <a-form-item :label="t('hosts.portForward.maxConnsLabel')">
              <a-input-number v-model:value="form.maxConns" :min="0" :max="65535" style="width: 100%" :placeholder="t('hosts.portForward.maxConnsPlaceholder')" />
            </a-form-item>
          </a-col>
          <a-col :span="7">
            <a-form-item label="PROXY protocol">
              <a-select v-model:value="form.proxyProtocol" :disabled="form.protocol !== 'tcp'">
                <a-select-option value="none">{{ t('hosts.common.off') }}</a-select-option>
                <a-select-option value="v1">{{ t('hosts.portForward.proxyV1') }}</a-select-option>
                <a-select-option value="v2">{{ t('hosts.portForward.proxyV2') }}</a-select-option>
              </a-select>
            </a-form-item>
          </a-col>
        </a-row>
        <a-form-item :label="t('hosts.portForward.sourceCidrLabel')">
          <a-textarea
            v-model:value="form.sourceText" :rows="3"
            placeholder="10.0.0.0/8&#10;192.168.1.0/24&#10;2001:db8::/32"
          />
          <div class="hint">{{ t('hosts.portForward.sourceHint1') }}<span class="mono">::</span>{{ t('hosts.portForward.sourceHint2') }}</div>
        </a-form-item>
        <a-form-item>
          <a-checkbox v-model:checked="form.dropExistingOnTargetChange">{{ t('hosts.portForward.dropExisting') }}</a-checkbox>
          <div class="hint">{{ t('hosts.portForward.dropExistingHint') }}</div>
        </a-form-item>
        <a-form-item>
          <a-checkbox v-model:checked="form.allowReservedPort">{{ t('hosts.portForward.allowReserved') }}</a-checkbox>
          <div class="hint">{{ t('hosts.portForward.allowReservedHint') }}</div>
        </a-form-item>

        <a-alert
          v-if="highRisk && form.enabled" type="warning" show-icon class="mb"
          :message="t('hosts.portForward.highRisk')"
        >
          <template #action>
            <a-checkbox v-model:checked="form.riskAck">{{ t('hosts.portForward.riskAck') }}</a-checkbox>
          </template>
        </a-alert>
        <a-alert v-if="editingId" type="info" show-icon :message="t('hosts.portForward.saveHint')" />
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { getQuiet, post, put, del } from '../api'
import { fmtBytes } from '../utils/format'

const { t } = useI18n()

const props = defineProps<{
  hostId: number | null
  local: boolean
  online: boolean
  active: boolean
}>()
const emit = defineEmits<{ (e: 'go-mesh'): void }>()

type Item = {
  id: number
  name: string
  enabled: boolean
  listenAddr: string
  listenPort: number
  protocol: string
  targetAddr: string
  targetPort: number
  sourceCidrs: string[]
  maxConns: number
  proxyProtocol: string
  dropExistingOnTargetChange: boolean
  // 跨主机（虚拟组网中继）规则：只读，编辑入口在组网页
  relay?: boolean
  dstHostId?: number
  dstAddr?: string
  // 监听通配且未限定来源：等价于对公网全开，前端标红提醒。
  openToInternet?: boolean
  runtime?: {
    status?: string
    activeConns?: number
    bytesIn?: number
    bytesOut?: number
    listeners?: { key: string; state: string; error?: string }[]
  }
}

const loading = ref(false)
const saving = ref(false)
const syncing = ref(false)
const modalOpen = ref(false)
const editingId = ref(0)
const narrow = ref(false)
const view = reactive<any>({ status: '', items: [], revision: 0, appliedRevision: 0, syncRequired: false, minAgentVersion: '1.0.69' })
const items = computed<Item[]>(() => Array.isArray(view.items) ? view.items : [])

const form = reactive<any>({
  name: '', enabled: true, listenAddr: '0.0.0.0', listenPort: 8080,
  protocol: 'tcp', targetAddr: '127.0.0.1', targetPort: 80,
  sourceText: '', maxConns: 0, proxyProtocol: 'none',
  dropExistingOnTargetChange: false, allowReservedPort: false, riskAck: false,
})

const columns = computed(() => [
  { title: t('common.name'), key: 'name', width: 150 },
  { title: t('hosts.portForward.listen'), key: 'listen', width: 150 },
  { title: t('hosts.portForward.target'), key: 'target', width: 190 },
  { title: t('hosts.portForward.source'), key: 'source', width: 180, responsive: ['md'] },
  { title: t('common.status'), key: 'status', width: 190 },
  { title: t('hosts.portForward.connectionsHeader'), key: 'traffic', width: 145, responsive: ['md'] },
  { title: t('common.actions'), key: 'actions', width: 170 },
])

// 组网视图已并入主机页：交给父组件直接切右栏，避免同路由同 hash 时
// router.push 被判定为无变化而点击无反应。
const goMesh = () => emit('go-mesh')

const canEdit = computed(() => (props.local || props.online) && !!props.hostId && view.status !== 'agent_too_old')
const listenOptions = computed(() => [
  { value: '0.0.0.0', label: `0.0.0.0${t('hosts.portForward.listenAllV4')}` },
  { value: '::', label: `::${t('hosts.portForward.listenAllV6')}` },
  { value: '127.0.0.1', label: `127.0.0.1${t('hosts.portForward.listenLocalOnly')}` },
])
const summaryLabel = computed(() => ({
  active: t('hosts.portForward.stateActive'), partial: t('hosts.portForward.statePartial'), failed: t('hosts.portForward.stateFailed'),
  disabled: t('hosts.portForward.stateDisabled'), sync_required: t('hosts.portForward.stateSyncRequired'),
  agent_offline: t('hosts.portForward.stateAgentOffline'), agent_too_old: t('hosts.portForward.stateAgentTooOld'),
  pending: t('hosts.portForward.statePending'),
} as Record<string, string>)[view.status] || view.status || t('common.unknown'))
const summaryColor = computed(() => ({
  active: 'green', partial: 'orange', failed: 'red', disabled: 'default',
  sync_required: 'orange', agent_offline: 'default', agent_too_old: 'orange', pending: 'blue',
} as Record<string, string>)[view.status] || 'default')

const highRiskPorts = new Set([22, 2375, 2376, 3306, 5432, 6379, 9000, 9200, 11211, 27017, 5672, 6443])
const highRisk = computed(() => {
  const wildcard = !form.listenAddr || form.listenAddr === '0.0.0.0' || form.listenAddr === '::'
  const sources = parseSources(form.sourceText)
  const unrestricted = !sources.length || sources.every(s => s === '0.0.0.0/0' || s === '::/0')
  return wildcard && unrestricted && highRiskPorts.has(Number(form.targetPort))
})

function statusLabel(s?: string) {
  return ({
    active: t('hosts.portForward.stateActive'), partial: t('hosts.portForward.statePartial'), failed: t('common.failed'),
    disabled: t('hosts.common.stopped'), pending: t('hosts.portForward.statePending'),
    listening: t('hosts.portForward.stateListening'), sync_required: t('hosts.portForward.stateSyncRequired'),
  } as Record<string, string>)[s || ''] || s || '-'
}
function statusColor(s?: string) {
  return ({ active: 'green', partial: 'orange', failed: 'red', disabled: 'default', pending: 'blue', listening: 'green' } as Record<string, string>)[s || ''] || 'default'
}
function listenerName(key: string) {
  if (key.startsWith('udp/')) return 'UDP'
  if (key.startsWith('tcp/')) return 'TCP'
  return key
}
function listenerLabel(s: string) {
  return ({
    listening: t('hosts.portForward.listenerListening'), failed: t('common.failed'),
    pending: t('hosts.portForward.statePending'), disabled: t('hosts.common.stop'),
  } as Record<string, string>)[s] || s
}
function listenerColor(s: string) {
  return ({ listening: 'green', failed: 'red', pending: 'blue', disabled: 'default' } as Record<string, string>)[s] || 'default'
}

function parseSources(text: string): string[] {
  return String(text || '').split(/[\s,;]+/).map(x => x.trim()).filter(Boolean)
}

async function load() {
  if (!props.hostId) return
  loading.value = true
  try {
    const r = await getQuiet<any>(`/api/hosts/${props.hostId}/forwards`)
    view.lastError = r?.lastError || ''
    Object.assign(view, r || {})
  } catch (e: any) {
    view.lastError = e?.response?.data?.error || t('hosts.portForward.loadFailed')
  } finally {
    loading.value = false
  }
}

async function resync() {
  if (!props.hostId) return
  syncing.value = true
  try {
    await post(`/api/hosts/${props.hostId}/forwards/sync`)
    message.success(t('hosts.portForward.resyncDone'))
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.portForward.syncFailed'))
  } finally {
    syncing.value = false
  }
}

function resetForm() {
  Object.assign(form, {
    name: '', enabled: true, listenAddr: '0.0.0.0', listenPort: 8080,
    protocol: 'tcp', targetAddr: '127.0.0.1', targetPort: 80,
    sourceText: '', maxConns: 0, proxyProtocol: 'none',
    dropExistingOnTargetChange: false, allowReservedPort: false, riskAck: false,
  })
}

function openCreate() {
  editingId.value = 0
  resetForm()
  modalOpen.value = true
}

function openEdit(row: Item) {
  editingId.value = row.id
  Object.assign(form, {
    name: row.name || '', enabled: row.enabled, listenAddr: row.listenAddr,
    listenPort: row.listenPort, protocol: row.protocol, targetAddr: row.targetAddr,
    targetPort: row.targetPort, sourceText: (row.sourceCidrs || []).join('\n'),
    maxConns: row.maxConns || 0, proxyProtocol: row.proxyProtocol || 'none',
    dropExistingOnTargetChange: !!row.dropExistingOnTargetChange,
    allowReservedPort: false, riskAck: false,
  })
  modalOpen.value = true
}

function payload() {
  return {
    name: form.name,
    enabled: form.enabled,
    listenAddr: form.listenAddr,
    listenPort: Number(form.listenPort),
    protocol: form.protocol,
    targetAddr: form.targetAddr,
    targetPort: Number(form.targetPort),
    sourceCidrs: parseSources(form.sourceText),
    maxConns: Number(form.maxConns || 0),
    proxyProtocol: form.proxyProtocol,
    dropExistingOnTargetChange: !!form.dropExistingOnTargetChange,
    allowReservedPort: !!form.allowReservedPort,
    riskAck: !!form.riskAck,
  }
}

async function save() {
  if (!props.hostId) return
  if (form.enabled && highRisk.value && !form.riskAck) {
    message.warning(t('hosts.portForward.riskAckRequired'))
    return
  }
  saving.value = true
  try {
    const url = editingId.value
      ? `/api/hosts/${props.hostId}/forwards/${editingId.value}`
      : `/api/hosts/${props.hostId}/forwards`
    const r: any = editingId.value ? await put(url, payload()) : await post(url, payload())
    modalOpen.value = false
    await load()
    const status = r?.item?.runtime?.status
    if (status === 'failed') {
      message.warning(t('hosts.portForward.savedButFailed'))
    } else if (status === 'partial') {
      message.warning(t('hosts.portForward.savedButPartial'))
    } else {
      message.success(editingId.value ? t('hosts.portForward.savedPushed') : t('hosts.portForward.createdPushed'))
    }
  } catch (e: any) {
    const status = e?.response?.status
    const msg = e?.response?.data?.error || t('errors.saveFailed')
    if (status === 428) {
      form.riskAck = false
      message.warning(msg)
    } else {
      message.error(msg)
    }
  } finally {
    saving.value = false
  }
}

async function toggle(row: Item) {
  if (!props.hostId) return
  try {
    await post(`/api/hosts/${props.hostId}/forwards/${row.id}/toggle`)
    message.success(row.enabled ? t('hosts.common.stopped') : t('common.enabled'))
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.operationFailed'))
  }
}

async function remove(row: Item) {
  if (!props.hostId) return
  try {
    await del(`/api/hosts/${props.hostId}/forwards/${row.id}`)
    message.success(t('hosts.common.deleted'))
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.deleteFailed'))
  }
}

onMounted(() => {
  narrow.value = window.innerWidth < 900
  load()
})
watch(() => props.hostId, () => load())
watch(() => props.active, (v) => { if (v) load() })
watch(() => form.protocol, (v) => {
  if (v !== 'tcp' && form.proxyProtocol !== 'none') form.proxyProtocol = 'none'
})
</script>

<style scoped>
.pf-pane { padding-bottom: 8px; }
.pf-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; margin-bottom: 12px; }
.pf-title-wrap { flex: 1 1 320px; min-width: 0; }
.pf-head > :deep(.ant-space) { flex: none; }
.pf-title { display: flex; align-items: center; gap: 8px; font-weight: 600; color: var(--color-ink); }
.rev { font-size: 11px; color: var(--color-slate); font-weight: 400; }
.hint { font-size: 12px; color: var(--color-slate); margin-top: 3px; line-height: 1.5; }
.mb { margin-bottom: 10px; }
.pf-table :deep(.ant-table-thead > tr > th) { font-size: 12px; }
.name-cell { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.pf-name { font-weight: 500; }
.sub { font-size: 11px; color: var(--color-slate); }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
.sources { display: flex; flex-wrap: wrap; gap: 3px; }
.source-tag { font-size: 10px; margin: 0; max-width: 100%; overflow: hidden; text-overflow: ellipsis; }
.status-cell { display: flex; flex-wrap: wrap; gap: 3px; }
.listener-tag { font-size: 10px; margin: 0; }
.pf-form :deep(.ant-form-item) { margin-bottom: 12px; }
/* 手机端映射卡片：竖向信息 + 操作按钮，避免宽表格横向滚动 */
.pf-cards { display: flex; flex-direction: column; gap: 8px; }
.pf-card { border: 1px solid var(--border-card); border-radius: 10px; padding: 10px 12px; background: var(--surface-card); min-width: 0; }
.pf-card-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.pf-card-name { display: flex; align-items: center; gap: 6px; min-width: 0; font-weight: 600; }
.pf-line { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px; margin-top: 6px; font-size: 12.5px; }
.pf-k { flex: none; color: var(--color-slate); font-size: 11px; }
.pf-card-foot { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; margin-top: 8px; padding-top: 8px; border-top: 1px dashed var(--border-card); }

@media (max-width: 900px) {
  .pf-head { flex-direction: column; gap: 8px; justify-content: flex-start; }
  /* 纵向排列后不能沿用桌面端的 flex-basis:320px，否则标题区会被拉成 320px 高的空白 */
  .pf-title-wrap { flex: 0 0 auto; }
  .pf-title { flex-wrap: wrap; }
  /* 刷新/重新同步/新增映射：三个按钮等宽铺满，触屏好点 */
  .pf-head :deep(.ant-space) { width: 100%; display: flex; flex-wrap: wrap; gap: 8px; }
  .pf-head :deep(.ant-space-item) { flex: 1 1 30%; }
  .pf-head :deep(.ant-btn) { width: 100%; }
}
</style>
