<template>
  <a-modal
    :open="open" :title="t('hosts.transfer.title')" :width="narrow ? '94vw' : 780" :footer="null"
    @cancel="close"
  >
    <a-alert
      type="info" show-icon
      :message="t('hosts.transfer.alert')"
    />
    <a-form layout="vertical" class="transfer-form">
      <a-row :gutter="12">
        <a-col :xs="24" :md="12">
          <a-form-item :label="t('hosts.transfer.sourceHost')" required>
            <a-select
              v-model:value="form.sourceHostId" :options="hostOptions" :placeholder="t('hosts.transfer.selectHost')"
              show-search option-filter-prop="label"
            />
          </a-form-item>
          <a-form-item :label="t('hosts.transfer.sourcePath')" required>
            <a-input-group compact class="path-input-group">
              <a-input v-model:value="form.sourcePath" :placeholder="pathPlaceholder(sourceHost, false)" />
              <a-button
                :disabled="!supportsBrowse(sourceHost)"
                :title="supportsBrowse(sourceHost) ? t('hosts.transfer.browseSource') : t('hosts.transfer.browseSourceDisabled')"
                @click="pick('source')"
              >
                <FolderOpenOutlined /> {{ t('hosts.transfer.browse') }}
              </a-button>
            </a-input-group>
          </a-form-item>
        </a-col>
        <a-col :xs="24" :md="12">
          <a-form-item :label="t('hosts.transfer.targetHost')" required>
            <a-select
              v-model:value="form.targetHostId" :options="hostOptions" :placeholder="t('hosts.transfer.selectHost')"
              show-search option-filter-prop="label"
            />
          </a-form-item>
          <a-form-item :label="t('hosts.transfer.targetPath')" required>
            <a-input-group compact class="path-input-group">
              <a-input v-model:value="form.targetPath" :placeholder="pathPlaceholder(targetHost, true)" />
              <a-button
                :disabled="!supportsBrowse(targetHost)"
                :title="supportsBrowse(targetHost) ? t('hosts.transfer.browseTarget') : t('hosts.transfer.browseTargetDisabled')"
                @click="pick('target')"
              >
                <FolderOpenOutlined /> {{ t('hosts.transfer.browse') }}
              </a-button>
            </a-input-group>
          </a-form-item>
        </a-col>
      </a-row>
      <div class="form-row">
        <a-checkbox v-model:checked="form.overwrite">{{ t('hosts.transfer.overwrite') }}</a-checkbox>
        <a-tag v-if="form.sourceIsDir" color="blue">{{ t('hosts.transfer.dirTransfer') }}</a-tag>
        <span class="hint">
          {{ t('hosts.transfer.hint') }}
        </span>
      </div>
      <a-alert v-if="dirBlockedReason" type="warning" show-icon :message="dirBlockedReason" style="margin-bottom: 10px" />
      <a-button type="primary" :loading="starting" :disabled="!canStart" @click="start">
        <SwapOutlined /> {{ t('hosts.transfer.start') }}
      </a-button>
    </a-form>

    <!-- 路径选择：源可选文件或目录，目标既可选目录也可选文件（目录则按源名称落盘） -->
    <FileBrowserModal
      v-model:open="pickerOpen" mode="any"
      :host-id="pickerHostId" :title="pickerTitle" @picked="onPicked"
    />

    <a-card v-if="active" size="small" :title="t('hosts.transfer.current')" class="active-card">
      <div class="transfer-route mono">
        {{ active.sourceName }}:{{ active.sourcePath }}
        <ArrowRightOutlined />
        {{ active.targetName }}:{{ active.targetPath }}
      </div>
      <a-progress :percent="percent" :status="progressStatus" />
      <div class="transfer-meta">
        {{ fmtBytes(active.transferred || 0) }} / {{ active.size ? fmtBytes(active.size) : t('hosts.transfer.sizeComputing') }}
        <template v-if="speedText"> · {{ speedText }}</template>
        · {{ statusText(active) }}
      </div>
      <a-alert v-if="active.error" type="error" show-icon :message="active.error" style="margin-top: 8px" />
      <a-button
        v-if="isRunning(active)" danger size="small" :loading="cancelling"
        style="margin-top: 8px" @click="cancel"
      >
        <StopOutlined /> {{ t('hosts.transfer.cancel') }}
      </a-button>
    </a-card>

    <a-card size="small" :title="t('hosts.transfer.history')" class="history-card" :body-style="{ padding: '0 8px 8px' }">
      <a-table
        :data-source="history" :columns="historyCols" row-key="id" size="small"
        :pagination="{ pageSize: 6, size: 'small' }" :scroll="{ x: 620 }"
        :locale="{ emptyText: t('hosts.transfer.noHistory') }"
      >
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'time'">{{ fmtDateTime(record.createdAt) || '-' }}</template>
          <template v-else-if="column.key === 'route'">
            <div class="history-route mono">{{ routeText(record) }}</div>
          </template>
          <template v-else-if="column.key === 'size'">{{ fmtBytes(record.size || 0) }}</template>
          <template v-else-if="column.key === 'status'">
            <a-tag :color="statusColor(record.status)">{{ statusText(record) }}</a-tag>
          </template>
          <template v-else-if="column.key === 'action'">
            <a-button size="small" type="link" @click="show(record)">{{ t('hosts.transfer.view') }}</a-button>
          </template>
        </template>
      </a-table>
    </a-card>
  </a-modal>
