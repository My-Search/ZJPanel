<template>
  <div class="fw-pane">
    <a-alert
      v-if="local" type="info" show-icon
      message="内置主机不运行 Agent，无法使用面板防火墙托管。"
    />
    <a-alert
      v-else-if="!online" type="warning" show-icon
      :message="`Agent 离线，当前展示面板保存的配置；应用/确认/接管需要 Agent 在线。`"
    />

    <template v-if="!local">
      <div class="fw-head">
        <div>
          <div class="fw-title">
            主机防火墙
            <a-tag :color="modeColor">{{ modeLabel }}</a-tag>
            <a-tag v-if="cloudMode" color="geekblue">云防火墙</a-tag>
            <a-tag :color="statusColor">{{ statusLabel }}</a-tag>
            <a-tag v-if="drift" color="red">规则漂移</a-tag>
            <a-tag v-if="policy.dirty" color="orange">有未应用更改</a-tag>
          </div>
          <div class="hint">
            独立表 <span class="mono">inet zjpanel</span>；{{ mode === 'managed'
              ? '面板接管入站默认策略，应用后需在确认时限内确认，否则自动回滚。'
              : '叠加模式只做封禁，不修改系统防火墙；放行请在系统防火墙配置，或切换为托管模式。' }}
          </div>
        </div>
        <a-space wrap>
          <a-button size="small" :loading="loading" @click="load">刷新</a-button>
        </a-space>
      </div>

      <!-- 待确认倒计时 -->
      <a-alert
        v-if="pending" type="warning" show-icon
        :message="`新规则已应用，请在 ${pendingLeft} 秒内确认，否则自动回滚到上一份规则。`"
        style="margin-bottom: 12px"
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
        :message="`系统防火墙仍会拦截面板放行：${agent.conflictDetail || '检测到系统级默认拒绝'}。托管前请先接管（停用 ufw/firewalld），或改用叠加模式。`"
      >
        <template #action>
          <a-checkbox v-model:checked="allowConflict" class="conflict-check">强制继续</a-checkbox>
        </template>
      </a-alert>

      <a-alert
        v-if="drift" type="error" show-icon style="margin-bottom: 12px"
        message="当前 nftables 表与面板最近一次应用的规则不一致（可能有人手工改了规则或被其他工具重置）。重新应用面板规则可恢复。"
      />

      <a-alert
        v-if="managed.lastError" type="error" show-icon style="margin-bottom: 12px"
        :message="managed.lastError"
      />

      <a-alert
        v-if="needsApply" type="warning" show-icon style="margin-bottom: 12px"
        message="Agent 本地还没有面板下发的规则状态（可能刚重装或升级），当前防火墙未接管。请点右侧「应用规则」下发。"
      />

      <a-alert
        v-if="modeMismatch" type="warning" show-icon style="margin-bottom: 12px"
        :message="`面板保存的是「${modeLabel}」，但 Agent 当前仍运行「${managed.mode === 'managed' ? '完全托管' : '叠加封禁'}」。请应用规则让两者一致。`"
      />

      <a-row :gutter="[12, 12]">
        <a-col :xs="24" :lg="8">
          <a-card size="small" title="运行模式">
            <a-radio-group v-model:value="policy.mode" button-style="solid" class="mode-group" @change="onModeChange">
              <a-radio-button value="overlay">叠加封禁</a-radio-button>
              <a-radio-button value="managed">完全托管</a-radio-button>
            </a-radio-group>
            <div class="hint mode-desc">
              <template v-if="policy.mode === 'managed'">
                面板接管 INPUT 默认策略，可做端口放行/封禁；应用后进入倒计时确认。SSH、面板端口、回环、ICMP 与 DHCP 为不可变放行，动态封禁优先于它们。
                「云防火墙模式」可一键切换为公网默认拒绝、仅开放 22/80/443，内网来源自由访问。
              </template>
              <template v-else>
                保留系统防火墙现状，只叠加封禁。适合已有 ufw/firewalld/云安全组的主机。
              </template>
            </div>

            <div class="pol-row">
              <span class="pol-label">默认入站</span>
              <a-select
                v-model:value="policy.defaultInput" :options="inputOptions"
                :disabled="policy.mode !== 'managed'" style="width: 140px"
              />
            </div>
            <div class="pol-row">
              <span class="pol-label">内网放行</span>
              <a-switch v-model:checked="policy.allowPrivate" checked-children="开" un-checked-children="关" />
              <span class="hint">默认开</span>
            </div>
            <div class="hint pol-note">
              RFC1918、CGNAT、Docker 网段与 IPv6 ULA/链路本地来源在静态封禁前放行；动态封禁仍优先。
              主机直接暴露公网时，请确认上游已过滤伪造的私网源地址。
            </div>
            <div class="pol-row">
              <span class="pol-label">确认时限</span>
              <a-select v-model:value="policy.deadmanSeconds" :options="deadmanOptions" style="width: 140px" />
            </div>
            <div class="pol-row">
              <a-button type="primary" :loading="savingPolicy" @click="savePolicy">保存策略</a-button>
              <a-popconfirm
                title="切换为云防火墙模式？公网默认拒绝，仅放行 22/80/443；内网/Docker 来源始终放行。保存后需点「应用规则」。"
                ok-text="切换" cancel-text="取消" @confirm="presetCloud"
              >
                <a-button :loading="presetLoading">云防火墙模式</a-button>
              </a-popconfirm>
            </div>
            <div class="hint" style="margin-top: 4px">保存后点右侧「应用规则」才会下发。</div>
          </a-card>

          <a-card size="small" title="系统防火墙（只读）" style="margin-top: 12px">
            <a-descriptions :column="1" size="small">
              <a-descriptions-item label="后端">{{ backendLabel }}</a-descriptions-item>
              <a-descriptions-item label="状态">
                <a-tag :color="agent.active ? 'green' : 'default'">{{ agent.active ? '生效中' : '未检测到规则' }}</a-tag>
              </a-descriptions-item>
              <a-descriptions-item label="规则数">{{ agent.rules ?? '-' }}</a-descriptions-item>
              <a-descriptions-item label="面板状态">
                {{ statusLabel }}<span v-if="managed.revision"> · 版本 {{ managed.revision }}</span>
              </a-descriptions-item>
              <a-descriptions-item label="规则哈希">
                <span class="mono hash">{{ managed.hash ? managed.hash.slice(0, 16) : '-' }}</span>
              </a-descriptions-item>
            </a-descriptions>

            <a-collapse v-if="systemRules.length" ghost size="small" class="sys-rules">
              <a-collapse-panel key="1" :header="`查看系统规则（${systemRules.length} 行）`">
                <pre class="rule-pre mono">{{ systemRules.join('\n') }}</pre>
              </a-collapse-panel>
            </a-collapse>

            <div class="sys-actions">
              <a-popconfirm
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
        </a-col>

        <a-col :xs="24" :lg="16">
          <a-card size="small">
            <template #title>
              {{ cloudMode ? '开放端口' : '规则' }}
              <a-tag v-if="policy.dirty" color="orange" class="mini-tag">待应用</a-tag>
            </template>
            <template #extra>
              <a-space wrap>
                <a-button size="small" :disabled="!canEdit" @click="openAdd">
                  {{ cloudMode ? '开放端口' : '添加规则' }}
                </a-button>
                <a-popconfirm
                  :title="`应用后 ${policy.deadmanSeconds} 秒内需确认，否则自动回滚。确认应用？`"
                  ok-text="应用" cancel-text="取消" :disabled="!online" @confirm="apply"
                >
                  <a-button size="small" type="primary" :loading="applying" :disabled="!online">应用规则</a-button>
                </a-popconfirm>
              </a-space>
            </template>
            <a-table
              :data-source="rules" :columns="ruleCols" row-key="id" size="small"
              :pagination="false" :scroll="narrow ? { x: 560 } : undefined"
              :locale="{ emptyText: cloudMode ? '还没有开放端口；公网默认拒绝，仅 22/面板/内网可达' : (policy.mode === 'managed' ? '还没有规则；托管模式默认拒绝，请至少放行需要的端口' : '还没有规则；叠加模式只允许添加封禁规则') }"
            >
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'action'">
                  <a-tag :color="record.action === 'accept' ? 'green' : 'red'">
                    {{ record.action === 'accept' ? '放行' : '封禁' }}
                  </a-tag>
                  <a-tag v-if="record.direction === 'forward'" color="blue">转发</a-tag>
                </template>
                <template v-else-if="column.key === 'proto'">{{ protoLabel(record.proto) }}</template>
                <template v-else-if="column.key === 'port'">
                  <span class="mono">{{ portLabel(record) }}</span>
                </template>
                <template v-else-if="column.key === 'source'">
                  <span class="mono">{{ record.source || '所有' }}</span>
                </template>
                <template v-else-if="column.key === 'enabled'">
                  <a-switch size="small" :checked="record.enabled" :disabled="!canEdit" @change="(v: any) => toggleRule(record, v)" />
                </template>
                <template v-else-if="column.key === 'ops'">
                  <a-space>
                    <a-button size="small" type="link" :disabled="!canEdit" @click="openEdit(record)">编辑</a-button>
                    <a-popconfirm title="删除这条规则？" ok-text="删除" cancel-text="取消" @confirm="removeRule(record)">
                      <a-button size="small" type="link" danger :disabled="!canEdit">删除</a-button>
                    </a-popconfirm>
                  </a-space>
                </template>
              </template>
            </a-table>
            <div class="hint" style="margin-top: 8px">
              <template v-if="cloudMode">
                云防火墙语义：公网默认拒绝，仅下表放行端口可达；内网/Docker 来源始终放行（可在运行模式关闭）。
                SSH 22（及检测到的 SSH 端口）、面板端口、ICMP、DHCP 由不可变规则始终放行。
              </template>
              端口封禁会自动镜像到转发链（容器发布端口走 DNAT，INPUT 链看不到）。动态封禁（防御页）优先级最高，可覆盖 SSH/面板不可变放行。
              封禁优先于放行（安全默认）；需要「仅允许某来源访问」时，请用托管默认拒绝 + 该来源放行，而不是先全局封禁再放行。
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
      v-model:open="ruleOpen" :title="editingId ? '编辑规则' : '添加规则'"
      :confirm-loading="ruleSaving" :width="narrow ? '94vw' : 560" @ok="saveRule" ok-text="保存"
    >
      <a-form layout="vertical">
        <a-row :gutter="12">
          <a-col :xs="24" :sm="12">
            <a-form-item label="动作">
              <a-radio-group v-model:value="ruleForm.action" button-style="solid">
                <a-radio-button value="drop">封禁</a-radio-button>
                <a-radio-button value="accept" :disabled="policy.mode !== 'managed'">放行</a-radio-button>
              </a-radio-group>
            </a-form-item>
          </a-col>
          <a-col :xs="24" :sm="12">
            <a-form-item label="方向">
              <a-select v-model:value="ruleForm.direction" :options="directionOptions" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-row :gutter="12">
          <a-col :xs="24" :sm="8">
            <a-form-item label="协议">
              <a-select v-model:value="ruleForm.proto" :options="protoOptions" />
            </a-form-item>
          </a-col>
          <a-col :xs="12" :sm="8">
            <a-form-item label="端口（0=所有）">
              <a-input-number v-model:value="ruleForm.portLo" :min="0" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
          <a-col :xs="12" :sm="8">
            <a-form-item label="结束端口（可选）">
              <a-input-number v-model:value="ruleForm.portHi" :min="0" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-form-item label="来源（IPv4 / CIDR，留空=所有）">
          <a-input v-model:value="ruleForm.source" placeholder="如 203.0.113.10 或 10.0.0.0/8" allow-clear />
        </a-form-item>
        <a-form-item label="备注">
          <a-input v-model:value="ruleForm.note" placeholder="如：放行网站 / 关闭数据库公网访问" allow-clear />
        </a-form-item>
        <a-checkbox v-model:checked="ruleForm.enabled">启用这条规则</a-checkbox>
        <div v-if="ruleForm.action === 'accept' && policy.mode !== 'managed'" class="hint">
          叠加模式不能放行端口；请切换为托管模式，或在系统防火墙中放行。
        </div>
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { get, getQuiet, post, put, del, fmtTime } from '../api'

