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
              跨主机端口转发的逻辑覆盖网：两端 Agent 都出站连面板，经面板中继互通，不需要公网入站。
              虚拟 IP 只是面板内的目标标识，<b>没有 TUN 网卡、不注入路由，宿主机上 ping 不通</b>，
              请用下面的转发规则访问目标服务。
            </div>
          </div>
        </div>
        <a-space wrap>
          <a-button size="small" :loading="loading" @click="load">刷新</a-button>
          <a-button size="small" :loading="syncing" @click="resync">重新同步</a-button>
          <a-button size="small" type="primary" @click="openCreate">
            <PlusOutlined /> 新建跨主机转发
          </a-button>
        </a-space>
      </div>

      <div class="stats">
        <div class="stat">
          <div class="k">组网网段</div>
          <div class="v mono">{{ view.cidr || '10.10.0.0/24' }}</div>
        </div>
        <div class="stat">
          <div class="k">在线节点</div>
          <div class="v">{{ view.stats?.onlineNodes ?? 0 }} / {{ view.stats?.totalNodes ?? 0 }}</div>
        </div>
        <div class="stat">
          <div class="k">活跃转发</div>
          <div class="v">{{ view.stats?.activeRules ?? 0 }} / {{ view.stats?.totalRules ?? 0 }}</div>
        </div>
        <div class="stat">
          <div class="k">当前连接</div>
          <div class="v">{{ view.stats?.activeConns ?? 0 }}</div>
        </div>
        <div class="stat">
          <div class="k">中继流量</div>
          <div class="v mono">↓ {{ fmtBytes(view.stats?.bytesIn || 0) }} · ↑ {{ fmtBytes(view.stats?.bytesOut || 0) }}</div>
        </div>
      </div>
    </a-card>

    <!-- 拓扑 -->
    <a-card size="small" class="topo-card">
      <template #title>
        <span class="card-title"><ShareAltOutlined /> 可视化组网拓扑</span>
        <span class="legend">
          <span class="lg"><i class="line tunnel" />加密隧道</span>
          <span class="lg"><i class="line forward" />跨主机转发</span>
        </span>
      </template>
      <MeshTopology :nodes="view.nodes || []" :rules="view.rules || []" :narrow="narrow" @select-rule="highlightRule" />
    </a-card>

    <!-- 规则表 -->
    <a-card size="small" class="rules-card">
      <template #title>
        <span class="card-title"><SwapOutlined /> 跨主机转发规则</span>
        <a-tag v-if="view.rules?.length" color="green">已启用 {{ view.stats?.activeRules ?? 0 }}</a-tag>
      </template>

      <a-table
        v-if="!narrow"
        :data-source="view.rules || []" :columns="columns" row-key="id" size="small"
        :pagination="false" :loading="loading" :scroll="{ x: props.embedded ? 860 : 1080 }"
        :row-class-name="rowClass"
      >
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'name'">
            <div class="name-cell">
              <span class="rname">{{ record.name || `规则 #${record.id}` }}</span>
              <a-tag v-if="!record.enabled" color="default">已停用</a-tag>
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
          <template v-else-if="column.key === 'traffic'">
            <div class="mono">{{ record.activeConns || 0 }} 连接</div>
            <div class="sub">↓ {{ fmtBytes(record.bytesIn || 0) }} · ↑ {{ fmtBytes(record.bytesOut || 0) }}</div>
          </template>
          <template v-else-if="column.key === 'actions'">
            <a-space size="small" wrap>
              <a-button size="small" type="link" @click="openEdit(record)">编辑</a-button>
              <a-popconfirm
                :title="record.enabled ? '停用后入口监听立即断开，确认？' : '启用后立即开始监听，确认？'"
                ok-text="确认" cancel-text="取消" @confirm="toggle(record)"
              >
                <a-button size="small" type="link">{{ record.enabled ? '停用' : '启用' }}</a-button>
              </a-popconfirm>
              <a-popconfirm title="删除后不可恢复，确认？" ok-text="删除" cancel-text="取消" @confirm="remove(record)">
                <a-button size="small" type="link" danger>删除</a-button>
              </a-popconfirm>
            </a-space>
          </template>
        </template>
      </a-table>

      <!-- 窄屏卡片 -->
      <div v-else class="rule-cards">
        <div v-for="r in view.rules || []" :key="r.id" class="rule-card" :class="{ hot: hotRuleId === r.id }">
          <div class="rc-head">
            <span class="rname">{{ r.name || `规则 #${r.id}` }}</span>
            <a-tag :color="statusColor(r.status)">{{ statusLabel(r.status) }}</a-tag>
          </div>
          <div class="rc-line">
            <span class="mono">{{ r.srcHostName }} :{{ r.listenPort }}</span>
            <span class="arrow">→</span>
            <span class="mono">{{ r.dstHostName }} {{ r.dstAddr }}:{{ r.dstPort }}</span>
          </div>
          <div class="rc-meta">
            <a-tag>{{ (r.protocol || 'tcp').toUpperCase() }}</a-tag>
            <span class="sub">{{ r.activeConns || 0 }} 连接 · ↓ {{ fmtBytes(r.bytesIn || 0) }} · ↑ {{ fmtBytes(r.bytesOut || 0) }}</span>
          </div>
          <div class="rc-actions">
            <a-button size="small" @click="openEdit(r)">编辑</a-button>
            <a-button size="small" @click="toggle(r)">{{ r.enabled ? '停用' : '启用' }}</a-button>
            <a-popconfirm title="删除后不可恢复，确认？" ok-text="删除" cancel-text="取消" @confirm="remove(r)">
              <a-button size="small" danger>删除</a-button>
            </a-popconfirm>
          </div>
        </div>
        <a-empty v-if="!view.rules?.length" description="暂无跨主机转发规则" />
      </div>
    </a-card>

    <MeshForwardModal
      v-model:open="modalOpen" :hosts="hosts" :rule="editingRule"
      @saved="load"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import {
  ApartmentOutlined, PlusOutlined, ShareAltOutlined, SwapOutlined,
} from '@ant-design/icons-vue'
import MeshTopology from '../components/MeshTopology.vue'
import MeshForwardModal from '../components/MeshForwardModal.vue'
import { del, fmtBytes, getQuiet, post, wsTopic } from '../api'