</template>

<script setup lang="ts">
import { usePageVisible, usePolling } from '../composables/usePolling'
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { ArrowRightOutlined, FolderOpenOutlined, StopOutlined, SwapOutlined } from '@ant-design/icons-vue'
import { getQuiet, post, wsTopic } from '../api'
import { fmtBytes, fmtDateTime } from '../utils/format'
import FileBrowserModal from './FileBrowserModal.vue'

const props = defineProps<{ open: boolean; hosts: any[] }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'changed'): void }>()

const { t } = useI18n()

const narrow = ref(false)
const mq = window.matchMedia('(max-width: 767px)')
const syncNarrow = () => { narrow.value = mq.matches }

const form = reactive<any>({
  sourceHostId: undefined,
  targetHostId: undefined,
  sourcePath: '',
  sourceIsDir: false,
  targetPath: '',
  overwrite: false,
})
const starting = ref(false)
const cancelling = ref(false)
const active = ref<any>(null)
const history = ref<any[]>([])
const speedText = ref('')
let lastSample = { at: 0, bytes: 0 }
const pageVisible = usePageVisible()
const showing = computed(() => pageVisible.value && props.open)
let historyBusy = false

const capsOf = (h: any) => String(h?.caps || '').split(',').map(s => s.trim()).filter(Boolean)
const supportsTransfer = (h: any) => !!h && !h.local && !!h.online && capsOf(h).includes('transfer')
// 目录浏览能力（Agent 侧 fs_list）。旧 Agent 没有 browse 位，只能手填路径。
const supportsBrowse = (h: any) => !!h && !h.local && !!h.online && capsOf(h).includes('browse')
// 目录（递归）传输能力：源和目标都要有 transferdir，旧 Agent 只认单文件。
const supportsDir = (h: any) => supportsTransfer(h) && capsOf(h).includes('transferdir')

const hostOptions = computed(() => (props.hosts || []).map(h => {
  const ok = supportsTransfer(h)
  let why = ''
  if (h.local) why = t('hosts.transfer.hostBuiltIn')
  else if (!h.online) why = t('hosts.transfer.hostOffline')
  else if (!ok) why = t('hosts.transfer.hostNeedsUpgrade')
  const name = h.name || h.id
  let label = h.osName ? `${name} · ${h.osName}` : String(name)
  if (why) label = h.osName
    ? t('hosts.transfer.hostLabelWithOs', { name, os: h.osName, reason: why })
    : t('hosts.transfer.hostLabel', { name, reason: why })
  return { value: h.id, label, disabled: !ok }
}))

const sourceHost = computed(() => (props.hosts || []).find(h => h.id === form.sourceHostId))
const targetHost = computed(() => (props.hosts || []).find(h => h.id === form.targetHostId))

