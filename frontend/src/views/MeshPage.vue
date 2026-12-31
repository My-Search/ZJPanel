<template>
  <div ref="pageRef" class="mesh-page" :class="{ embedded: props.embedded }">
    <!-- 概览 -->
    <a-card size="small" class="overview">
      <div class="ov-head">
        <div class="ov-title">
          <ApartmentOutlined class="ov-icon" />
          <div>
            <div class="ov-name">zj-mesh-net</div>
            <div class="ov-desc">
              {{ t('mesh.page.ovDesc') }}
              <template v-if="tunnelUpCount">
                {{ t('mesh.page.ovTunnelOnPrefix') }}
                <b>{{ t('mesh.page.pingThrough') }}</b>
                {{ t('mesh.page.ovTunnelOnSuffix', { ip: firstTunnelIP }) }}
              </template>
              <template v-else>
                {{ t('mesh.page.ovTunnelOff') }}
              </template>
            </div>
          </div>
        </div>
        <a-space wrap>
          <a-button size="small" :loading="loading" @click="load">{{ t('common.refresh') }}</a-button>
          <a-button size="small" :loading="syncing" @click="resync">{{ t('mesh.page.resync') }}</a-button>
          <a-button size="small" type="primary" @click="openCreate">
            <PlusOutlined /> {{ t('mesh.page.createRule') }}
          </a-button>
        </a-space>
      </div>

      <div class="stats">
        <div class="stat">
          <div class="k">{{ t('mesh.page.statCidr') }}</div>
          <div class="v mono">{{ view.cidr || '10.10.0.0/24' }}</div>
        </div>
        <div class="stat">
          <div class="k">{{ t('mesh.page.statOnline') }}</div>
          <div class="v">{{ view.stats?.onlineNodes ?? 0 }} / {{ view.stats?.totalNodes ?? 0 }}</div>
        </div>
        <div class="stat">
          <div class="k">{{ t('mesh.page.statTunnelReady') }}</div>
          <div class="v">
            {{ tunnelUpCount }} / {{ tunnelWantCount }}
            <span v-if="tunnelWantCount" class="stat-sub-inline">
              {{ tunnelUpCount === tunnelWantCount ? t('mesh.page.tunnelAllConnected') : t('mesh.page.tunnelPartial') }}
            </span>
          </div>
        </div>
        <div class="stat">
          <div class="k">{{ t('mesh.page.statTunnelTraffic') }}</div>
          <div class="v mono" :title="`↓ ${fmtBytes(view.stats?.tunnelRx || 0)} · ↑ ${fmtBytes(view.stats?.tunnelTx || 0)}`">
            ↓{{ fmtBytes(view.stats?.tunnelRx || 0) }} ↑{{ fmtBytes(view.stats?.tunnelTx || 0) }}
          </div>
        </div>
        <div class="stat">
          <div class="k">{{ t('mesh.page.statActiveRules') }}</div>
          <div class="v">{{ view.stats?.activeRules ?? 0 }} / {{ view.stats?.totalRules ?? 0 }}</div>
        </div>
        <div class="stat">
          <div class="k">{{ t('mesh.page.statForwardTraffic') }}</div>
          <div class="v mono" :title="`↓ ${fmtBytes(view.stats?.bytesIn || 0)} · ↑ ${fmtBytes(view.stats?.bytesOut || 0)}`">
            ↓{{ fmtBytes(view.stats?.bytesIn || 0) }} ↑{{ fmtBytes(view.stats?.bytesOut || 0) }}
          </div>
        </div>
      </div>
    </a-card>

    <!-- 拓扑：隧道开关就在节点卡片上，转发规则可以直接拖线新建 -->
    <a-card size="small" class="topo-card">
      <template #title>
        <span class="card-title"><ShareAltOutlined /> {{ t('mesh.page.topoTitle') }}</span>
        <span class="legend">
          <span class="lg"><i class="line tunnel up" />{{ t('mesh.page.legendTunnel') }}</span>
          <span class="lg"><i class="line forward" />{{ t('mesh.page.legendForward') }}</span>
          <span class="lg"><i class="line forward off" />{{ t('mesh.page.legendStopped') }}</span>
          <span class="lg hint">{{ t('mesh.page.legendHint') }}</span>
        </span>
      </template>
      <MeshTopology
        :nodes="view.nodes || []" :rules="view.rules || []" :narrow="narrow" :busy-id="tunnelBusy"
        @select-rule="highlightRule"
        @edit-rule="openEditById"
        @toggle-tunnel="toggleTunnelById"
        @toggle-rule="toggleRuleById"
        @connect="connectNodes"
      />
    </a-card>

    <!-- 规则表 -->
    <a-card size="small" class="rules-card">
      <template #title>
        <span class="card-title"><SwapOutlined /> {{ t('mesh.page.rulesTitle') }}</span>
        <a-tag v-if="view.rules?.length" color="green">{{ t('mesh.page.rulesEnabled', { n: view.stats?.activeRules ?? 0 }) }}</a-tag>
      </template>

      <a-table
        v-if="!narrow"
        :data-source="view.rules || []" :columns="columns" row-key="id" size="small"
        :pagination="false" :loading="loading" :scroll="{ x: props.embedded ? 950 : 1170 }"
        :row-class-name="rowClass"
      >
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'name'">
            <div class="name-cell">
              <span class="rname">{{ record.name || t('mesh.page.ruleFallback', { id: record.id }) }}</span>
              <a-tag v-if="!record.enabled" color="default">{{ t('mesh.status.disabled') }}</a-tag>
            </div>
          </template>
          <template v-else-if="column.key === 'src'">
            <div class="host-cell">
              <span class="hname">{{ record.srcHostName }}</span>
              <span class="mono sub">{{ record.srcMeshIp || '—' }} · :{{ record.listenPort }}</span>
            </div>
          </template>
          <template v-else-if="column.key === 'path'">
            <span class="mono path">{{ record.srcMeshIp || '—' }} → {{ record.dstMeshIp || '—' }}</span>
          </template>
          <template v-else-if="column.key === 'dst'">
            <div class="host-cell">
              <span class="hname">{{ record.dstHostName }}</span>
              <span class="mono sub">{{ record.dstAddr }}:{{ record.dstPort }}</span>
            </div>
          </template>
          <template v-else-if="column.key === 'protocol'">
            <a-tag>{{ (record.protocol || 'tcp').toUpperCase() }}</a-tag>
          </template>
          <template v-else-if="column.key === 'status'">
            <a-tag :color="statusColor(record.status)">{{ statusLabel(record.status) }}</a-tag>
          </template>
          <template v-else-if="column.key === 'latency'">
            <span class="mono rtt" :title="t('mesh.page.rttHint')">
              {{ record.latencyUs ? '≈ ' + fmtRtt(record.latencyUs) : '—' }}
            </span>
          </template>
          <template v-else-if="column.key === 'traffic'">
            <div class="mono">{{ t('mesh.page.connCount', { n: record.activeConns || 0 }) }}</div>
            <div class="sub">↓ {{ fmtBytes(record.bytesIn || 0) }} · ↑ {{ fmtBytes(record.bytesOut || 0) }}</div>
          </template>
          <template v-else-if="column.key === 'actions'">
            <a-space size="small" wrap>
              <a-button size="small" type="link" @click="openEdit(record)">{{ t('common.edit') }}</a-button>
              <a-popconfirm
                :title="record.enabled ? t('mesh.confirm.stop') : t('mesh.confirm.start')"
                :ok-text="t('common.confirm')" :cancel-text="t('common.cancel')" @confirm="toggle(record)"
              >
                <a-button size="small" type="link">{{ record.enabled ? t('mesh.action.stop') : t('common.enable') }}</a-button>
              </a-popconfirm>
              <a-popconfirm :title="t('mesh.confirm.delete')" :ok-text="t('common.delete')" :cancel-text="t('common.cancel')" @confirm="remove(record)">
                <a-button size="small" type="link" danger>{{ t('common.delete') }}</a-button>
              </a-popconfirm>
            </a-space>
          </template>
        </template>
      </a-table>

      <!-- 窄屏卡片 -->
      <div v-else class="rule-cards">
        <div v-for="r in view.rules || []" :key="r.id" class="rule-card" :class="{ hot: hotRuleId === r.id }">
          <div class="rc-head">
            <span class="rname">{{ r.name || t('mesh.page.ruleFallback', { id: r.id }) }}</span>
            <a-tag :color="statusColor(r.status)">{{ statusLabel(r.status) }}</a-tag>
          </div>
          <div class="rc-line">
            <span class="mono">{{ r.srcHostName }} :{{ r.listenPort }}</span>
            <span class="arrow">→</span>
            <span class="mono">{{ r.dstHostName }} {{ r.dstAddr }}:{{ r.dstPort }}</span>
          </div>
          <div class="rc-meta">
            <a-tag>{{ (r.protocol || 'tcp').toUpperCase() }}</a-tag>
            <span v-if="r.latencyUs" class="sub">{{ t('mesh.page.relayRtt', { rtt: fmtRtt(r.latencyUs) }) }}</span>
            <span class="sub">{{ t('mesh.page.connCount', { n: r.activeConns || 0 }) }} · ↓ {{ fmtBytes(r.bytesIn || 0) }} · ↑ {{ fmtBytes(r.bytesOut || 0) }}</span>
          </div>
          <div class="rc-actions">
            <a-button size="small" @click="openEdit(r)">{{ t('common.edit') }}</a-button>
            <a-button size="small" @click="toggle(r)">{{ r.enabled ? t('mesh.action.stop') : t('common.enable') }}</a-button>
            <a-popconfirm :title="t('mesh.confirm.delete')" :ok-text="t('common.delete')" :cancel-text="t('common.cancel')" @confirm="remove(r)">
              <a-button size="small" danger>{{ t('common.delete') }}</a-button>
            </a-popconfirm>
          </div>
        </div>
        <a-empty v-if="!view.rules?.length" :description="t('mesh.page.emptyRules')" />
      </div>
    </a-card>

    <MeshForwardModal
      v-model:open="modalOpen" :hosts="hosts" :rule="editingRule"
      :preset-src-id="presetSrc" :preset-dst-id="presetDst"
      @saved="load"
    />
  </div>
