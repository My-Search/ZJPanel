<template>
  <a-modal
    :open="open" title="跨主机文件传输" :width="narrow ? '94vw' : 780" :footer="null"
    @cancel="close"
  >
    <a-alert
      type="info" show-icon
      message="文件经面板中转，目标电脑不需要公网 IP；两端 Agent 必须在线且已升级到支持传输的版本。"
    />
    <a-form layout="vertical" class="transfer-form">
      <a-row :gutter="12">
        <a-col :xs="24" :md="12">
          <a-form-item label="源主机" required>
            <a-select
              v-model:value="form.sourceHostId" :options="hostOptions" placeholder="选择在线主机"
              show-search option-filter-prop="label"
            />
          </a-form-item>
          <a-form-item label="源路径（文件或目录）" required>
            <a-input-group compact class="path-input-group">
              <a-input v-model:value="form.sourcePath" :placeholder="pathPlaceholder(sourceHost, false)" />
              <a-button
                :disabled="!supportsBrowse(sourceHost)"
                :title="supportsBrowse(sourceHost) ? '在源主机上选择文件或目录' : '源主机 Agent 版本过旧，升级后可选路径'"
                @click="pick('source')"
              >
                <FolderOpenOutlined /> 浏览
              </a-button>
            </a-input-group>
          </a-form-item>
        </a-col>
        <a-col :xs="24" :md="12">
          <a-form-item label="目标主机" required>
            <a-select
              v-model:value="form.targetHostId" :options="hostOptions" placeholder="选择在线主机"
              show-search option-filter-prop="label"
            />
          </a-form-item>
          <a-form-item label="目标路径（目录或文件）" required>
            <a-input-group compact class="path-input-group">
              <a-input v-model:value="form.targetPath" :placeholder="pathPlaceholder(targetHost, true)" />
              <a-button
                :disabled="!supportsBrowse(targetHost)"
                :title="supportsBrowse(targetHost) ? '在目标主机上选择目录或文件' : '目标主机 Agent 版本过旧，升级后可选目录'"
                @click="pick('target')"
              >
                <FolderOpenOutlined /> 浏览
              </a-button>
            </a-input-group>
          </a-form-item>
        </a-col>
      </a-row>
      <div class="form-row">
        <a-checkbox v-model:checked="form.overwrite">目标已存在时覆盖</a-checkbox>
        <a-tag v-if="form.sourceIsDir" color="blue">目录传输</a-tag>
        <span class="hint">
          目标填目录时自动使用源名称落盘；源是目录则整棵目录递归传输（符号链接跳过），
          先写同目录临时文件/暂存目录，校验 SHA256 后原子替换。
        </span>
      </div>
      <a-alert v-if="dirBlockedReason" type="warning" show-icon :message="dirBlockedReason" style="margin-bottom: 10px" />
      <a-button type="primary" :loading="starting" :disabled="!canStart" @click="start">
        <SwapOutlined /> 开始传输
      </a-button>
    </a-form>

    <!-- 路径选择：源可选文件或目录，目标既可选目录也可选文件（目录则按源名称落盘） -->
    <FileBrowserModal
      v-model:open="pickerOpen" mode="any"
      :host-id="pickerHostId" :title="pickerTitle" @picked="onPicked"
    />

    <a-card v-if="active" size="small" title="当前传输" class="active-card">
      <div class="transfer-route mono">
        {{ active.sourceName }}:{{ active.sourcePath }}
        <ArrowRightOutlined />
        {{ active.targetName }}:{{ active.targetPath }}
      </div>
      <a-progress :percent="percent" :status="progressStatus" />
      <div class="transfer-meta">
        {{ fmtBytes(active.transferred || 0) }} / {{ active.size ? fmtBytes(active.size) : '大小计算中' }}
        <template v-if="speedText"> · {{ speedText }}</template>
        · {{ statusText(active) }}
      </div>
      <a-alert v-if="active.error" type="error" show-icon :message="active.error" style="margin-top: 8px" />
      <a-button
        v-if="isRunning(active)" danger size="small" :loading="cancelling"
        style="margin-top: 8px" @click="cancel"
      >
        <StopOutlined /> 取消传输
      </a-button>
    </a-card>

    <a-card size="small" title="最近传输" class="history-card" :body-style="{ padding: '0 8px 8px' }">
      <a-table
        :data-source="history" :columns="historyCols" row-key="id" size="small"
        :pagination="{ pageSize: 6, size: 'small' }" :scroll="{ x: 620 }"
        :locale="{ emptyText: '暂无传输记录' }"
      >
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'time'">{{ fmtTime(record.createdAt) || '-' }}</template>
          <template v-else-if="column.key === 'route'">
            <div class="history-route mono">{{ routeText(record) }}</div>
          </template>
          <template v-else-if="column.key === 'size'">{{ fmtBytes(record.size || 0) }}</template>
          <template v-else-if="column.key === 'status'">
            <a-tag :color="statusColor(record.status)">{{ statusText(record) }}</a-tag>
          </template>
          <template v-else-if="column.key === 'action'">
            <a-button size="small" type="link" @click="show(record)">查看</a-button>
          </template>
        </template>
      </a-table>
    </a-card>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { ArrowRightOutlined, FolderOpenOutlined, StopOutlined, SwapOutlined } from '@ant-design/icons-vue'
import { fmtBytes, fmtTime, getQuiet, post, wsTopic } from '../api'
import FileBrowserModal from './FileBrowserModal.vue'