// 目录传输时额外要求两端都有 transferdir，否则按钮直接不可用并给出原因
const dirBlockedReason = computed(() => {
  if (!form.sourceIsDir) return ''
  if (!supportsDir(sourceHost.value)) return t('hosts.transfer.dirBlockedSource')
  if (!supportsDir(targetHost.value)) return t('hosts.transfer.dirBlockedTarget')
  return ''
})

const canStart = computed(() =>
  !starting.value && !dirBlockedReason.value &&
  !!form.sourceHostId && !!form.targetHostId && form.sourceHostId !== form.targetHostId &&
  !!String(form.sourcePath || '').trim() && !!String(form.targetPath || '').trim() &&
  supportsTransfer(sourceHost.value) && supportsTransfer(targetHost.value)
)

const pathPlaceholder = (h: any, target: boolean) => {
  const win = String(h?.os || '').toLowerCase() === 'windows' || String(h?.osArch || '').startsWith('windows')
  if (win) return target ? t('hosts.transfer.pathWinTarget') : t('hosts.transfer.pathWinSource')
  return target ? t('hosts.transfer.pathUnixTarget') : t('hosts.transfer.pathUnixSource')
}

// ---- 路径选择器 ----
const pickerOpen = ref(false)
const pickerSide = ref<'source' | 'target'>('source')
const pickerHostId = computed(() => pickerSide.value === 'source' ? form.sourceHostId : form.targetHostId)
const pickerTitle = computed(() => pickerSide.value === 'source'
  ? t('hosts.transfer.pickerSourceTitle')
  : t('hosts.transfer.pickerTargetTitle'))
const pick = (side: 'source' | 'target') => {
  pickerSide.value = side
  pickerOpen.value = true
}
const onPicked = (path: string, isDir: boolean) => {
  if (pickerSide.value === 'source') {
    form.sourcePath = path
    form.sourceIsDir = isDir
    pickedSourcePath = path
  } else {
    form.targetPath = path
  }
}
// 手改源路径后目录标记就失效了（无从得知新路径是文件还是目录），
// 交给后端按源 Agent 的 stat 结果判定；这里只负责别把旧标记带过去。
let pickedSourcePath = ''
watch(() => form.sourcePath, (v) => {
  if (v !== pickedSourcePath) form.sourceIsDir = false
})
// 换源主机后原来的「是目录」结论也不成立（另一台机器上可能是文件），同样清零。
watch(() => form.sourceHostId, () => { pickedSourcePath = ''; form.sourceIsDir = false })

const isRunning = (job: any) => !!job && ['queued', 'running', 'verifying'].includes(job.status)
const statusText = (job: any) => {
  switch (job?.status) {
    case 'queued': return t('hosts.transfer.statusQueued')
    case 'running': return t('hosts.transfer.statusRunning')
    case 'verifying': return t('hosts.transfer.statusVerifying')
    case 'success': return t('hosts.transfer.statusDone')
    case 'failed': return t('hosts.transfer.statusFailed')
    case 'canceled': return t('hosts.transfer.statusCanceled')
  }
  return job?.status || '-'
}
const statusColor = (s: string) => s === 'success' ? 'green' : s === 'failed' ? 'red' : s === 'canceled' ? 'default' : 'blue'
const progressStatus = computed(() => {
  if (!active.value) return 'normal'
  if (active.value.status === 'failed') return 'exception'
  if (active.value.status === 'success') return 'success'
  return 'active'
})
const percent = computed(() => {
  const job = active.value
  if (!job || !job.size) return 0
  return Math.min(100, Math.round((job.transferred || 0) * 1000 / job.size) / 10)
})
const routeText = (job: any) => `${job.sourceName || job.sourceHostId}:${job.sourcePath} → ${job.targetName || job.targetHostId}:${job.targetPath}`
const historyCols = computed(() => [
  { title: t('common.time'), key: 'time', width: 150 },
  { title: t('hosts.transfer.route'), key: 'route', ellipsis: true },
  { title: t('hosts.transfer.size'), key: 'size', width: 90 },
  { title: t('common.status'), key: 'status', width: 86 },
  { title: t('common.actions'), key: 'action', width: 66 },
])