</template>

<script setup lang="ts">
import type { Host } from '../api/resources'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { usePageVisible } from '../composables/usePolling'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import {
  ApartmentOutlined, PlusOutlined, ShareAltOutlined, SwapOutlined,
} from '@ant-design/icons-vue'
import MeshTopology from '../components/MeshTopology.vue'
import MeshForwardModal from '../components/MeshForwardModal.vue'
import { del, fmtBytes, getQuiet, post, wsTopic } from '../api'
import { fmtRtt } from '../utils/rtt'

const props = defineProps<{ active?: boolean; embedded?: boolean }>()
const { t } = useI18n()

const view = ref<any>({ nodes: [], rules: [], stats: {} })
const hosts = ref<Host[]>([])
const loading = ref(false)
const syncing = ref(false)
const modalOpen = ref(false)
const editingRule = ref<any | null>(null)
// 拓扑拖线时把两端带进弹窗，省掉再选两次主机。
const presetSrc = ref<number | null>(null)
const presetDst = ref<number | null>(null)
const hotRuleId = ref<number | null>(null)

// 嵌入主机页右栏后，窗口宽度不代表可用宽度：按自身容器宽度决定表格/卡片降级。
const pageRef = ref<HTMLElement | null>(null)
const narrow = ref(false)
let ro: ResizeObserver | null = null
const measureNarrow = () => {
  const w = pageRef.value?.clientWidth || window.innerWidth
  narrow.value = w < 860
}