const props = defineProps<{
  hostId: number | null
  local: boolean
  online: boolean
  active: boolean
}>()

type Rule = {
  id: number
  hostId: number
  direction: string
  action: string
  proto: string
  portLo: number
  portHi: number
  source: string
  note: string
  enabled: boolean
  order: number
}

const loading = ref(false)
const savingPolicy = ref(false)
const presetLoading = ref(false)
const applying = ref(false)
const confirming = ref(false)
const rolling = ref(false)
const takingOver = ref(false)
const panicking = ref(false)
const ruleOpen = ref(false)
const ruleSaving = ref(false)
const editingId = ref(0)
const allowConflict = ref(false)
const narrow = ref(false)

const policy = reactive<any>({ mode: 'overlay', defaultInput: 'accept', deadmanSeconds: 300, allowPrivate: true, dirty: false })
const rules = ref<Rule[]>([])
const agent = ref<any>({})
const revisions = ref<any[]>([])
const loadedAt = ref(Date.now())
const nowTs = ref(Date.now())

const ruleForm = reactive<any>({
  action: 'drop', direction: 'input', proto: 'tcp',
  portLo: 0, portHi: 0, source: '', note: '', enabled: true,
})

const mode = computed(() => policy.mode || 'overlay')
const modeLabel = computed(() => mode.value === 'managed' ? '完全托管' : '叠加封禁')
const modeColor = computed(() => mode.value === 'managed' ? 'blue' : 'default')
const cloudMode = computed(() =>
  mode.value === 'managed' && policy.defaultInput === 'drop' && policy.allowPrivate !== false,
)
const managed = computed<any>(() => agent.value?.managed || {})
const pending = computed(() => managed.value.status === 'pending')
const drift = computed(() => !!agent.value?.drift)
const needsApply = computed(() =>
  props.online && !props.local && managed.value.status === 'none' && rules.value.length > 0,
)
const modeMismatch = computed(() =>
  props.online && !!managed.value.mode && managed.value.mode !== mode.value,
)
const systemRules = computed<string[]>(() => Array.isArray(agent.value?.systemRules) ? agent.value.systemRules : [])
const canEdit = computed(() => props.online && !props.local)

