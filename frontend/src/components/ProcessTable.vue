<template>
  <div class="proc-table">
    <div class="pt-bar">
      <a-input-search
        v-model:value="search"
        class="pt-search"
        size="small"
        allow-clear
        :placeholder="t('monitor.process.search')"
      />
      <a-space :size="8" class="pt-actions">
        <span class="pt-auto-label">{{ t('monitor.process.autoRefresh') }}</span>
        <a-switch v-model:checked="autoRefresh" size="small" />
        <a-button size="small" :loading="manualBusy" :title="t('monitor.process.refresh')" @click="load(true)">
          <template #icon><ReloadOutlined /></template>
        </a-button>
      </a-space>
    </div>

    <a-alert
      v-if="pidIsolated"
      type="warning"
      show-icon
      class="pt-alert"
      :message="t('monitor.process.containerHint')"
    />
    <a-alert v-if="errMsg" type="error" show-icon class="pt-alert" :message="errMsg" />

    <div class="pt-meta">
      <span>{{ summary }}</span>
      <span class="pt-hint">{{ t('monitor.process.coreHint') }}</span>
    </div>
    <div v-if="!netSupported" class="pt-hint pt-nethint">{{ t('monitor.process.netUnavailable') }}</div>

    <a-table
      :data-source="rows"
      :columns="columns"
      row-key="pid"
      size="small"
      :loading="loading && !rows.length"
      :pagination="false"
      :scroll="{ x: narrow ? 460 : 1120, y: 360 }"
      :locale="{ emptyText: t('monitor.process.empty') }"
      @change="onTableChange"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'name'">
          <div class="pt-name">{{ record.name || '-' }}</div>
          <div v-if="record.cmdline && record.cmdline !== record.name" class="pt-cmd" :title="record.cmdline">
            {{ record.cmdline }}
          </div>
          <!-- 窄屏：手机宽度放不下 6 列（放进去只能横向滚动、容易被当成没数据），
               改为在进程名下方紧凑展示网速与磁盘读写，所有数据一眼可读 -->
          <div v-if="narrow && hasRates(record)" class="pt-rates">
            <template v-if="netSupported">
              <span class="pt-up">↑ {{ fmtRate(record.netOut) }}</span>
              <span class="pt-down">↓ {{ fmtRate(record.netIn) }}</span>
            </template>
            <span class="pt-disk">{{ t('monitor.process.diskRead') }} {{ fmtRate(record.diskRead) }}</span>
            <span class="pt-disk">{{ t('monitor.process.diskWrite') }} {{ fmtRate(record.diskWrite) }}</span>
          </div>
        </template>
        <template v-else-if="column.key === 'cpu'">
          <span :class="{ 'pt-hot': record.cpu >= 50 }">{{ fmtCPU(record.cpu) }}</span>
        </template>
        <template v-else-if="column.key === 'mem'">
          <div class="pt-mem">{{ fmtBytes(record.rss) }}</div>
          <div class="pt-mempct">{{ (record.memPct || 0).toFixed(1) }}%</div>
        </template>
        <template v-else-if="column.key === 'net'">
          <div class="pt-io">
            <span class="pt-up">↑ {{ fmtRate(record.netOut) }}</span>
            <span class="pt-down">↓ {{ fmtRate(record.netIn) }}</span>
          </div>
        </template>
        <template v-else-if="column.key === 'disk'">
          <div class="pt-io">
            <span>{{ t('monitor.process.diskRead') }} {{ fmtRate(record.diskRead) }}</span>
            <span>{{ t('monitor.process.diskWrite') }} {{ fmtRate(record.diskWrite) }}</span>
          </div>
        </template>
        <template v-else-if="column.key === 'user'">
          {{ record.user || '-' }}
        </template>
        <template v-else-if="column.key === 'state'">
          {{ record.state || '-' }}
        </template>
        <template v-else-if="column.key === 'threads'">
          {{ record.threads || '-' }}
        </template>
        <template v-else-if="column.key === 'startedAt'">
          {{ record.startedAt ? fmtDateTime(record.startedAt) : '-' }}
        </template>
      </template>
    </a-table>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ReloadOutlined } from '@ant-design/icons-vue'
import { getQuiet, fmtBytes } from '../api'
import { fmtDateTime } from '../utils/format'