const applyActive = (job: any) => {
  const now = Date.now()
  if (lastSample.at && job && job.transferred > lastSample.bytes) {
    const bps = (job.transferred - lastSample.bytes) / Math.max(0.2, (now - lastSample.at) / 1000)
    speedText.value = fmtBytes(bps) + '/s'
  }
  if (job && (job.transferred !== lastSample.bytes || !lastSample.at)) lastSample = { at: now, bytes: job.transferred || 0 }
  active.value = job
}

// 只暂停观察，不停止服务端传输。旧任务的轮询结果不能覆盖新选择或 WS 终态。
usePolling(async () => {
  const id = active.value.id
  const r = await getQuiet<any>(`/api/host-transfers/${id}`)
  if (!showing.value || !r?.transfer || active.value?.id !== id || !isRunning(active.value)) return
  applyActive(r.transfer)
  if (!isRunning(r.transfer)) {
    void loadHistory()
    emit('changed')
  }
}, 1500, { immediate: false, enabled: () => showing.value && !!active.value && isRunning(active.value) })

const loadHistory = async () => {
  if (historyBusy) return
  historyBusy = true
  try {
    const r = await getQuiet<any>('/api/host-transfers?limit=20')
    history.value = r?.transfers || []
  } catch { /* 忽略瞬时失败 */ } finally { historyBusy = false }
}

const start = async () => {
  if (!canStart.value) return
  starting.value = true
  speedText.value = ''
  lastSample = { at: 0, bytes: 0 }
  try {
    const r = await post<any>('/api/host-transfers', {
      sourceHostId: form.sourceHostId,
      targetHostId: form.targetHostId,
      sourcePath: String(form.sourcePath).trim(),
      sourceIsDir: !!form.sourceIsDir,
      targetPath: String(form.targetPath).trim(),
      overwrite: !!form.overwrite,
    })
    applyActive(r.transfer)
    message.success(t('hosts.transfer.started'))
    await loadHistory()
    emit('changed')
  } catch (e: any) {
    message.error(e?.response?.data?.error || e?.message || t('hosts.transfer.startFailed'))
  } finally { starting.value = false }
}

const cancel = async () => {
  if (!active.value) return
  cancelling.value = true
  try {
    await post(`/api/host-transfers/${active.value.id}/cancel`)
    message.success(t('hosts.transfer.cancelRequested'))
    const r = await getQuiet<any>(`/api/host-transfers/${active.value.id}`)
    if (r?.transfer) applyActive(r.transfer)
    await loadHistory()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.transfer.cancelFailed'))
  } finally { cancelling.value = false }
}

const show = (job: any) => {
  applyActive(job)
  speedText.value = ''
  lastSample = { at: 0, bytes: job?.transferred || 0 }
}
const close = () => emit('update:open', false)

watch(showing, (visible, _, cleanup) => {
  if (!visible) return
  void loadHistory()
  const unsubscribe = wsTopic('host-transfer', (msg: any) => {
    const job = msg?.transfer
    if (!showing.value || !job) return
    if (active.value && job.id === active.value.id) applyActive(job)
    const idx = history.value.findIndex(item => item.id === job.id)
    if (idx >= 0) history.value[idx] = job
    if (idx < 0 || !isRunning(job)) void loadHistory()
    if (!isRunning(job)) emit('changed')
  })
  cleanup(unsubscribe)
}, { immediate: true })

onMounted(() => {
  syncNarrow()
  mq.addEventListener('change', syncNarrow)
})
onUnmounted(() => mq.removeEventListener('change', syncNarrow))
</script>

<style scoped>
.transfer-form { margin-top: 12px; }
.path-input-group { display: flex; width: 100%; }
.path-input-group .ant-input { flex: 1; }
.form-row { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; margin-bottom: 12px; }
.form-row .hint { color: #64748b; font-size: 12px; }
.active-card { margin-top: 14px; }
.transfer-route { font-size: 12px; color: #334155; word-break: break-all; display: flex; align-items: center; gap: 6px; margin-bottom: 8px; }
.transfer-meta { font-size: 12px; color: #64748b; margin-top: 4px; }
.history-card { margin-top: 14px; }
.history-route { font-size: 12px; max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
</style>