const statusLabel = computed(() => {
  switch (managed.value.status) {
    case 'pending': return '待确认'
    case 'confirmed': return '已生效'
    case 'rolled_back': return '已回滚'
    case 'failed': return '应用失败'
    case 'disabled': return '已停用'
    case 'unknown': return 'Agent 离线'
    default: return '未应用'
  }
})
const statusColor = computed(() => {
  switch (managed.value.status) {
    case 'pending': return 'orange'
    case 'confirmed': return 'green'
    case 'rolled_back': return 'default'
    case 'failed': return 'red'
    case 'disabled': return 'red'
    default: return 'default'
  }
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

const inputOptions = [
  { label: '放行（accept）', value: 'accept' },
  { label: '拒绝（drop）', value: 'drop' },
]
const deadmanOptions = [
  { label: '1 分钟', value: 60 },
  { label: '3 分钟', value: 180 },
  { label: '5 分钟', value: 300 },
  { label: '10 分钟', value: 600 },
  { label: '30 分钟', value: 1800 },
]
const protoOptions = [
  { label: 'tcp', value: 'tcp' },
  { label: 'udp', value: 'udp' },
  { label: 'tcp/udp', value: 'tcp/udp' },
  { label: '全部协议', value: 'any' },
]
const directionOptions = [
  { label: '入站（INPUT）', value: 'input' },
  { label: '转发（FORWARD）', value: 'forward' },
]

const ruleCols = [
  { title: '动作', key: 'action', width: 84 },
  { title: '协议', key: 'proto', width: 60 },
  { title: '端口', key: 'port', width: 84 },
  { title: '来源', key: 'source', width: 104 },
  { title: '备注', dataIndex: 'note', key: 'note', ellipsis: true },
  { title: '启用', key: 'enabled', width: 50 },
  { title: '操作', key: 'ops', width: 104 },
]
const revCols = [
  { title: '时间', key: 'time', width: 170 },
  { title: '版本', dataIndex: 'revision', key: 'revision', width: 140 },
  { title: '状态', key: 'status', width: 90 },
  { title: '错误', key: 'error', ellipsis: true },
]

const protoLabel = (p: string) => p === 'any' ? '全部' : p
const portLabel = (r: Rule) => {
  if (!r.portLo) return '所有'
  return r.portHi && r.portHi !== r.portLo ? `${r.portLo}-${r.portHi}` : String(r.portLo)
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
  agent.value = st.agent || {}
  loadedAt.value = Date.now()
}

const load = async () => {
  if (!props.hostId || props.local) return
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
  if (!props.hostId || props.local) return
  try {
    const st = await getQuiet<any>(`/api/hosts/${props.hostId}/firewall/state`)
    // 轮询只刷新 Agent 实际状态，不覆盖用户正在编辑的策略/规则草稿
    if (st?.agent) {
      agent.value = st.agent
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

const onModeChange = (e: any) => {
  const m = e?.target?.value
  if (m === 'overlay') policy.defaultInput = 'accept'
  else if (policy.defaultInput !== 'drop') policy.defaultInput = 'drop'
}

const savePolicy = async () => {
  savingPolicy.value = true
  try {
    const cfg = await put<any>(`/api/hosts/${props.hostId}/firewall/policy`, {
      mode: policy.mode, defaultInput: policy.defaultInput,
      deadmanSeconds: policy.deadmanSeconds, allowPrivate: policy.allowPrivate,
    })
    applyState({ policy: cfg.policy, rules: cfg.rules, agent: agent.value })
    message.success('策略已保存，点「应用规则」下发')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '保存失败')
  } finally { savingPolicy.value = false }
}

const presetCloud = async () => {
  presetLoading.value = true
  try {
    const cfg = await post<any>(`/api/hosts/${props.hostId}/firewall/preset/cloud`)
    applyState({ policy: cfg.policy, rules: cfg.rules, agent: agent.value })
    message.success('已切换为云防火墙模式，点「应用规则」下发')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '切换失败')
  } finally { presetLoading.value = false }
}

const openAdd = () => {
  editingId.value = 0
  Object.assign(ruleForm, {
    action: mode.value === 'managed' ? 'accept' : 'drop',
    direction: 'input', proto: 'tcp', portLo: 0, portHi: 0, source: '', note: '', enabled: true,
  })
  ruleOpen.value = true
}
const openEdit = (r: Rule) => {
  editingId.value = r.id
  Object.assign(ruleForm, {
    action: r.action, direction: r.direction, proto: r.proto,
    portLo: r.portLo, portHi: r.portHi, source: r.source, note: r.note, enabled: r.enabled,
  })
  ruleOpen.value = true
}
const saveRule = async () => {
  if (ruleForm.action === 'accept' && ruleForm.direction === 'forward') {
    message.warning('转发链当前只支持封禁规则，请把方向改为入站或把动作改为封禁')
    return
  }
  if (ruleForm.action === 'drop' && !ruleForm.portLo && !String(ruleForm.source || '').trim()) {
    message.warning('封禁所有入站请直接切换「默认入站=拒绝」，不要用空端口+空来源的规则')
    return
  }
  if (ruleForm.portHi && ruleForm.portLo && ruleForm.portHi < ruleForm.portLo) {
    message.warning('结束端口不能小于起始端口')
    return
  }
  ruleSaving.value = true
  try {
    const payload = { ...ruleForm, portLo: ruleForm.portLo || 0, portHi: ruleForm.portHi || 0 }
    if (editingId.value) {
      await put(`/api/hosts/${props.hostId}/firewall/rules/${editingId.value}`, payload)
    } else {
      await post(`/api/hosts/${props.hostId}/firewall/rules`, payload)
    }
    ruleOpen.value = false
    message.success('规则已保存，点「应用规则」下发')
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '保存失败')
  } finally { ruleSaving.value = false }
}
const toggleRule = async (r: Rule, enabled: boolean) => {
  try {
    await put(`/api/hosts/${props.hostId}/firewall/rules/${r.id}`, { ...r, enabled })
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '更新失败')
  }
}
const removeRule = async (r: Rule) => {
  try {
    await del(`/api/hosts/${props.hostId}/firewall/rules/${r.id}`)
    message.success('已删除，点「应用规则」下发')
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '删除失败')
  }
}

