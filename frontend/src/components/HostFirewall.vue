<template>
  <div class="fw-pane">
    <a-alert
      v-if="local && agent.nftAvailable === false" type="error" show-icon
      message="本机防火墙不可用：容器缺少 nftables 或 NET_ADMIN 权限。请使用带 nftables 的镜像并配置 cap_add: [NET_ADMIN]。"
    />
    <a-alert
      v-else-if="!online" type="warning" show-icon
      :message="`Agent 离线，当前展示面板保存的配置；应用/确认/接管需要 Agent 在线。`"
    />

    <template v-if="!local || agent.nftAvailable !== false">
      <div class="fw-head">
        <div>
          <div class="fw-title">
            <span>前置云防火墙</span>
            <a-switch
              :checked="policy.enabled" :loading="applying" :disabled="!canEdit"
              checked-children="开" un-checked-children="关" @change="onToggleEnabled"
            />
            <a-tooltip :title="statusTip">
              <a-tag :color="statusColor" class="status-pill">{{ statusLabel }}</a-tag>
            </a-tooltip>
            <a-tag v-if="drift" color="red">规则漂移</a-tag>
            <a-tag v-if="policy.dirty" color="orange">有未应用更改</a-tag>
          </div>
          <div class="hint">
            开启后公网入站默认拒绝，仅白名单端口可达；内网 / Docker / 回环 / 出网回包结构性天然放行。
            独立表 <span class="mono">inet zjpanel</span>，改规则即自动下发并探活确认。
          </div>
        </div>
        <a-space wrap>
          <a-button size="small" :loading="loading" @click="load">刷新</a-button>
        </a-space>
      </div>

      <!-- 待确认倒计时（刷新页面/接管后遗留的 pending） -->
      <a-alert
        v-if="pending" type="warning" show-icon style="margin-bottom: 12px"
        :message="`新规则已下发，正在等待连通性确认（剩余 ${pendingLeft} 秒），超时自动回滚到上一版。`"
      >
        <template #action>
          <a-space>
            <a-button size="small" type="primary" :loading="confirming" @click="confirmApply">确认生效</a-button>
            <a-button size="small" danger :loading="rolling" @click="rollback">立即回滚</a-button>
          </a-space>
        </template>
      </a-alert>

      <a-alert
        v-if="agent.conflict" type="warning" show-icon style="margin-bottom: 12px"
        :message="`系统防火墙仍会拦截面板放行：${agent.conflictDetail || '检测到系统级默认拒绝'}。请先接管（停用 ufw/firewalld），或勾选强制继续。`"
      >
        <template #action>
          <a-checkbox v-model:checked="allowConflict" class="conflict-check">知晓风险继续</a-checkbox>
        </template>
      </a-alert>

      <a-alert
        v-if="drift" type="error" show-icon style="margin-bottom: 12px"
        message="当前 nftables 表与最近一次应用的规则不一致（可能有人手工修改或被其他工具重置）。重新应用一次即可恢复。"
      />

      <a-alert
        v-if="managed.lastError" type="error" show-icon style="margin-bottom: 12px"
        :message="managed.lastError"
      />

      <a-alert
        v-if="agent.outdated" type="warning" show-icon style="margin-bottom: 12px"
        :message="`Agent 版本 ${agent.version} 低于前置云防火墙所需的 v${agent.minVersion}，应用会被拦住。请先在主机概览升级 Agent。`"
      />

      <a-alert
        v-if="needsApply" type="warning" show-icon style="margin-bottom: 12px"
        message="执行器本地还没有面板下发的规则状态（可能刚重装、升级，或旧版状态已废弃）。当前内核可能仍保留旧规则，请点右上角开关或修改规则触发一次下发。"
      />

      <a-row :gutter="[12, 12]">
        <a-col :xs="24" :lg="9">
          <a-card size="small" title="天然放行基线（只读）">
            <a-descriptions :column="1" size="small" class="base-desc">
              <a-descriptions-item label="自动保护端口">
                <a-space wrap size="[4, 4]">
                  <a-tag v-for="p in protectedPorts" :key="p" color="blue" class="mono">TCP {{ p }}</a-tag>
                  <span class="hint">（SSH 始终保底 22；本机面板端口自动识别，不可删除）</span>
                </a-space>
              </a-descriptions-item>
              <a-descriptions-item label="内部网络直通">
                <span class="hint">127.0.0.1/8 回环、Docker 容器网段（docker0 / br-* / veth*）、私网（RFC1918 / CGNAT / IPv6 ULA）</span>
              </a-descriptions-item>
              <a-descriptions-item label="连接追踪">
                <span class="hint">已建立连接与容器主动出网回包（Established / Related）</span>
              </a-descriptions-item>
              <a-descriptions-item label="公网防欺骗">
                <a-tag :color="antiColor">{{ antiLabel }}</a-tag>
              </a-descriptions-item>
              <a-descriptions-item label="确认超时">
                <span class="hint">{{ policy.confirmTimeoutSec || 180 }} 秒未确认自动回滚</span>
              </a-descriptions-item>
              <a-descriptions-item label="规则哈希">
                <span class="mono hash">{{ managed.hash ? managed.hash.slice(0, 16) : '-' }}</span>
              </a-descriptions-item>
            </a-descriptions>

            <a-collapse v-if="systemRules.length" ghost size="small" class="sys-rules">
              <a-collapse-panel key="1" :header="`系统防火墙检测（${agent.backend || '未检测到'}，${systemRules.length} 行）`">
                <pre class="rule-pre mono">{{ systemRules.join('\n') }}</pre>
              </a-collapse-panel>
            </a-collapse>

            <div class="sys-actions">
              <a-popconfirm
                v-if="!local"
                title="将停用并禁用 ufw/firewalld（原状态备份到 Agent 本地），确认接管？"
                ok-text="接管" cancel-text="取消" @confirm="doTakeover"
              >
                <a-button size="small" danger :loading="takingOver" :disabled="!online">接管系统防火墙</a-button>
              </a-popconfirm>
              <a-popconfirm
                title="应急停用会清空 inet zjpanel 并停止托管，主机会回到无面板防火墙状态。确认？"
                ok-text="停用" cancel-text="取消" @confirm="doPanic"
              >
                <a-button size="small" type="text" danger :loading="panicking" :disabled="!online">应急停用</a-button>
              </a-popconfirm>
            </div>
          </a-card>

          <a-card size="small" title="运行状态" style="margin-top: 12px">
            <a-descriptions :column="1" size="small">
              <a-descriptions-item label="系统后端">{{ backendLabel }}</a-descriptions-item>
              <a-descriptions-item label="规则条数">{{ agent.rules ?? '-' }}</a-descriptions-item>
              <a-descriptions-item label="面板策略">
                {{ statusLabel }}<span v-if="managed.revision"> · 版本 #{{ managed.revision }}</span>
              </a-descriptions-item>
              <a-descriptions-item label="已确认版本">
                {{ managed.appliedRevision ? '#' + managed.appliedRevision : '-' }}
              </a-descriptions-item>
              <a-descriptions-item label="DNAT 匹配">
                <a-tag :color="managed.degradedDnat ? 'orange' : 'green'">
                  {{ managed.degradedDnat ? '已降级 tcp dport（旧内核）' : 'ct original proto-dst' }}
                </a-tag>
              </a-descriptions-item>
              <a-descriptions-item label="动态封禁">
                <span class="hint">{{ bans.length }} 个 IP 正在封禁中</span>
              </a-descriptions-item>
            </a-descriptions>
          </a-card>
        </a-col>

        <a-col :xs="24" :lg="15">
          <a-card size="small">
            <template #title>
              公网入站白名单
              <a-tag v-if="policy.enabled" color="green" class="mini-tag">默认拒绝</a-tag>
              <a-tag v-else color="default" class="mini-tag">未启用</a-tag>
            </template>
            <template #extra>
              <a-space wrap>
                <a-button size="small" type="primary" :disabled="!canEdit" :loading="applying" @click="openAdd">
                  添加端口
                </a-button>
                <a-button size="small" :loading="applying" :disabled="!canEdit" @click="applyAll()">立即应用</a-button>
              </a-space>
            </template>
            <!-- 手机端：规则改成卡片，开关与操作不再藏在横向滚动之后 -->
            <div v-if="narrow" class="rule-cards">
              <div v-for="r in rules" :key="r.id" class="rule-card">
                <div class="rule-card-top">
                  <div class="rule-card-title">
                    <a-tag>{{ protoLabel(r.protocol) }}</a-tag>
                    <span class="mono rule-port">{{ r.portSpec || '全部端口' }}</span>
                  </div>
                  <a-switch size="small" :checked="r.enabled" :disabled="!canEdit" @change="(v: any) => toggleRule(r, v)" />
                </div>
                <div class="rule-card-meta">
                  <span class="hint">来源</span>
                  <span class="mono">{{ r.sourceCidr ? splitSources(r.sourceCidr).join(', ') : '所有公网' }}</span>
                </div>
                <div v-if="r.comment" class="rule-card-meta">
                  <span class="hint">备注</span>
                  <span>{{ r.comment }}</span>
                </div>
                <div class="rule-card-actions">
                  <a-button size="small" type="link" :disabled="!canEdit" @click="openEdit(r)">编辑</a-button>
                  <a-popconfirm title="删除这条规则并立即生效？" ok-text="删除" cancel-text="取消" @confirm="removeRule(r)">
                    <a-button size="small" type="link" danger :disabled="!canEdit">删除</a-button>
                  </a-popconfirm>
                </div>
              </div>
              <a-empty v-if="!rules.length" description="还没有开放端口；公网默认拒绝，仅 SSH / 面板 / 内网可达" />
            </div>
            <a-table
              v-else
              :data-source="rules" :columns="ruleCols" row-key="id" size="small"
              :pagination="false"
              :locale="{ emptyText: '还没有开放端口；公网默认拒绝，仅 SSH / 面板 / 内网可达' }"
            >
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'protocol'">
                  <a-tag>{{ protoLabel(record.protocol) }}</a-tag>
                </template>
                <template v-else-if="column.key === 'port'">
                  <span class="mono">{{ record.portSpec || '全部端口' }}</span>
                </template>
                <template v-else-if="column.key === 'source'">
                  <span v-if="!record.sourceCidr" class="source-empty">所有公网</span>
                  <a-tooltip v-else placement="topLeft" :overlay-style="{ maxWidth: '420px' }">
                    <template #title>
                      <div class="source-tip mono">
                        <div v-for="s in splitSources(record.sourceCidr)" :key="s">{{ s }}</div>
                      </div>
                    </template>
                    <a-tag v-if="splitSources(record.sourceCidr).length > 1" class="source-count">
                      {{ splitSources(record.sourceCidr).length }} 个来源
                    </a-tag>
                    <span v-else class="source-cell mono">{{ splitSources(record.sourceCidr)[0] }}</span>
                  </a-tooltip>
                </template>
                <template v-else-if="column.key === 'enabled'">
                  <a-switch size="small" :checked="record.enabled" :disabled="!canEdit" @change="(v: any) => toggleRule(record, v)" />
                </template>
                <template v-else-if="column.key === 'ops'">
                  <a-space>
                    <a-button size="small" type="link" :disabled="!canEdit" @click="openEdit(record)">编辑</a-button>
                    <a-popconfirm title="删除这条规则并立即生效？" ok-text="删除" cancel-text="取消" @confirm="removeRule(record)">
                      <a-button size="small" type="link" danger :disabled="!canEdit">删除</a-button>
                    </a-popconfirm>
                  </a-space>
                </template>
                <template v-else-if="column.key === 'comment'">
                  <span :title="record.comment">{{ record.comment || '-' }}</span>
                </template>
              </template>
            </a-table>
            <div class="hint" style="margin-top: 8px">
              保存即应用：增删改或切换规则后自动下发，并在 1.5 秒后自动探活确认；
              断网或规则误封面板时，{{ policy.confirmTimeoutSec || 180 }} 秒后自动回滚。
              容器发布端口走 DNAT，白名单按映射前的公网端口匹配；内网 / Docker 访问不受影响。
            </div>
          </a-card>

          <a-card size="small" title="应用历史" style="margin-top: 12px">
            <a-table
              :data-source="revisions" :columns="revCols" row-key="id" size="small"
              :pagination="false" :scroll="{ x: 560 }" :locale="{ emptyText: '还没有应用记录' }"
            >
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'time'">{{ fmtTime(record.createdAt) }}</template>
                <template v-else-if="column.key === 'status'">
                  <a-tag :color="revColor(record.status)">{{ revLabel(record.status) }}</a-tag>
                </template>
                <template v-else-if="column.key === 'error'">
                  <span class="hint" :title="record.error">{{ record.error || '-' }}</span>
                </template>
              </template>
            </a-table>
          </a-card>
        </a-col>
      </a-row>
    </template>

    <a-modal
      v-model:open="ruleOpen" :title="editingId ? '编辑端口规则' : '开放端口'"
      :confirm-loading="applying" :width="narrow ? '94vw' : 560" @ok="saveRule" ok-text="保存并生效"
    >
      <a-form layout="vertical">
        <a-row :gutter="12">
          <a-col :xs="24" :sm="12">
            <a-form-item label="协议">
              <a-select v-model:value="ruleForm.protocol" :options="protoOptions" />
            </a-form-item>
          </a-col>
          <a-col :xs="24" :sm="12">
            <a-form-item label="端口（单个或范围）">
              <a-input v-model:value="ruleForm.portSpec" placeholder="如 80、443、8000-8010" allow-clear />
            </a-form-item>
          </a-col>
        </a-row>
        <a-form-item label="来源（IPv4 / IPv6 的 IP 或 CIDR，多个用逗号/换行分隔，留空 = 所有公网）">
          <a-textarea
            v-model:value="ruleForm.sourceCidr" :rows="2" allow-clear
            placeholder="如 104.16.0.0/13, 172.64.0.0/13, 2400:cb00::/32"
          />
        </a-form-item>
        <a-form-item label="备注">
          <a-input v-model:value="ruleForm.comment" placeholder="如：站点 HTTPS / 仅办公网访问数据库" allow-clear />
        </a-form-item>
        <a-checkbox v-model:checked="ruleForm.enabled">启用这条规则</a-checkbox>
        <a-alert
          v-if="proxyHint" type="info" show-icon class="proxy-hint"
          :message="proxyHint"
        />
        <div class="hint" style="margin-top: 8px">
          多个来源用逗号或换行分隔，支持 IPv4/IPv6；可直接粘贴 Nginx allow 列表（allow/分号会被忽略）。
          留空端口表示该来源可访问所有端口（必须填写来源）。放开全部端口到所有公网会被拒绝。
        </div>
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { message, Modal } from 'ant-design-vue'
import { get, getQuiet, post, fmtTime } from '../api'