// 嵌入主机页右栏时可用宽度更小：收窄列宽并取消固定列，避免横向滚动条压住内容。
const columns = computed(() => {
  const compact = props.embedded
  return [
    { title: t('mesh.page.colName'), key: 'name', width: compact ? 150 : 190 },
    { title: t('mesh.page.colSrc'), key: 'src', width: compact ? 150 : 190 },
    { title: t('mesh.page.colPath'), key: 'path', width: compact ? 140 : 190 },
    { title: t('mesh.page.colDst'), key: 'dst', width: compact ? 160 : 200 },
    { title: t('mesh.page.colProtocol'), key: 'protocol', width: 70 },
    { title: t('common.status'), key: 'status', width: 90 },
    { title: t('mesh.page.colLatency'), key: 'latency', width: compact ? 88 : 100 },
    { title: t('mesh.page.colTraffic'), key: 'traffic', width: compact ? 120 : 150 },
    { title: t('common.actions'), key: 'actions', width: compact ? 150 : 170, ...(compact ? {} : { fixed: 'right' as const }) },
  ]
})

const statusColor = (s: string) => ({
  active: 'green', partial: 'orange', failed: 'red', disabled: 'default',
  agent_offline: 'default', agent_too_old: 'orange', pending: 'blue', sync_required: 'orange',
} as Record<string, string>)[s] || 'default'

