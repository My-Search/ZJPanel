<template>
  <div class="pf-pane">
    <a-alert
      v-if="local" type="info" show-icon class="mb"
      message="本机端口转发由面板进程直接监听：保存后立即生效，但面板重启的几秒内映射会短暂中断；远程 Agent 主机不受影响。"
    />
    <a-alert
      v-else-if="!online" type="warning" show-icon class="mb"
      message="Agent 离线：当前展示面板保存的期望配置，映射要等 Agent 回连后自动下发。"
    />
    <a-alert
      v-else-if="view.status === 'agent_too_old'" type="warning" show-icon class="mb"
      :message="`Agent 版本低于端口转发所需的 v${view.minAgentVersion || '1.0.69'}，请先在主机概览升级 Agent。`"
    />
    <a-alert
      v-if="view.status === 'sync_required'" type="warning" show-icon class="mb"
      message="期望配置尚未成功下发到主机（可能端口冲突或 Agent 应用失败），修复后点「重新同步」。"
    />
    <a-alert
      v-if="view.lastError" type="error" show-icon class="mb" :message="view.lastError" />

    <div class="pf-head">
      <div class="pf-title-wrap">
        <div class="pf-title">
          <span>端口转发</span>
          <a-tag :color="summaryColor">{{ summaryLabel }}</a-tag>
          <span class="rev mono">rev {{ view.revision || 0 }} / 已应用 {{ view.appliedRevision || 0 }}</span>
        </div>
        <div class="hint">
          TCP/UDP 用户态 L4 转发，目标支持 127.0.0.1；Linux 由 <span class="mono">nftables pf_allow</span> 放行监听端口，
          Windows 自动写入 <span class="mono">Windows 防火墙</span>入站规则，来源 CIDR 同样参与过滤。
        </div>
      </div>
      <a-space wrap>
        <a-button size="small" :loading="loading" @click="load">刷新</a-button>
        <a-button size="small" :loading="syncing" :disabled="!canEdit" @click="resync">重新同步</a-button>
        <a-button size="small" type="primary" :disabled="!canEdit" @click="openCreate">新增映射</a-button>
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
            <span class="pf-name">{{ record.name || `映射 #${record.id}` }}</span>
            <a-tag v-if="record.relay" color="blue">跨主机</a-tag>
            <a-tag v-if="!record.enabled" color="default">已停用</a-tag>
          </div>
        </template>
        <template v-else-if="column.key === 'listen'">
          <div class="mono">{{ record.listenAddr }}:{{ record.listenPort }}</div>
          <div class="sub">{{ record.protocol.toUpperCase() }}</div>
        </template>
        <template v-else-if="column.key === 'target'">
          <div class="mono">{{ record.relay ? (record.dstAddr || '127.0.0.1') : record.targetAddr }}:{{ record.targetPort }}</div>
          <div v-if="record.relay" class="sub">经面板中继 → 虚拟 IP {{ record.targetAddr || '—' }}</div>
          <div v-else class="sub">{{ record.proxyProtocol && record.proxyProtocol !== 'none' ? `PROXY ${record.proxyProtocol}` : '直连' }}<span v-if="record.maxConns"> · 上限 {{ record.maxConns }}</span></div>
        </template>
        <template v-else-if="column.key === 'source'">
          <div v-if="record.sourceCidrs?.length" class="sources">
            <a-tag v-for="s in record.sourceCidrs" :key="s" class="mono source-tag">{{ s }}</a-tag>
          </div>
          <span v-else class="sub">不限来源</span>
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
          <div class="mono">{{ record.runtime?.activeConns || 0 }} 连接</div>
          <div class="sub">↓ {{ fmtBytes(record.runtime?.bytesIn || 0) }} · ↑ {{ fmtBytes(record.runtime?.bytesOut || 0) }}</div>
        </template>
        <template v-else-if="column.key === 'actions'">
          <a-space size="small" wrap>
            <template v-if="record.relay">
              <a-button size="small" type="link" @click="goMesh">在组网中管理</a-button>
            </template>
            <template v-else>
              <a-button size="small" type="link" :disabled="!canEdit" @click="openEdit(record)">编辑</a-button>
              <a-popconfirm
                :title="record.enabled ? '停用后立即断开监听，确认？' : '启用后立即开始监听，确认？'"
                ok-text="确认" cancel-text="取消" @confirm="toggle(record)"
              >
                <a-button size="small" type="link" :disabled="!canEdit">{{ record.enabled ? '停用' : '启用' }}</a-button>
              </a-popconfirm>
            </template>
            <a-popconfirm title="删除后不可恢复，确认？" ok-text="删除" cancel-text="取消" @confirm="remove(record)">
              <a-button size="small" type="link" danger :disabled="!canEdit">删除</a-button>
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
            <span class="pf-name">{{ row.name || `映射 #${row.id}` }}</span>
            <a-tag v-if="row.relay" color="blue">跨主机</a-tag>
            <a-tag v-if="!row.enabled" color="default">已停用</a-tag>
          </div>
          <a-tag :color="statusColor(row.runtime?.status)">{{ statusLabel(row.runtime?.status) }}</a-tag>
        </div>
        <div class="pf-line">
          <span class="pf-k">监听</span>
          <span class="mono">{{ row.listenAddr }}:{{ row.listenPort }}</span>
          <span class="sub">{{ row.protocol.toUpperCase() }}</span>
        </div>
        <div class="pf-line">
          <span class="pf-k">目标</span>
          <span class="mono">{{ row.relay ? (row.dstAddr || '127.0.0.1') : row.targetAddr }}:{{ row.targetPort }}</span>
          <span v-if="row.relay" class="sub">经中继 → {{ row.targetAddr || '—' }}</span>
          <span v-else class="sub">{{ row.proxyProtocol && row.proxyProtocol !== 'none' ? `PROXY ${row.proxyProtocol}` : '直连' }}<span v-if="row.maxConns"> · 上限 {{ row.maxConns }}</span></span>
        </div>
        <div class="pf-line">
          <span class="pf-k">来源</span>
          <a-tag v-for="s in row.sourceCidrs || []" :key="s" class="mono source-tag">{{ s }}</a-tag>
          <span v-if="!row.sourceCidrs?.length" class="sub">不限来源</span>
        </div>
        <div class="pf-card-foot">
          <span class="sub">{{ row.runtime?.activeConns || 0 }} 连接 · ↓ {{ fmtBytes(row.runtime?.bytesIn || 0) }} · ↑ {{ fmtBytes(row.runtime?.bytesOut || 0) }}</span>
          <a-space size="small" wrap>
            <a-button v-if="row.relay" size="small" type="link" @click="goMesh">在组网中管理</a-button>
            <a-button v-else size="small" type="link" :disabled="!canEdit" @click="openEdit(row)">编辑</a-button>
            <a-popconfirm
              :title="row.enabled ? '停用后立即断开监听，确认？' : '启用后立即开始监听，确认？'"
              ok-text="确认" cancel-text="取消" @confirm="toggle(row)"
            >
              <a-button size="small" type="link" :disabled="!canEdit">{{ row.enabled ? '停用' : '启用' }}</a-button>
            </a-popconfirm>
            <a-popconfirm title="删除后不可恢复，确认？" ok-text="删除" cancel-text="取消" @confirm="remove(row)">
              <a-button size="small" type="link" danger :disabled="!canEdit">删除</a-button>
            </a-popconfirm>
          </a-space>
        </div>
      </div>
      <a-empty v-if="!items.length" description="暂无端口映射" />
    </div>

    <a-modal
      v-model:open="modalOpen" :title="editingId ? '编辑端口映射' : '新增端口映射'"
      :width="narrow ? '94vw' : 640" :confirm-loading="saving" @ok="save" ok-text="保存并下发"
    >
      <a-form layout="vertical" class="pf-form">
        <a-form-item label="名称">
          <a-input v-model:value="form.name" placeholder="例如 内网 MySQL / 测试 Web" :maxlength="64" />
        </a-form-item>
        <a-row :gutter="12">
          <a-col :span="14">
            <a-form-item label="监听地址">
              <a-auto-complete
                v-model:value="form.listenAddr" :options="listenOptions"
                placeholder="0.0.0.0 / :: / 指定 IP" class="mono"
              />
            </a-form-item>
          </a-col>
          <a-col :span="10">
            <a-form-item label="监听端口">
              <a-input-number v-model:value="form.listenPort" :min="1" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-row :gutter="12">
          <a-col :span="14">
            <a-form-item label="目标地址">
              <a-input v-model:value="form.targetAddr" placeholder="127.0.0.1 / 10.0.0.8 / 公网 IP" class="mono" />
            </a-form-item>
          </a-col>
          <a-col :span="10">
            <a-form-item label="目标端口">
              <a-input-number v-model:value="form.targetPort" :min="1" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-row :gutter="12">
          <a-col :span="10">
            <a-form-item label="协议">
              <a-select v-model:value="form.protocol">
                <a-select-option value="tcp">TCP</a-select-option>
                <a-select-option value="udp">UDP</a-select-option>
                <a-select-option value="both">TCP + UDP</a-select-option>
              </a-select>
            </a-form-item>
          </a-col>
          <a-col :span="7">
            <a-form-item label="最大连接数">
              <a-input-number v-model:value="form.maxConns" :min="0" :max="65535" style="width: 100%" placeholder="0=不限(8192)" />
            </a-form-item>
          </a-col>
          <a-col :span="7">
            <a-form-item label="PROXY protocol">
              <a-select v-model:value="form.proxyProtocol" :disabled="form.protocol !== 'tcp'">
                <a-select-option value="none">关闭</a-select-option>
                <a-select-option value="v1">v1 文本</a-select-option>
                <a-select-option value="v2">v2 二进制</a-select-option>
              </a-select>
            </a-form-item>
          </a-col>
        </a-row>
        <a-form-item label="来源 CIDR（空 = 不限制；TCP/UDP 共用）">
          <a-textarea
            v-model:value="form.sourceText" :rows="3"
            placeholder="10.0.0.0/8&#10;192.168.1.0/24&#10;2001:db8::/32"
          />
          <div class="hint">Linux 会下沉到 nftables 内核态过滤，Windows 写入防火墙 remoteip；IPv4 监听只能填 IPv4 来源，IPv6 具体地址只能填 IPv6 来源，<span class="mono">::</span> 可混合。</div>
        </a-form-item>
        <a-form-item>
          <a-checkbox v-model:checked="form.dropExistingOnTargetChange">目标变更时断开存量连接</a-checkbox>
          <div class="hint">不勾选时 TCP 长连接会继续走旧目标，UDP 会话仍会按新目标重建。</div>
        </a-form-item>
        <a-form-item>
          <a-checkbox v-model:checked="form.allowReservedPort">允许占用面板/Agent 保留端口</a-checkbox>
          <div class="hint">80/443/9000/9100/2022 默认拦截，避免把面板或 Agent 顶掉。</div>
        </a-form-item>

        <a-alert
          v-if="highRisk && form.enabled" type="warning" show-icon class="mb"
          message="高危暴露：监听所有地址且未限制来源，目标端口属于常见内网服务端口。确认要把该服务暴露到公网？"
        >
          <template #action>
            <a-checkbox v-model:checked="form.riskAck">我已知晓风险</a-checkbox>
          </template>
        </a-alert>
        <a-alert v-if="editingId" type="info" show-icon message="保存后立即全量下发；同一主机 revision 单调递增，Agent 会拒绝旧版本。" />
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { getQuiet, post, put, del, fmtBytes } from '../api'
import { useRouter } from 'vue-router'