const props = defineProps<{
  hostId: number | null
  local: boolean
  online: boolean
  active: boolean
}>()

type Rule = {
  id: number
  hostId?: number
  protocol: string
  portSpec: string
  sourceCidr: string
  comment: string
  enabled: boolean
  order: number
}

const loading = ref(false)
const applying = ref(false)
const confirming = ref(false)
const rolling = ref(false)
const takingOver = ref(false)
const panicking = ref(false)
const ruleOpen = ref(false)
const editingId = ref(0)
const allowConflict = ref(false)
const narrow = ref(false)
const proxiedPorts = ref<number[]>([])

const policy = reactive<any>({ enabled: false, confirmTimeoutSec: 180, revision: 0, appliedRevision: 0, status: 'disabled', dirty: false })
const rules = ref<Rule[]>([])
const agent = ref<any>({})
const revisions = ref<any[]>([])
const loadedAt = ref(Date.now())
const nowTs = ref(Date.now())

const ruleForm = reactive<any>({
  protocol: 'tcp', portSpec: '', sourceCidr: '', comment: '', enabled: true,
})

const managed = computed<any>(() => agent.value?.managed || {})
const pending = computed(() => managed.value.status === 'pending_confirm')
const drift = computed(() => !!agent.value?.drift)
const needsApply = computed(() =>
  props.online && (managed.value.status === 'none' || managed.value.status === '') && rules.value.length > 0,
)
const canEdit = computed(() => props.online && !(props.local && agent.value?.nftAvailable === false))
const systemRules = computed<string[]>(() => Array.isArray(agent.value?.systemRules) ? agent.value.systemRules : [])
const bans = computed<any[]>(() => Array.isArray(agent.value?.bans) ? agent.value.bans : [])
const protectedPorts = computed<number[]>(() => {
  const list = managed.value?.protectedTcpPorts
  return Array.isArray(list) && list.length ? list : [22]
})
const antiLabel = computed(() => {
  const a = agent.value?.antiSpoof
  if (!a) return '探测中'
  if (a.mode === 'vpc') return 'VPC 共存模式'
  if (a.mode === 'filter' && a.enabled) return `已启用（${a.interface}）`
  return '未探测到独占公网网卡'
})
const antiColor = computed(() => {
  const a = agent.value?.antiSpoof
  if (!a) return 'default'
  if (a.mode === 'vpc') return 'geekblue'
  return a.enabled ? 'green' : 'default'
})