const props = defineProps<{ active?: boolean; embedded?: boolean }>()

const view = ref<any>({ nodes: [], rules: [], stats: {} })
const hosts = ref<any[]>([])
const loading = ref(false)
const syncing = ref(false)
const modalOpen = ref(false)
const editingRule = ref<any | null>(null)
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
    { title: '规则名称', key: 'name', width: compact ? 150 : 190 },
    { title: '入口主机与监听端口', key: 'src', width: compact ? 150 : 190 },
    { title: '虚拟 IP 路由', key: 'path', width: compact ? 140 : 190 },
    { title: '目标主机与本地端口', key: 'dst', width: compact ? 160 : 200 },
    { title: '协议', key: 'protocol', width: 70 },
    { title: '状态', key: 'status', width: 90 },
    { title: '连接 / 流量', key: 'traffic', width: compact ? 120 : 150 },
    { title: '操作', key: 'actions', width: compact ? 150 : 170, ...(compact ? {} : { fixed: 'right' as const }) },
  ]
})

const statusColor = (s: string) => ({
  active: 'green', partial: 'orange', failed: 'red', disabled: 'default',
  agent_offline: 'default', agent_too_old: 'orange', pending: 'blue', sync_required: 'orange',
} as Record<string, string>)[s] || 'default'

const statusLabel = (s: string) => ({
  active: '运行中', partial: '部分生效', failed: '失败', disabled: '已停用',
  agent_offline: '目标离线', agent_too_old: 'Agent 过旧', pending: '待生效', sync_required: '待同步',
} as Record<string, string>)[s] || s || '未知'

const rowClass = (r: any) => (hotRuleId.value === r.id ? 'row-hot' : '')

const load = async () => {
  loading.value = true
  try {
    const [v, h] = await Promise.all([
      getQuiet('/api/mesh'),
      getQuiet('/api/hosts'),
    ])
    if (v) view.value = v
    if (h) hosts.value = h.hosts || h || []
  } finally {
    loading.value = false
  }
}

const resync = async () => {
  syncing.value = true
  try {
    await post('/api/mesh/sync')
    message.success('已让所有主机重新对账组网规则')
    await load()
  } catch { /* 拦截器已提示 */ } finally {
    syncing.value = false
  }
}

const openCreate = () => { editingRule.value = null; modalOpen.value = true }
const openEdit = (r: any) => { editingRule.value = r; modalOpen.value = true }

const toggle = async (r: any) => {
  try {
    await post(`/api/mesh/rules/${r.id}/toggle?srcHostId=${r.srcHostId}`)
    message.success(r.enabled ? '已停用' : '已启用')
    await load()
  } catch { /* 拦截器已提示 */ }
}

const remove = async (r: any) => {
  try {
    await del(`/api/mesh/rules/${r.id}?srcHostId=${r.srcHostId}`)
    message.success('已删除规则')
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

const start = () => {
  if (started) return
  started = true
  load()
  // 主机上下线 / 规则状态变化时刷新（端口转发没有独立 topic，复用 host-event）。
  unsub = wsTopic('host-event', () => { scheduleLoad() })
}
const stop = () => {
  unsub?.()
  unsub = null
  if (eventTimer) { clearTimeout(eventTimer); eventTimer = null }
}

// 嵌入主机页时按 active 懒加载：未进入组网视图不请求、不订阅。
watch(() => props.active, (v) => {
  if (v !== false) start()
  else stop()
}, { immediate: true })

onMounted(() => {
  measureNarrow()
  ro = new ResizeObserver(measureNarrow)
  if (pageRef.value) ro.observe(pageRef.value)
  if (props.active !== false) start()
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

.stats { margin-top: 14px; display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 10px; }
.stat {
  padding: 8px 12px; border: 1px solid var(--border-card); border-radius: 8px;
  background: var(--surface-canvas);
}
.stat .k { font-size: 11px; color: var(--color-slate); }
.stat .v { margin-top: 2px; font-size: 15px; font-weight: 600; color: var(--color-ink); }
.stat .v.mono { font-size: 13px; }

.card-title { display: inline-flex; align-items: center; gap: 6px; font-size: 13px; font-weight: 600; }
.legend { margin-left: 12px; display: inline-flex; gap: 12px; font-size: 11px; color: var(--color-slate); font-weight: 400; }
.lg { display: inline-flex; align-items: center; gap: 4px; }
.line { display: inline-block; width: 18px; height: 0; border-top: 2px dashed; }
.line.tunnel { border-color: var(--color-confirm-green); opacity: 0.6; }
.line.forward { border-color: var(--color-action-blue); }

.topo-card :deep(.ant-card-body) { padding: 12px; }
.rules-card :deep(.ant-card-body) { padding: 12px 16px 4px; }

.name-cell { display: flex; align-items: center; gap: 6px; }
.rname { font-weight: 500; color: var(--color-ink); }
.host-cell { display: flex; flex-direction: column; }
.hname { font-weight: 500; color: var(--color-ink); }
.mono { font-family: var(--font-sans); font-variant-numeric: tabular-nums; }
.sub { font-size: 11px; color: var(--color-slate); }
.path { font-size: 12px; color: var(--color-corporate-blue); }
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
</style>