const props = defineProps<{
  hostId: number | null
  local: boolean
  online: boolean
  active: boolean
}>()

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

const columns = [
  { title: '名称', key: 'name', width: 150 },
  { title: '监听', key: 'listen', width: 150 },
  { title: '目标', key: 'target', width: 190 },
  { title: '来源', key: 'source', width: 180, responsive: ['md'] },
  { title: '状态', key: 'status', width: 190 },
  { title: '连接 / 流量', key: 'traffic', width: 145, responsive: ['md'] },
  { title: '操作', key: 'actions', width: 170 },
]

const router = useRouter()
// 组网视图已并入主机页：带 hash 跳过去，主机页挂载时读取。
const goMesh = () => router.push({ path: '/hosts', hash: '#mesh' })

const canEdit = computed(() => (props.local || props.online) && !!props.hostId && view.status !== 'agent_too_old')
const listenOptions = [
  { value: '0.0.0.0', label: '0.0.0.0（所有 IPv4）' },
  { value: '::', label: '::（所有 IPv6 + IPv4）' },
  { value: '127.0.0.1', label: '127.0.0.1（仅本机）' },
]
const summaryLabel = computed(() => ({
  active: '生效中', partial: '部分生效', failed: '应用失败', disabled: '未启用',
  sync_required: '待同步', agent_offline: 'Agent 离线', agent_too_old: 'Agent 版本过低', pending: '下发中',
} as Record<string, string>)[view.status] || view.status || '未知')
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
    active: '生效中', partial: '部分生效', failed: '失败', disabled: '已停用',
    pending: '下发中', listening: '监听中', sync_required: '待同步',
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
  return ({ listening: '监听', failed: '失败', pending: '下发中', disabled: '停用' } as Record<string, string>)[s] || s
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
    view.lastError = e?.response?.data?.error || '获取端口转发状态失败'
  } finally {
    loading.value = false
  }
}

async function resync() {
  if (!props.hostId) return
  syncing.value = true
  try {
    await post(`/api/hosts/${props.hostId}/forwards/sync`)
    message.success('已触发全量同步')
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '同步失败')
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
    message.warning('当前配置属于高危公网暴露，请先勾选「我已知晓风险」')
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
      message.warning('配置已保存，但监听失败：请查看状态列中的占用进程信息')
    } else if (status === 'partial') {
      message.warning('配置已保存，部分协议监听失败：请查看状态列')
    } else {
      message.success(editingId.value ? '已保存并下发' : '已创建并下发')
    }
  } catch (e: any) {
    const status = e?.response?.status
    const msg = e?.response?.data?.error || '保存失败'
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
    message.success(row.enabled ? '已停用' : '已启用')
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '操作失败')
  }
}

async function remove(row: Item) {
  if (!props.hostId) return
  try {
    await del(`/api/hosts/${props.hostId}/forwards/${row.id}`)
    message.success('已删除')
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '删除失败')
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