const statusLabel = computed(() => {
  if (!props.online) return 'Agent 离线'
  switch (managed.value.status) {
    case 'pending_confirm': return pending.value ? `正在验证连通性… ${pendingLeft.value}s` : '正在验证连通性…'
    case 'active': return `已生效 · 版本 #${managed.value.appliedRevision || managed.value.revision || 1}`
    case 'disabled': return '已停用（仅动态封禁生效）'
    case 'rolled_back': return '已回滚（待重新应用）'
    case 'failed': return '应用失败'
    case 'unknown': return 'Agent 离线'
    default: return '未应用'
  }
})
const statusColor = computed(() => {
  switch (managed.value.status) {
    case 'pending_confirm': return 'orange'
    case 'active': return 'green'
    case 'rolled_back': return 'gold'
    case 'failed': return 'red'
    default: return 'default'
  }
})
const statusTip = computed(() => {
  if (managed.value.status === 'active') {
    return `规则哈希 ${managed.value.hash || '-'}；已确认版本 #${managed.value.appliedRevision || managed.value.revision}`
  }
  if (managed.value.status === 'disabled') return '总开关关闭：不设置端口门禁，仅保留 ban_v4/ban_v6 动态封禁'
  if (managed.value.status === 'pending_confirm') return '正在等待连通性确认，超时自动回滚'
  return ''
})
const backendLabel = computed(() => {
  const b = String(agent.value?.backend || '')
  if (b === 'nftables') return 'nftables'
  if (b === 'ufw') return 'ufw'
  if (b === 'firewalld') return 'firewalld'
  if (b === 'iptables') return 'iptables'
  return '未检测到'
})
const pendingLeft = computed(() => {
  if (!pending.value) return 0
  const base = Number(managed.value.remainingSeconds || 0)
  const elapsed = Math.max(0, Math.floor((nowTs.value - loadedAt.value) / 1000))
  return Math.max(0, base - elapsed)
})
const proxyHint = computed(() => {
  const p = portFromSpec(ruleForm.portSpec)
  if (p > 0 && proxiedPorts.value.includes(p)) {
    return `检测到端口 ${p} 已通过网站管理反向代理至 80/443，外部用户通过域名即可正常访问，无需在此开放该端口（保持关闭更安全）。`
  }
  return ''
})