const STATUS_LABELS = computed<Record<string, string>>(() => ({
  active: t('mesh.status.active'),
  partial: t('mesh.status.partial'),
  failed: t('common.failed'),
  disabled: t('mesh.status.disabled'),
  agent_offline: t('mesh.status.agentOffline'),
  agent_too_old: t('mesh.status.agentTooOld'),
  pending: t('mesh.status.pending'),
  sync_required: t('mesh.status.syncRequired'),
}))
const statusLabel = (s: string) => STATUS_LABELS.value[s] || s || t('common.unknown')

// ===== 三层隧道 =====
const tunnelBusy = ref<number | null>(null)

const tunnelUpCount = computed(() => (view.value.nodes || []).filter((n: any) => n.tunnelStatus === 'up').length)
// 期望开启的数量：以 enabled 为准，但实际已在跑的也算（避免短暂不一致时 0/0）。
const tunnelWantCount = computed(() => (view.value.nodes || []).filter(
  (n: any) => !n.local && (n.tunnelEnabled || n.tunnelStatus === 'up'),
).length)
const firstTunnelIP = computed(() => (view.value.nodes || []).find((n: any) => n.tunnelStatus === 'up')?.meshIp || '')

const toggleTunnelById = async (id: number, enabled: boolean) => {
  tunnelBusy.value = id
  try {
    await post(`/api/mesh/tunnel/${id}/${enabled ? 'enable' : 'disable'}`)
    message.success(enabled ? t('mesh.page.msgTunnelOn') : t('mesh.page.msgTunnelOff'))
    // Agent 建链/拆链需要几秒，稍后再拉一次状态。
    setTimeout(load, 2500)
    setTimeout(load, 6000)
  } catch (e: any) {
    message.error(e?.response?.data?.error || (enabled ? t('mesh.page.msgTunnelOnFailed') : t('mesh.page.msgTunnelOffFailed')))
  } finally {
    tunnelBusy.value = null
  }
}

const rowClass = (r: any) => (hotRuleId.value === r.id ? 'row-hot' : '')

const load = async () => {
  loading.value = true
  try {
    const [v, h] = await Promise.all([
      getQuiet('/api/mesh'),
      getQuiet<Host[] | { hosts: Host[] }>('/api/hosts'),
    ])
    if (v) view.value = v
    if (h) hosts.value = Array.isArray(h) ? h : h.hosts || []
  } finally {
    loading.value = false
  }
}

const resync = async () => {
  syncing.value = true
  try {
    await post('/api/mesh/sync')
    message.success(t('mesh.page.msgResynced'))
    await load()
  } catch { /* 拦截器已提示 */ } finally {
    syncing.value = false
  }
}

const openCreate = () => { editingRule.value = null; presetSrc.value = null; presetDst.value = null; modalOpen.value = true }
const openEdit = (r: any) => { editingRule.value = r; presetSrc.value = null; presetDst.value = null; modalOpen.value = true }
const openEditById = (id: number) => {
  const r = (view.value.rules || []).find((x: any) => x.id === id)
  if (r) openEdit(r)
}