const apply = async () => {
  applying.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/apply`, { allowConflict: allowConflict.value })
    message.success('已下发，请在倒计时内确认，否则自动回滚')
    applyState({ agent: r.agent, policy, rules: rules.value })
    await load()
    await loadRevisions()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '应用失败')
  } finally { applying.value = false }
}
const confirmApply = async () => {
  confirming.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/confirm`, { revision: Number(managed.value.revision) || 0 })
    applyState({ agent: r, policy, rules: rules.value })
    message.success('已确认生效')
    await loadRevisions()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '确认失败')
  } finally { confirming.value = false }
}
const rollback = async () => {
  rolling.value = true
  try {
    const r = await post<any>(`/api/hosts/${props.hostId}/firewall/rollback`)
    applyState({ agent: r, policy, rules: rules.value })
    message.success('已回滚')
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
.fw-title { font-size: 15px; font-weight: 600; color: var(--color-ink); display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.hint { font-size: 12px; color: var(--color-slate); margin-top: 2px; line-height: 1.5; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.mode-group { margin-bottom: 4px; }
.mode-desc { margin-bottom: 12px; }
.pol-row { display: flex; align-items: center; gap: 10px; margin-top: 10px; flex-wrap: wrap; }
.pol-note { margin: 2px 0 0 74px; }
.pol-label { font-size: 12px; color: var(--color-slate); width: 64px; flex: none; }
.sys-actions { display: flex; gap: 8px; flex-wrap: wrap; margin-top: 10px; }
.sys-rules { margin-top: 8px; }
.rule-pre { max-height: 220px; overflow: auto; margin: 0; padding: 8px; border-radius: 6px; background: rgba(15, 23, 42, .06); font-size: 11px; line-height: 1.5; white-space: pre-wrap; }
.hash { font-size: 11px; }
.mini-tag { font-size: 10px; margin-left: 6px; }
.conflict-check { font-size: 12px; }
</style>