const protoOptions = [
  { label: 'TCP', value: 'tcp' },
  { label: 'UDP', value: 'udp' },
  { label: 'TCP + UDP', value: 'both' },
]
const ruleCols = [
  { title: '协议', key: 'protocol', width: 78 },
  { title: '端口', key: 'port', width: 110 },
  { title: '来源', key: 'source', width: 140 },
  { title: '备注', key: 'comment', ellipsis: true },
  { title: '启用', key: 'enabled', width: 56 },
  { title: '操作', key: 'ops', width: 110 },
]
const revCols = [
  { title: '时间', key: 'time', width: 170 },
  { title: '版本', dataIndex: 'revision', key: 'revision', width: 100 },
  { title: '状态', key: 'status', width: 90 },
  { title: '错误', key: 'error', ellipsis: true },
]

const protoLabel = (p: string) => p === 'both' ? 'TCP+UDP' : String(p || 'tcp').toUpperCase()
const splitSources = (spec: string) => String(spec || '').split(/[,;\s]+/).map(s => s.trim()).filter(Boolean)
const portFromSpec = (spec: string) => {
  const s = String(spec || '').trim()
  if (!s) return 0
  const first = s.split('-')[0].trim()
  const n = Number(first)
  return Number.isInteger(n) && n > 0 ? n : 0
}
const revLabel = (s: string) => ({
  applying: '下发中', pending: '待确认', confirmed: '已确认', rolled_back: '已回滚', failed: '失败',
} as any)[s] || s
const revColor = (s: string) => ({
  applying: 'blue', pending: 'orange', confirmed: 'green', rolled_back: 'default', failed: 'red',
} as any)[s] || 'default'