// hostId 为空 = 面板本机（/api/metrics/processes），否则走 Agent 主机。
// active 为 false 时暂停轮询（主机页切到别的 Tab / 监控页被 keep-alive 挂起）。
const props = withDefaults(
  defineProps<{ hostId?: number; active?: boolean; refreshMs?: number; os?: string }>(),
  { active: true, refreshMs: 3000 },
)

const { t } = useI18n()

const rows = ref<any[]>([])
const loading = ref(false)
const manualBusy = ref(false)
const errMsg = ref('')
const pidIsolated = ref(false)
const netSupported = ref(true)
const all = ref(0)
const total = ref(0)
const cores = ref(0)
const updatedAt = ref<number>(0)
const search = ref('')
const autoRefresh = ref(true)
const sortKey = ref<'cpu' | 'mem' | 'net' | 'disk' | 'pid' | 'name'>('cpu')
const sortOrder = ref<'ascend' | 'descend'>('descend')
const narrow = ref(window.matchMedia('(max-width: 767px)').matches)
// Windows 上 gopsutil 的 Username/NumThreads/Status 开销大或不可用，后端不采集，
// 前端也不展示这三列，避免整列都是「-」。
const isWindows = computed(() => /^windows/i.test(props.os || ''))

let timer: any = null
let searchTimer: any = null
let busy = false
let reqSeq = 0

const summary = computed(() => {
  const base = t('monitor.process.summary', {
    all: all.value,
    cores: cores.value || '-',
    time: updatedAt.value ? fmtDateTime(updatedAt.value) : '-',
  })
  if (search.value.trim()) {
    const shown = t('monitor.process.filtered', { total: total.value, shown: rows.value.length })
    return `${shown} · ${base}`
  }
  if (total.value > rows.value.length) {
    const limited = t('monitor.process.limited', { shown: rows.value.length })
    return `${limited} · ${base}`
  }
  return base
})

const orderOf = (key: string) =>
  sortKey.value === key ? (sortOrder.value === 'descend' ? 'descend' : 'ascend') : null

const columns = computed<any[]>(() => {
  const cols: any[] = [
    { title: t('monitor.process.pid'), dataIndex: 'pid', key: 'pid', width: 80, sorter: true, sortOrder: orderOf('pid') },
    { title: t('monitor.process.name'), dataIndex: 'name', key: 'name', sorter: true, sortOrder: orderOf('name'), ellipsis: true },
    { title: t('monitor.process.cpu'), dataIndex: 'cpu', key: 'cpu', width: 92, align: 'right', sorter: true, sortOrder: orderOf('cpu') },
    { title: t('monitor.process.memory'), dataIndex: 'rss', key: 'mem', width: 120, align: 'right', sorter: true, sortOrder: orderOf('mem') },
  ]
  // 窄屏：网速/磁盘读写不单独成列（手机一屏放不下 6 列），在名称单元格内联展示，
  // 数据照样看得到；按速率排序只在宽屏可用。
  if (narrow.value) return cols
  // 网速列只在采样器支持时出现（Linux inet_diag、Windows ETW 需管理员、macOS nettop）
  if (netSupported.value) {
    cols.push({ title: t('monitor.process.net'), key: 'net', width: 148, align: 'right', sorter: true, sortOrder: orderOf('net') })
  }
  cols.push({ title: t('monitor.process.disk'), key: 'disk', width: 148, align: 'right', sorter: true, sortOrder: orderOf('disk') })
  if (isWindows.value) {
    return cols.concat([
      { title: t('monitor.process.startedAt'), dataIndex: 'startedAt', key: 'startedAt', width: 150 },
    ])
  }
  return cols.concat([
    { title: t('monitor.process.user'), dataIndex: 'user', key: 'user', width: 110, ellipsis: true },
    { title: t('monitor.process.state'), dataIndex: 'state', key: 'state', width: 70 },
    { title: t('monitor.process.threads'), dataIndex: 'threads', key: 'threads', width: 76, align: 'right' },
    { title: t('monitor.process.startedAt'), dataIndex: 'startedAt', key: 'startedAt', width: 150 },
  ])
})

const fmtCPU = (v: number) => `${(v || 0).toFixed(1)}%`
// 窄屏内联速率：四项全为 0 的进程不渲染这一行，避免绝大多数空闲进程把表格撕裂。
const hasRates = (r: any) =>
  (!!netSupported.value && ((r.netIn || 0) > 0 || (r.netOut || 0) > 0)) ||
  (r.diskRead || 0) > 0 || (r.diskWrite || 0) > 0
const fmtRate = (v: number) => `${fmtBytes(v || 0)}/s`