// 拓扑上拖一条线（入口 → 目标）就在这两台之间配置转发：
// 已经有同向规则时直接打开编辑，避免重复建同样一条。
const connectNodes = (srcId: number, dstId: number) => {
  const exists = (view.value.rules || []).find((r: any) => r.srcHostId === srcId && r.dstHostId === dstId)
  if (exists) {
    message.info(t('mesh.page.msgRuleExists'))
    openEdit(exists)
    return
  }
  editingRule.value = null
  presetSrc.value = srcId
  presetDst.value = dstId
  modalOpen.value = true
}

const toggle = async (r: any) => {
  try {
    await post(`/api/mesh/rules/${r.id}/toggle?srcHostId=${r.srcHostId}`)
    message.success(r.enabled ? t('mesh.page.msgStopped') : t('mesh.page.msgStarted'))
    await load()
  } catch { /* 拦截器已提示 */ }
}

// 拓扑标签上的电源图标：只带规则 ID，回表里找完整规则再走同一条 toggle 链路。
const toggleRuleById = (id: number) => {
  const r = (view.value.rules || []).find((x: any) => x.id === id)
  if (r) toggle(r)
}

const remove = async (r: any) => {
  try {
    await del(`/api/mesh/rules/${r.id}?srcHostId=${r.srcHostId}`)
    message.success(t('mesh.page.msgDeleted'))
    await load()
  } catch { /* 拦截器已提示 */ }
}

const highlightRule = (id: number) => {
  hotRuleId.value = id
  setTimeout(() => { hotRuleId.value = null }, 1600)
}

let unsub: (() => void) | null = null
let started = false
// host-event 在 Agent 上下线/端口转发事件时会连发多条；组网总览本身又要为每台
// 在线主机查一次 portfwd_status，逐条事件都触发 load() 会造成请求风暴。
// 这里做 800ms 合并：一串事件只刷新一次。
let eventTimer: any = null
const scheduleLoad = () => {
  if (eventTimer) return
  eventTimer = setTimeout(() => { eventTimer = null; load() }, 800)
}

// RTT 每 10s 由 Agent 的 tick/pong 更新一次，但不会发 host-event（否则会自激刷新）。
// 组网页单独轻量拉一次总览，只更新数据，不显示整页 loading。
let rttTimer: any = null
let rttBusy = false
const refreshRtt = async () => {
  if (loading.value || rttBusy || !started) return
  rttBusy = true
  try {
    const v = await getQuiet('/api/mesh')
    if (started && v && !loading.value) view.value = v
  } catch { /* 静默失败，保留上一帧 */ }
  finally { rttBusy = false }
}

const start = () => {
  if (started) return
  started = true
  load()
  // 主机上下线 / 规则状态变化时刷新（端口转发没有独立 topic，复用 host-event）。
  unsub = wsTopic('host-event', () => { scheduleLoad() })
  rttTimer = setInterval(refreshRtt, 10000)
}
const stop = () => {
  started = false
  unsub?.()
  unsub = null
  if (eventTimer) { clearTimeout(eventTimer); eventTimer = null }
  if (rttTimer) { clearInterval(rttTimer); rttTimer = null }
}

// 嵌入主机页时按 active 懒加载：未进入组网视图不请求、不订阅。
const pageVisible = usePageVisible()
watch(() => pageVisible.value && props.active !== false, active => {
  if (active) start()
  else stop()
}, { immediate: true })

onMounted(() => {
  measureNarrow()
  ro = new ResizeObserver(measureNarrow)
  if (pageRef.value) ro.observe(pageRef.value)
})

onBeforeUnmount(() => {
  ro?.disconnect()
  stop()
})
</script>

<style scoped>
.mesh-page { display: flex; flex-direction: column; gap: 12px; }
.mesh-page.embedded { gap: 10px; }
.mesh-page.embedded .overview { border: none; box-shadow: none; }
.mesh-page.embedded .overview :deep(.ant-card-body) { padding: 0 0 4px; }