const applyState = (st: any) => {
  if (!st) return
  if (st.policy) Object.assign(policy, st.policy)
  if ('rules' in st) rules.value = Array.isArray(st.rules) ? st.rules : []
  if ('proxiedPorts' in st && Array.isArray(st.proxiedPorts)) proxiedPorts.value = st.proxiedPorts
  agent.value = st.agent || {}
  loadedAt.value = Date.now()
}

const load = async () => {
  if (!props.hostId) return
  loading.value = true
  try {
    const st = await get<any>(`/api/hosts/${props.hostId}/firewall/state`)
    applyState(st)
    await loadRevisions()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '获取防火墙状态失败')
  } finally {
    loading.value = false
  }
}

const loadQuiet = async () => {
  if (!props.hostId) return
  try {
    const st = await getQuiet<any>(`/api/hosts/${props.hostId}/firewall/state`)
    // 轮询只刷新执行器实际状态，不覆盖用户正在编辑的规则草稿
    if (st?.agent) {
      agent.value = st.agent
      if (Array.isArray(st.proxiedPorts)) proxiedPorts.value = st.proxiedPorts
      loadedAt.value = Date.now()
    }
  } catch { /* 轮询失败静默 */ }
}

const loadRevisions = async () => {
  if (!props.hostId) return
  try {
    const list = await getQuiet<any[]>(`/api/hosts/${props.hostId}/firewall/revisions`)
    revisions.value = Array.isArray(list) ? list : []
  } catch { /* ignore */ }
}