const load = async (manual = false) => {
  if (busy && !manual) return
  if (!manual && (!props.active || document.hidden)) return
  busy = true
  const seq = ++reqSeq
  loading.value = true
  if (manual) manualBusy.value = true
  try {
    const url = props.hostId ? `/api/hosts/${props.hostId}/processes` : '/api/metrics/processes'
    const data = await getQuiet<any>(url, {
      sort: sortKey.value,
      order: sortOrder.value === 'descend' ? 'desc' : 'asc',
      limit: 200,
      q: search.value.trim() || undefined,
    })
    if (seq !== reqSeq) return // 排序/搜索切换后，旧请求的结果直接丢弃
    rows.value = data?.processes || []
    netSupported.value = data?.netSupported === true
    all.value = data?.all ?? rows.value.length
    total.value = data?.total ?? rows.value.length
    cores.value = data?.cpuCount ?? 0
    pidIsolated.value = !!data?.pidNamespaceIsolated
    updatedAt.value = data?.updatedAt ? new Date(data.updatedAt).getTime() : Date.now()
    errMsg.value = ''
  } catch (e: any) {
    if (seq !== reqSeq) return
    errMsg.value = e?.response?.data?.error || e?.message || t('monitor.process.loadFailed')
  } finally {
    if (seq === reqSeq) {
      loading.value = false
      manualBusy.value = false
    }
    busy = false
  }
}

// 排序只认服务端：取消排序（第三次点击）回到默认的 CPU 降序，避免箭头消失但顺序还在。
const onTableChange = (_page: any, _filters: any, sorter: any) => {
  const s = Array.isArray(sorter) ? sorter[0] : sorter
  let nextKey: any = s?.columnKey
  let nextOrder: 'ascend' | 'descend' = s?.order || 'descend'
  if (!s?.order) {
    nextKey = 'cpu'
    nextOrder = 'descend'
  }
  if (!['cpu', 'mem', 'net', 'disk', 'pid', 'name'].includes(nextKey)) nextKey = 'cpu'
  if (nextKey === sortKey.value && nextOrder === sortOrder.value) return
  sortKey.value = nextKey
  sortOrder.value = nextOrder
  load(true)
}

watch(search, () => {
  clearTimeout(searchTimer)
  searchTimer = setTimeout(() => load(true), 300)
})

watch(
  () => props.active,
  (v) => { if (v) load() },
)

watch(
  () => props.hostId,
  () => {
    rows.value = []
    all.value = total.value = 0
    netSupported.value = true
    errMsg.value = ''
    if (props.active) load(true)
  },
)

const startTimer = () => {
  clearInterval(timer)
  timer = setInterval(() => {
    if (autoRefresh.value) load()
  }, props.refreshMs)
}

const onResize = () => { narrow.value = window.matchMedia('(max-width: 767px)').matches }

onMounted(() => {
  window.addEventListener('resize', onResize)
  load(true)
  startTimer()
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', onResize)
  clearInterval(timer)
  clearTimeout(searchTimer)
})
</script>

<style scoped>
.proc-table { font-variant-numeric: tabular-nums; }
.pt-bar { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.pt-search { max-width: 320px; flex: 1 1 220px; }
.pt-actions { flex: 0 0 auto; }
.pt-auto-label { font-size: 12px; color: var(--ant-color-text-secondary, #8c8c8c); }
.pt-alert { margin-top: 8px; }
.pt-meta { display: flex; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin: 8px 2px; font-size: 12px; color: var(--ant-color-text-secondary, #8c8c8c); }
.pt-hint { opacity: 0.75; }
.pt-name { font-weight: 500; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pt-cmd { font-size: 11px; color: var(--ant-color-text-tertiary, #999); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pt-hot { color: #ef4444; }
.pt-io { display: flex; flex-direction: column; line-height: 1.2; font-size: 12px; }
.pt-rates { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-top: 2px; font-size: 11px; line-height: 1.35; color: var(--ant-color-text-tertiary, #999); }
.pt-rates .pt-up, .pt-rates .pt-down { font-variant-numeric: tabular-nums; }
.pt-disk { color: var(--ant-color-text-tertiary, #999); }
.pt-up { color: #10b981; }
.pt-down { color: #3b82f6; }
.pt-nethint { margin: -4px 2px 8px; font-size: 11px; }
.pt-mem { line-height: 1.15; }
.pt-mempct { font-size: 11px; color: var(--ant-color-text-tertiary, #999); }
</style>