.overview :deep(.ant-card-body) { padding: 14px 16px; }
.ov-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; flex-wrap: wrap; }
.ov-title { display: flex; gap: 10px; align-items: flex-start; }
.ov-icon { font-size: 22px; color: var(--color-corporate-blue); margin-top: 2px; }
.ov-name { font-size: 16px; font-weight: 700; color: var(--color-ink); }
.ov-desc { margin-top: 3px; max-width: 720px; font-size: 12px; line-height: 1.6; color: var(--color-slate); }

.stats { margin-top: 14px; display: grid; grid-template-columns: repeat(6, minmax(0, 1fr)); gap: 10px; }
.stat {
  padding: 8px 12px; border: 1px solid var(--border-card); border-radius: 8px;
  background: var(--surface-canvas);
}
.stat .k { font-size: 11px; color: var(--color-slate); white-space: nowrap; }
.stat .v { margin-top: 2px; font-size: 15px; font-weight: 600; color: var(--color-ink); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.stat .v.mono { font-size: 12.5px; }
.stat-sub-inline { margin-left: 6px; font-size: 11px; font-weight: 400; color: var(--color-slate); }

/* 隧道状态圆点已并入拓扑节点卡片，这里只保留统计卡与人话说明 */
.card-title { display: inline-flex; align-items: center; gap: 6px; font-size: 13px; font-weight: 600; }
.legend { margin-left: 12px; display: inline-flex; gap: 12px; font-size: 11px; color: var(--color-slate); font-weight: 400; }
.lg { display: inline-flex; align-items: center; gap: 4px; }
.lg.hint { color: var(--color-corporate-blue); }
.line { display: inline-block; width: 18px; height: 0; border-top: 2px dashed; }
.line.tunnel { border-color: var(--color-confirm-green); opacity: 0.35; }
.line.tunnel.up { opacity: 0.95; border-top-width: 2.5px; }
.line.forward { border-color: var(--color-action-blue); }
.line.forward.off { border-color: #94a3b8; opacity: 0.7; }

.topo-card :deep(.ant-card-body) { padding: 12px; }
.rules-card :deep(.ant-card-body) { padding: 12px 16px 4px; }

.name-cell { display: flex; align-items: center; gap: 6px; }
.rname { font-weight: 500; color: var(--color-ink); }
.host-cell { display: flex; flex-direction: column; }
.hname { font-weight: 500; color: var(--color-ink); }
.mono { font-family: var(--font-sans); font-variant-numeric: tabular-nums; }
.sub { font-size: 11px; color: var(--color-slate); }
.path { font-size: 12px; color: var(--color-corporate-blue); }
.rtt { color: #b45309; font-weight: 600; }
.row-hot :deep(td) { background: var(--bg-selected) !important; }

.rule-cards { display: flex; flex-direction: column; gap: 10px; }
.rule-card {
  border: 1px solid var(--border-card); border-radius: 10px; padding: 10px 12px;
  background: var(--surface-card); transition: border-color var(--motion-fast);
}
.rule-card.hot { border-color: var(--color-action-blue); background: var(--bg-selected); }
.rc-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.rc-line { margin-top: 6px; display: flex; align-items: center; gap: 6px; flex-wrap: wrap; font-size: 12px; color: var(--color-ink); }
.rc-line .arrow { color: var(--color-slate); }
.rc-meta { margin-top: 6px; display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.rc-actions { margin-top: 8px; display: flex; gap: 8px; }

@media (max-width: 1200px) {
  .stats { grid-template-columns: repeat(3, minmax(0, 1fr)); }
}
@media (max-width: 767px) {
  .stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .legend { display: none; }
}
/* 嵌入主机页右栏时列数收敛：6 张卡片在窄栏里会挤成一行一个字 */
.mesh-page.embedded .stats { grid-template-columns: repeat(3, minmax(0, 1fr)); }
@media (max-width: 1180px) {
  .mesh-page.embedded .stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