const serializeRules = () => rules.value.map((r) => ({
  id: r.id > 0 ? r.id : undefined,
  protocol: r.protocol,
  portSpec: r.portSpec,
  sourceCidr: r.sourceCidr,
  comment: r.comment,
  enabled: r.enabled,
  order: r.order,
}))

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))

// applyAll 一键应用：保存 + 下发 → 1.5s 探活 → 自动确认；断网则等 deadman 回滚。
const applyAll = async () => {
  if (!props.hostId || applying.value) return
  applying.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/apply`, {
      enabled: policy.enabled,
      confirmTimeoutSec: policy.confirmTimeoutSec || 180,
      force: true,
      allowConflict: allowConflict.value,
      rules: serializeRules(),
    })
    if (r?.agent) agent.value = r.agent
    if (r?.policy) Object.assign(policy, r.policy)
    if (Array.isArray(r?.rules)) rules.value = r.rules
    if (r?.revision) policy.revision = r.revision

    await sleep(1500)
    // 真正从浏览器侧探活面板：这一步失败说明新规则可能把当前管理通道切断了，
    // 不确认，交给执行器在 confirmTimeoutSec 后自动回滚。
    await getQuiet<any>(`/api/hosts/${props.hostId}/firewall/state`)
    await post(`/api/hosts/${props.hostId}/firewall/confirm`, { revision: r.revision })
    message.success(policy.enabled ? '规则已生效并通过连通性验证' : '已关闭前置防火墙（仅动态封禁生效）')
    await load()
  } catch (e: any) {
    const err = e?.response?.data?.error
    if (err) message.error(err)
    else message.error('连通性验证失败：已保留回滚定时器，超时后将自动回到上一版规则')
    await load()
  } finally {
    applying.value = false
  }
}

const onToggleEnabled = (checked: boolean) => {
  policy.enabled = checked
  const doIt = () => applyAll()
  if (checked && rules.value.length === 0) {
    Modal.confirm({
      title: '白名单为空，确认开启？',
      content: '开启后公网入站默认拒绝，只有 SSH（22）与面板端口自动保护、内网可达。站点 80/443 未在列表中时会立即不可访问。建议先添加 80/443 再开启。',
      okText: '仍然开启', cancelText: '取消',
      onOk: doIt,
      onCancel: () => { policy.enabled = false },
    })
    return
  }
  doIt()
}

const openAdd = () => {
  editingId.value = 0
  Object.assign(ruleForm, { protocol: 'tcp', portSpec: '', sourceCidr: '', comment: '', enabled: true })
  ruleOpen.value = true
}
const openEdit = (r: Rule) => {
  editingId.value = r.id
  Object.assign(ruleForm, {
    protocol: r.protocol || 'tcp', portSpec: r.portSpec || '', sourceCidr: r.sourceCidr || '',
    comment: r.comment || '', enabled: r.enabled,
  })
  ruleOpen.value = true
}
const saveRule = async () => {
  if (!ruleForm.portSpec && !String(ruleForm.sourceCidr || '').trim()) {
    message.warning('开放全部端口时必须填写来源 IP/CIDR')
    return
  }
  const row: Rule = {
    id: editingId.value > 0 ? editingId.value : -Date.now(),
    protocol: ruleForm.protocol,
    portSpec: String(ruleForm.portSpec || '').trim(),
    sourceCidr: String(ruleForm.sourceCidr || '').trim(),
    comment: String(ruleForm.comment || '').trim(),
    enabled: ruleForm.enabled,
    order: (rules.value.length + 1) * 10,
  }
  if (editingId.value > 0) {
    const idx = rules.value.findIndex((x) => x.id === editingId.value)
    if (idx >= 0) rules.value.splice(idx, 1, { ...rules.value[idx], ...row })
  } else {
    rules.value.push(row)
  }
  ruleOpen.value = false
  await applyAll()
}
const toggleRule = async (r: Rule, enabled: boolean) => {
  r.enabled = enabled
  await applyAll()
}
const removeRule = async (r: Rule) => {
  rules.value = rules.value.filter((x) => x.id !== r.id)
  await applyAll()
}

const confirmApply = async () => {
  confirming.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/confirm`, { revision: Number(managed.value.revision) || 0 })
    if (r) agent.value = r
    message.success('已确认生效')
    await load()
    await loadRevisions()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '确认失败')
  } finally { confirming.value = false }
}
const rollback = async () => {
  rolling.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/rollback`)
    if (r) agent.value = r
    message.success('已回滚')
    await load()
    await loadRevisions()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '回滚失败')
  } finally { rolling.value = false }
}

const takeover = async () => {
  takingOver.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/takeover`, { force: allowConflict.value })
    message.success(r.output || '接管完成')
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '接管失败')
  } finally { takingOver.value = false }
}
const doTakeover = () => takeover()