const props = defineProps<{ open: boolean; hosts: any[] }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'changed'): void }>()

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
let pollTimer: any = null
let unsub: (() => void) | null = null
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
  if (h.local) why = '内置本机'
  else if (!h.online) why = '离线'
  else if (!ok) why = '需升级 Agent'
  return {
    value: h.id,
    label: `${h.name || h.id}${h.osName ? ' · ' + h.osName : ''}${why ? '（' + why + '）' : ''}`,
    disabled: !ok,
  }
}))

const sourceHost = computed(() => (props.hosts || []).find(h => h.id === form.sourceHostId))
const targetHost = computed(() => (props.hosts || []).find(h => h.id === form.targetHostId))

// 目录传输时额外要求两端都有 transferdir，否则按钮直接不可用并给出原因
const dirBlockedReason = computed(() => {
  if (!form.sourceIsDir) return ''
  if (!supportsDir(sourceHost.value)) return '源主机 Agent 版本过旧，不支持目录传输，请先升级'
  if (!supportsDir(targetHost.value)) return '目标主机 Agent 版本过旧，不支持目录传输，请先升级'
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
  if (win) return target ? 'D:\\incoming\\ 或 D:\\incoming\\file.bin' : 'C:\\path\\to\\file.bin'
  return target ? '/data/incoming/ 或 /data/incoming/file.bin' : '/path/to/file.bin'
}

// ---- 路径选择器 ----
const pickerOpen = ref(false)
const pickerSide = ref<'source' | 'target'>('source')
const pickerHostId = computed(() => pickerSide.value === 'source' ? form.sourceHostId : form.targetHostId)
const pickerTitle = computed(() => pickerSide.value === 'source'
  ? '选择源文件或目录（选目录即递归传输整棵目录）'
  : '选择目标目录（也可选中文件作为完整目标路径）')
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

const isRunning = (t: any) => !!t && ['queued', 'running', 'verifying'].includes(t.status)
const statusText = (t: any) => {
  switch (t?.status) {
    case 'queued': return '排队中'
    case 'running': return '传输中'
    case 'verifying': return '校验中'
    case 'success': return '已完成'
    case 'failed': return '失败'
    case 'canceled': return '已取消'
  }
  return t?.status || '-'
}
const statusColor = (s: string) => s === 'success' ? 'green' : s === 'failed' ? 'red' : s === 'canceled' ? 'default' : 'blue'
const progressStatus = computed(() => {
  if (!active.value) return 'normal'
  if (active.value.status === 'failed') return 'exception'
  if (active.value.status === 'success') return 'success'
  return 'active'
})
const percent = computed(() => {
  const t = active.value
  if (!t || !t.size) return 0
  return Math.min(100, Math.round((t.transferred || 0) * 1000 / t.size) / 10)
})
const routeText = (t: any) => `${t.sourceName || t.sourceHostId}:${t.sourcePath} → ${t.targetName || t.targetHostId}:${t.targetPath}`
const historyCols = [
  { title: '时间', key: 'time', width: 150 },
  { title: '源 → 目标', key: 'route', ellipsis: true },
  { title: '大小', key: 'size', width: 90 },
  { title: '状态', key: 'status', width: 86 },
  { title: '操作', key: 'action', width: 66 },
]

const applyActive = (t: any) => {
  const now = Date.now()
  if (lastSample.at && t && t.transferred > lastSample.bytes) {
    const bps = (t.transferred - lastSample.bytes) / Math.max(0.2, (now - lastSample.at) / 1000)
    speedText.value = fmtBytes(bps) + '/s'
  }
  if (t && (t.transferred !== lastSample.bytes || !lastSample.at)) lastSample = { at: now, bytes: t.transferred || 0 }
  active.value = t
}

const startPolling = () => {
  stopPolling()
  pollTimer = setInterval(async () => {
    if (!active.value) { stopPolling(); return }
    if (!isRunning(active.value)) { stopPolling(); return }
    try {
      const r = await getQuiet<any>(`/api/host-transfers/${active.value.id}`)
      if (r?.transfer) {
        applyActive(r.transfer)
        if (!isRunning(r.transfer)) {
          stopPolling()
          loadHistory()
          emit('changed')
        }
      }
    } catch { /* 下一轮重试 */ }
  }, 1500)
}
const stopPolling = () => { if (pollTimer) { clearInterval(pollTimer); pollTimer = null } }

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
    message.success('传输已开始')
    startPolling()
    await loadHistory()
    emit('changed')
  } catch (e: any) {
    message.error(e?.response?.data?.error || e?.message || '启动传输失败')
  } finally { starting.value = false }
}

const cancel = async () => {
  if (!active.value) return
  cancelling.value = true
  try {
    await post(`/api/host-transfers/${active.value.id}/cancel`)
    message.success('已请求取消')
    const r = await getQuiet<any>(`/api/host-transfers/${active.value.id}`)
    if (r?.transfer) applyActive(r.transfer)
    await loadHistory()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '取消失败')
  } finally { cancelling.value = false }
}

const show = (t: any) => {
  applyActive(t)
  speedText.value = ''
  lastSample = { at: 0, bytes: t?.transferred || 0 }
  if (isRunning(t)) startPolling()
}
const close = () => emit('update:open', false)

watch(() => props.open, (v) => {
  if (v) {
    loadHistory()
    if (active.value && isRunning(active.value)) startPolling()
  } else {
    stopPolling()
  }
})

onMounted(() => {
  syncNarrow()
  mq.addEventListener('change', syncNarrow)
  unsub = wsTopic('host-transfer', (msg: any) => {
    if (!props.open) return
    const t = msg?.transfer
    if (!t) return
    if (active.value && t.id === active.value.id) applyActive(t)
    loadHistory()
    if (!isRunning(t)) emit('changed')
  })
})
onUnmounted(() => {
  mq.removeEventListener('change', syncNarrow)
  stopPolling()
  unsub?.()
})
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