const panic = async () => {
  panicking.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/panic`)
    message.success(r.output || '已应急停用')
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '停用失败')
  } finally { panicking.value = false }
}
const doPanic = () => panic()

let pollTimer: any = null
const startPoll = () => {
  stopPoll()
  if (!props.active) return
  pollTimer = setInterval(() => {
    if (!props.active || document.hidden || !props.online) return
    loadQuiet()
    if (pending.value) loadRevisions()
  }, 5000)
}
const stopPoll = () => {
  if (pollTimer) { clearInterval(pollTimer); pollTimer = null }
}

let clock: any = null
onMounted(() => {
  narrow.value = window.matchMedia('(max-width: 767px)').matches
  clock = setInterval(() => { nowTs.value = Date.now() }, 1000)
  if (props.active) { load(); startPoll() }
})
onUnmounted(() => {
  stopPoll()
  if (clock) clearInterval(clock)
})

watch(() => props.hostId, () => {
  revisions.value = []
  agent.value = {}
  if (props.active) { load(); startPoll() }
})
watch(() => props.active, (v) => {
  if (v) { load(); startPoll() } else stopPoll()
})
watch(() => props.online, () => {
  if (props.active) { load(); startPoll() }
})
</script>

<style scoped>
.fw-pane { display: flex; flex-direction: column; gap: 0; padding-bottom: 8px; }
.fw-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin: 2px 0 12px; }
.fw-title { font-size: 15px; font-weight: 600; color: var(--color-ink); display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.hint { font-size: 12px; color: var(--color-slate); margin-top: 2px; line-height: 1.5; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.source-cell { display: inline-block; max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; vertical-align: middle; }
.source-count { margin-inline-end: 0; font-size: 12px; }
.source-empty { color: var(--color-slate); font-size: 12px; }
.source-tip { max-height: 280px; overflow-y: auto; line-height: 1.7; font-size: 12px; padding-right: 4px; }
.status-pill { cursor: help; }
.base-desc :deep(.ant-descriptions-item-label) { width: 78px; color: var(--color-slate); font-size: 12px; }
.sys-actions { display: flex; gap: 8px; flex-wrap: wrap; margin-top: 10px; }
.sys-rules { margin-top: 8px; }
.rule-pre { max-height: 220px; overflow: auto; margin: 0; padding: 8px; border-radius: 6px; background: rgba(15, 23, 42, .06); font-size: 11px; line-height: 1.5; white-space: pre-wrap; }
.hash { font-size: 11px; }
.mini-tag { font-size: 10px; margin-left: 6px; }
.conflict-check { font-size: 12px; }
.proxy-hint { margin-top: 12px; }
/* 手机端规则卡片 */
.rule-cards { display: flex; flex-direction: column; gap: 8px; }
.rule-card { border: 1px solid var(--border-card); border-radius: 10px; padding: 10px 12px; background: var(--surface-card); }
.rule-card-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.rule-card-title { display: flex; align-items: center; gap: 8px; min-width: 0; }
.rule-port { font-weight: 600; overflow-wrap: anywhere; }
.rule-card-meta { display: flex; gap: 8px; margin-top: 6px; font-size: 12.5px; min-width: 0; overflow-wrap: anywhere; }
.rule-card-actions { display: flex; justify-content: flex-end; gap: 4px; margin-top: 6px; padding-top: 6px; border-top: 1px dashed var(--border-card); }

@media (max-width: 767px) {
  .fw-head { gap: 8px; }
  .fw-title { font-size: 14px; gap: 6px; }
  /* 刷新按钮右对齐，避免整条按钮比标题还抢眼 */
  .fw-head :deep(.ant-space) { width: 100%; justify-content: flex-end; }
  .fw-head :deep(.ant-space-item) { width: auto; }
  .fw-head :deep(.ant-btn) { width: auto; min-width: 96px; }
  .base-desc :deep(.ant-descriptions-item-label) { width: 88px; }
  .base-desc :deep(.ant-descriptions-item-content) { min-width: 0; }
  .sys-actions { gap: 8px; }
  .sys-actions > * { flex: 1 1 auto; }
  .sys-actions :deep(.ant-btn) { width: 100%; }
  .rule-pre { max-height: 180px; }
}
</style>
