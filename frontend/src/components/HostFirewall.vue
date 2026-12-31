<template>
  <div class="fw-pane">
    <a-alert
      v-if="local && agent.nftAvailable === false" type="error" show-icon
      :message="t('hosts.firewall.localUnavailable')"
    />
    <a-alert
      v-else-if="!online" type="warning" show-icon
      :message="t('hosts.firewall.offline')"
    />

    <template v-if="!local || agent.nftAvailable !== false">
      <div class="fw-head">
        <div>
          <div class="fw-title">
            <span>{{ t('hosts.firewall.title') }}</span>
            <a-switch
              :checked="policy.enabled" :loading="applying" :disabled="!canToggle"
              :checked-children="t('hosts.common.on')" :un-checked-children="t('hosts.common.off')" @change="onToggleEnabled"
            />
            <a-tooltip :title="statusTip">
              <a-tag :color="statusColor" class="status-pill">{{ statusLabel }}</a-tag>
            </a-tooltip>
            <a-tag v-if="drift" color="red">{{ t('hosts.firewall.drift') }}</a-tag>
            <a-tag v-if="policy.dirty" color="orange">{{ t('hosts.firewall.dirty') }}</a-tag>
          </div>
          <div class="hint">
            {{ t('hosts.firewall.hintBefore') }}<span class="mono">inet zjpanel</span>{{ t('hosts.firewall.hintAfter') }}
          </div>
        </div>
        <a-space wrap>
          <a-button size="small" :disabled="!canEdit" @click="review()">{{ t('fw.manage') }}</a-button>
          <a-button size="small" :loading="loading" @click="load">{{ t('common.refresh') }}</a-button>
        </a-space>
      </div>

      <!-- 待确认倒计时（刷新页面/接管后遗留的 pending） -->
      <a-alert
        v-if="pending" type="warning" show-icon style="margin-bottom: 12px"
        :message="t('hosts.firewall.pendingConfirm', { seconds: pendingLeft })"
      >
        <template #action>
          <a-space>
            <a-button size="small" type="primary" :loading="confirming" :disabled="!canConfirm" @click="confirmApply">{{ t('hosts.firewall.confirmApply') }}</a-button>
            <a-button size="small" danger :loading="rolling" :disabled="!canRollback" @click="rollback">{{ t('hosts.firewall.rollbackNow') }}</a-button>
          </a-space>
        </template>
      </a-alert>

      <a-alert
        v-if="agent.conflict" type="warning" show-icon style="margin-bottom: 12px"
        :message="t('hosts.firewall.conflict', { detail: agent.conflictDetail || t('hosts.firewall.conflictDefault') })"
      >
        <template #action>
          <a-checkbox v-model:checked="allowConflict" class="conflict-check">{{ t('hosts.firewall.allowConflict') }}</a-checkbox>
        </template>
      </a-alert>

      <a-alert
        v-if="drift" type="error" show-icon style="margin-bottom: 12px"
        :message="t('hosts.firewall.driftAlert')"
      />

      <a-alert
        v-if="managed.lastError" type="error" show-icon style="margin-bottom: 12px"
        :message="managed.lastError"
      />

      <a-alert
        v-if="portForwardError" type="warning" show-icon closable style="margin-bottom: 12px"
        :message="t('hosts.firewall.portForwardError', { error: portForwardError })"
        @close="portForwardError = ''"
      />

      <a-alert
        v-if="agent.outdated" type="warning" show-icon style="margin-bottom: 12px"
        :message="t('hosts.firewall.outdated', { version: agent.version, min: agent.minVersion })"
      />

      <a-alert
        v-else-if="agent.upgradeRequired" type="warning" show-icon style="margin-bottom: 12px"
        :message="t('hosts.firewall.upgradeProtocol')"
      />
      <a-alert
        v-if="needsApply" type="warning" show-icon style="margin-bottom: 12px"
        :message="t('hosts.firewall.needsApply')"
      />

      <a-alert
        v-else-if="!pending && online && unverified" type="warning" show-icon style="margin-bottom: 12px"
        :message="t('hosts.firewall.stale')"
      />
      <a-alert v-if="panelMismatch" type="warning" show-icon
        :message="t('fw.panelMismatch', { port: panelPort || agent.effective?.panelPort })" />
      <EffectivePolicy :effective="online && !drift ? agent.effective : null" :bound="agent.bound || {}"
        :pending="pending" :chain="agent.forwardChain" :protected-ports="protectedPorts" />
      <a-row :gutter="[12, 12]">
        <a-col :xs="24" :lg="9">
          <a-card size="small" :title="t('hosts.firewall.baseline')">
            <a-descriptions :column="1" size="small" class="base-desc">
              <a-descriptions-item :label="t('hosts.firewall.protectedPorts')">
                <a-space wrap size="[4, 4]">
                  <a-tag v-for="p in protectedPorts" :key="p" color="blue" class="mono">TCP {{ p }}</a-tag>
                  <span v-if="!protectedPorts.length">—</span>
                  <span v-if="panelPort" class="hint">{{ t('fw.panelEntry', { port: panelPort }) }}</span>
                  <span class="hint">{{ t('hosts.firewall.protectedPortsHint') }}</span>
                  <span v-if="managed.enabled && !managed.protectedKnown" class="hint">{{ t('hosts.firewall.estimatedPorts') }}</span>
                </a-space>
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.internalNetworks')">
                <span class="hint">{{ t('hosts.firewall.internalNetworksHint') }}</span>
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.portForwardAllows')">
                <div class="pf-allows">
                  <a-space wrap size="[4, 4]">
                    <a-tag
                      v-for="(a, i) in portForwardAllows" :key="i"
                      :color="a.openToInternet ? 'red' : 'default'" class="mono"
                      :title="a.openToInternet ? t('hosts.firewall.portForwardAllowsHint') : (a.sourceCidrs || []).join(', ')"
                    >
                      {{ protoLabel(a.protocol) }} {{ a.listenPort }}
                    </a-tag>
                    <span v-if="!portForwardAllows.length" class="hint">{{ t('hosts.firewall.portForwardNone') }}</span>
                  </a-space>
                  <div class="hint">{{ t('hosts.firewall.portForwardAllowsHint') }}</div>
                </div>
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.conntrack')">
                <span class="hint">{{ t('hosts.firewall.conntrackHint') }}</span>
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.antiSpoof')">
                <a-tag :color="antiColor">{{ antiLabel }}</a-tag>
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.confirmTimeout')">
                <span class="hint">{{ t('hosts.firewall.confirmTimeoutHint', { seconds: policy.confirmTimeoutSec || 180 }) }}</span>
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.ruleHash')">
                <span class="mono hash">{{ managed.hash ? managed.hash.slice(0, 16) : '-' }}</span>
              </a-descriptions-item>
            </a-descriptions>

            <a-collapse v-if="systemRules.length" ghost size="small" class="sys-rules">
              <a-collapse-panel key="1" :header="t('hosts.firewall.systemRulesHeader', { backend: agent.backend || t('hosts.firewall.notDetected'), count: systemRules.length })">
                <pre class="rule-pre mono">{{ systemRules.join('\n') }}</pre>
              </a-collapse-panel>
            </a-collapse>

            <div class="sys-actions">
              <a-popconfirm
                v-if="!local"
                :title="t('hosts.firewall.takeoverConfirm')"
                :ok-text="t('hosts.firewall.takeover')" :cancel-text="t('common.cancel')" @confirm="doTakeover"
              >
                <a-button size="small" danger :loading="takingOver" :disabled="!online">{{ t('hosts.firewall.takeoverButton') }}</a-button>
              </a-popconfirm>
              <a-popconfirm
                :title="t('hosts.firewall.panicConfirm')"
                :ok-text="t('hosts.common.stop')" :cancel-text="t('common.cancel')" @confirm="doPanic"
              >
                <a-button size="small" type="text" danger :loading="panicking" :disabled="!online">{{ t('hosts.firewall.panicButton') }}</a-button>
              </a-popconfirm>
            </div>
          </a-card>

          <a-card size="small" :title="t('hosts.firewall.runtime')" style="margin-top: 12px">
            <a-descriptions :column="1" size="small">
              <a-descriptions-item :label="t('hosts.firewall.backend')">{{ backendLabel }}</a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.ruleCount')">{{ agent.rules ?? '-' }}</a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.panelPolicy')">
                {{ statusLabel }}<span v-if="managed.revision">{{ t('hosts.firewall.revisionHash', { n: managed.revision }) }}</span>
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.appliedRevision')">
                {{ managed.appliedRevision ? '#' + managed.appliedRevision : '-' }}
              </a-descriptions-item>
              <a-descriptions-item :label="t('hosts.firewall.dynamicBan')">
                <span class="hint">{{ t('hosts.firewall.bansActive', { n: bans.length }) }}</span>
              </a-descriptions-item>
            </a-descriptions>
          </a-card>
        </a-col>

        <a-col :xs="24" :lg="15">
          <a-card size="small">
            <template #title>
              {{ t('hosts.firewall.whitelist') }}
              <a-tag v-if="unverified || pending || !online" color="orange" class="mini-tag">{{ t('hosts.firewall.expected') }}</a-tag>
              <a-tag v-else-if="policy.enabled && managed.status === 'active'" color="green" class="mini-tag">{{ t('hosts.firewall.defaultDeny') }}</a-tag>
              <a-tag v-else color="default" class="mini-tag">{{ t('hosts.firewall.notEnabled') }}</a-tag>
            </template>
            <template #extra>
              <a-space wrap>
                <a-button size="small" type="primary" :disabled="!canEdit" :loading="applying" @click="openAdd">
                  {{ t('hosts.firewall.addPort') }}
                </a-button>
                <a-button size="small" :loading="applying" :disabled="!canEdit" @click="review()">{{ t('hosts.firewall.applyNow') }}</a-button>
              </a-space>
            </template>
            <!-- 手机端：规则改成卡片，开关与操作不再藏在横向滚动之后 -->
            <div v-if="narrow" class="rule-cards">
              <div v-for="r in rules" :key="r.id" class="rule-card">
                <div class="rule-card-top">
                  <div class="rule-card-title">
                    <a-tag>{{ protoLabel(r.protocol) }}</a-tag>
                    <span class="mono rule-port">{{ r.portSpec || t('hosts.firewall.allPorts') }}</span>
                  </div>
                  <a-switch size="small" :checked="r.enabled" :disabled="!canEdit" @change="(v: any) => toggleRule(r, v)" />
                </div>
                <div class="rule-card-meta">
                  <span class="hint">{{ t('hosts.firewall.source') }}</span>
                  <span class="mono">{{ r.sourceCidr ? splitSources(r.sourceCidr).join(', ') : t('hosts.firewall.allPublic') }}</span>
                </div>
                <div v-if="r.comment" class="rule-card-meta">
                  <span class="hint">{{ t('hosts.firewall.comment') }}</span>
                  <span>{{ r.comment }}</span>
                </div>
                <div class="rule-card-actions">
                  <a-button size="small" type="link" :disabled="!canEdit" @click="openEdit(r)">{{ t('common.edit') }}</a-button>
                  <a-popconfirm :title="t('hosts.firewall.deleteConfirm')" :ok-text="t('common.delete')" :cancel-text="t('common.cancel')" @confirm="removeRule(r)">
                    <a-button size="small" type="link" danger :disabled="!canEdit">{{ t('common.delete') }}</a-button>
                  </a-popconfirm>
                </div>
              </div>
              <a-empty v-if="!rules.length" :description="t('hosts.firewall.noRules')" />
            </div>
            <a-table
              v-else
              :data-source="rules" :columns="ruleCols" row-key="id" size="small"
              :pagination="false"
              :locale="{ emptyText: t('hosts.firewall.noRules') }"
            >
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'protocol'">
                  <a-tag>{{ protoLabel(record.protocol) }}</a-tag>
                </template>
                <template v-else-if="column.key === 'port'">
                  <span class="mono">{{ record.portSpec || t('hosts.firewall.allPorts') }}</span>
                </template>
                <template v-else-if="column.key === 'source'">
                  <span v-if="!record.sourceCidr" class="source-empty">{{ t('hosts.firewall.allPublic') }}</span>
                  <a-tooltip v-else placement="topLeft" :overlay-style="{ maxWidth: '420px' }">
                    <template #title>
                      <div class="source-tip mono">
                        <div v-for="s in splitSources(record.sourceCidr)" :key="s">{{ s }}</div>
                      </div>
                    </template>
                    <a-tag v-if="splitSources(record.sourceCidr).length > 1" class="source-count">
                      {{ t('hosts.firewall.sourceCount', { n: splitSources(record.sourceCidr).length }) }}
                    </a-tag>
                    <span v-else class="source-cell mono">{{ splitSources(record.sourceCidr)[0] }}</span>
                  </a-tooltip>
                </template>
                <template v-else-if="column.key === 'enabled'">
                  <a-switch size="small" :checked="record.enabled" :disabled="!canEdit" @change="(v: any) => toggleRule(record, v)" />
                </template>
                <template v-else-if="column.key === 'ops'">
                  <a-space>
                    <a-button size="small" type="link" :disabled="!canEdit" @click="openEdit(record)">{{ t('common.edit') }}</a-button>
                    <a-popconfirm :title="t('hosts.firewall.deleteConfirm')" :ok-text="t('common.delete')" :cancel-text="t('common.cancel')" @confirm="removeRule(record)">
                      <a-button size="small" type="link" danger :disabled="!canEdit">{{ t('common.delete') }}</a-button>
                    </a-popconfirm>
                  </a-space>
                </template>
                <template v-else-if="column.key === 'comment'">
                  <span :title="record.comment">{{ record.comment || '-' }}</span>
                </template>
              </template>
            </a-table>
            <div class="hint" style="margin-top: 8px">
              {{ t('hosts.firewall.applyHint', { seconds: policy.confirmTimeoutSec || 180 }) }}
            </div>
          </a-card>

          <a-card size="small" :title="t('fw.history')" style="margin-top: 12px">
            <a-table
              :data-source="revisions" :columns="revCols" row-key="id" size="small"
              :pagination="{ pageSize: 8, hideOnSinglePage: true, showSizeChanger: false }" :scroll="{ x: 560 }" :locale="{ emptyText: t('hosts.firewall.noHistory') }"
            >
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'revision'">
                  <a-button size="small" type="link" @click="showVersion(record.revision)">#{{ record.revision }}</a-button>
                  <div v-if="record.restoredFrom" class="hint">{{ t('fw.restoreFrom', { n: record.restoredFrom }) }}</div>
                </template>
                <template v-if="column.key === 'time'">{{ fmtDateTime(record.createdAt) }}</template>
                <template v-else-if="column.key === 'status'">
                  <a-tag :color="revColor(record.status)">{{ revLabel(record.status) }}</a-tag>
                  <div v-if="record.checkStatus" class="hint">{{ t(record.checkStatus === 'online' ? 'fw.checkPass' : 'fw.checkFail') }} {{ record.checkCode || '' }}</div>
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

    <FirewallPreview v-if="preview && hostId" :before="preview.before" :candidate="preview.candidate"
      :restore="preview.restore" :host-id="hostId" :ssh="detectedSSH" :panel="panelPort" :bound="agent.bound || {}"
      :advanced="advanced" :busy="applying" :stale="unverified" :applied="!drift ? agent.effective : null"
      :previous-restricted="previousRestricted" @apply="applyAll" @close="preview = undefined" />
    <VersionReview v-if="historyVersion && hostId" :host-id="hostId" :current="currentBundle" :version="historyVersion"
      :revisions="revisions.map(r => r.revision)" :can-restore="canEdit" @close="historyVersion = undefined" @restore="restoreVersion" />
    <a-modal
      v-model:open="ruleOpen" :title="editingId ? t('hosts.firewall.editRule') : t('hosts.firewall.addRule')"
      :confirm-loading="applying" :width="narrow ? '94vw' : 560" @ok="saveRule" :ok-text="t('fw.preview')"
    >
      <a-form layout="vertical">
        <a-row :gutter="12">
          <a-col :xs="24" :sm="12">
            <a-form-item :label="t('hosts.firewall.protocol')">
              <a-select v-model:value="ruleForm.protocol" :options="protoOptions" />
            </a-form-item>
          </a-col>
          <a-col :xs="24" :sm="12">
            <a-form-item :label="t('hosts.firewall.portLabel')">
              <a-input v-model:value="ruleForm.portSpec" :placeholder="t('hosts.firewall.portPlaceholder')" allow-clear />
            </a-form-item>
          </a-col>
        </a-row>
        <a-form-item :label="t('hosts.firewall.sourceLabel')">
          <a-textarea
            v-model:value="ruleForm.sourceCidr" :rows="2" allow-clear
            :placeholder="t('hosts.firewall.sourcePlaceholder')"
          />
        </a-form-item>
        <a-form-item :label="t('hosts.firewall.comment')">
          <a-input v-model:value="ruleForm.comment" :placeholder="t('hosts.firewall.commentPlaceholder')" allow-clear />
        </a-form-item>
        <a-checkbox v-model:checked="ruleForm.enabled">{{ t('hosts.firewall.enableRule') }}</a-checkbox>
        <a-alert
          v-if="proxyHint" type="info" show-icon class="proxy-hint"
          :message="proxyHint"
        />
        <div class="hint" style="margin-top: 8px">
          {{ t('hosts.firewall.sourceHint') }}
        </div>
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { usePageVisible, usePolling } from '../composables/usePolling'
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { get, getQuiet, post } from '../api'
import { fmtDateTime } from '../utils/format'
import { copyBundle, defaults, protoLabel, type Rule, type Bundle, type Version } from './firewall/policy'
import EffectivePolicy from './firewall/EffectivePolicy.vue'
import FirewallPreview from './firewall/FirewallPreview.vue'
import VersionReview from './firewall/VersionReview.vue'

const { t } = useI18n()

const props = defineProps<{
  hostId: number | null
  local: boolean
  online: boolean
  active: boolean
}>()

const preview = ref<{ before: Bundle; candidate: Bundle; base: number; restore: number }>()
const historyVersion = ref<Version>()
const panelPort = ref(0)
const advanced = ref(false)
const previousRestricted = ref(false)
const currentBundle = computed(() => copyBundle(policy, rules.value))
const detectedSSH = computed<number[]>(() => agent.value.detectedSSH || [22])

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
const portForwardAllows = ref<any[]>([])
const portForwardError = ref('')

const policy = reactive<any>({ settings: defaults(), enabled: false, confirmTimeoutSec: 180, revision: 0, appliedRevision: 0, status: 'disabled', dirty: false })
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
const needsApply = computed(() => props.online && managed.value.status === 'none' && (policy.enabled || policy.revision > 0))
const unverified = computed(() => !!agent.value?.statusError || drift.value || policy.dirty || needsApply.value ||
  (managed.value.status === 'active' && (!managed.value.protocolScoped || agent.value?.upgradeRequired)) ||
  (!pending.value && policy.revision > 0 && managed.value.appliedRevision !== policy.revision))
const canToggle = computed(() => props.online && !pending.value && !agent.value?.statusError && !loading.value && !applying.value && !confirming.value && !rolling.value &&
  !(props.local && agent.value?.nftAvailable === false) && (!agent.value?.upgradeRequired || policy.enabled))
const canEdit = computed(() => canToggle.value && !agent.value?.upgradeRequired)
// 手动确认/回滚：等待自动流程、漂移或版本不一致时禁用，避免与自动确认竞态。
const canConfirm = computed(() => props.online && pending.value && !applying.value && !confirming.value && !rolling.value &&
  !drift.value && !agent.value?.statusError && agent.value?.nftAvailable !== false &&
  (!agent.value?.upgradeRequired || !policy.enabled) &&
  managed.value.revision === policy.revision && managed.value.revision > 0)
const canRollback = computed(() => props.online && pending.value && !applying.value && !confirming.value && !rolling.value)
const systemRules = computed<string[]>(() => Array.isArray(agent.value?.systemRules) ? agent.value.systemRules : [])
const bans = computed<any[]>(() => Array.isArray(agent.value?.bans) ? agent.value.bans : [])
const protectedPorts = computed<number[]>(() => {
  const list = managed.value?.protectedTcpPorts
  return Array.isArray(list) ? list : managed.value?.protectedKnown ? [] : detectedSSH.value
})
const panelMismatch = computed(() => {
  if (!props.online || drift.value || !managed.value.enabled) return false
  if (agent.value.effective) return agent.value.effective.panelPort !== panelPort.value
  // 旧版 Agent 没有完整执行快照，仍可从已记录的自动保护端口发现同机入口缺失。
  return panelPort.value > 0 && managed.value.protectedKnown && !protectedPorts.value.includes(panelPort.value)
})
const antiLabel = computed(() => {
  const a = agent.value?.antiSpoof
  if (!a) return t('hosts.firewall.antiProbing')
  if (a.mode === 'vpc') return t('hosts.firewall.antiVpc')
  if (a.mode === 'filter' && a.enabled) return t('hosts.firewall.antiEnabled', { iface: a.interface })
  return t('hosts.firewall.antiNone')
})
const antiColor = computed(() => {
  const a = agent.value?.antiSpoof
  if (!a) return 'default'
  if (a.mode === 'vpc') return 'geekblue'
  return a.enabled ? 'green' : 'default'
})

const statusLabel = computed(() => {
  if (!props.online) return t('hosts.firewall.agentOffline')
  if (managed.value.status === 'rolled_back' || policy.status === 'rolled_back') return t('hosts.firewall.rolledBackState')
  if (policy.status === 'failed') return t('hosts.firewall.failedState')
  if (unverified.value) return t('hosts.firewall.unverified')
  switch (managed.value.status) {
    case 'pending_confirm': return pending.value ? t('hosts.firewall.verifyingSeconds', { seconds: pendingLeft.value }) : t('hosts.firewall.verifying')
    case 'active': return t('hosts.firewall.activeRevision', { n: managed.value.appliedRevision || managed.value.revision || 1 })
    case 'disabled': return t('hosts.firewall.disabledState')
    case 'rolled_back': return t('hosts.firewall.rolledBackState')
    case 'failed': return t('hosts.firewall.failedState')
    case 'unknown': return t('hosts.firewall.agentOffline')
    default: return t('hosts.firewall.notApplied')
  }
})
const statusColor = computed(() => {
  if (!props.online) return 'default'
  if (unverified.value) return 'orange'
  switch (managed.value.status) {
    case 'pending_confirm': return 'orange'
    case 'active': return 'green'
    case 'rolled_back': return 'gold'
    case 'failed': return 'red'
    default: return 'default'
  }
})
const statusTip = computed(() => {
  if (unverified.value) return t('hosts.firewall.stale')
  if (managed.value.status === 'active') {
    return t('hosts.firewall.tipActive', {
      hash: managed.value.hash || '-',
      n: managed.value.appliedRevision || managed.value.revision,
    })
  }
  if (managed.value.status === 'disabled') return t('hosts.firewall.tipDisabled')
  if (managed.value.status === 'pending_confirm') return t('hosts.firewall.tipPending')
  return ''
})
const backendLabel = computed(() => {
  const b = String(agent.value?.backend || '')
  if (b === 'nftables') return 'nftables'
  if (b === 'ufw') return 'ufw'
  if (b === 'firewalld') return 'firewalld'
  if (b === 'iptables') return 'iptables'
  return t('hosts.firewall.notDetected')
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
    return t('hosts.firewall.proxyHint', { port: p })
  }
  return ''
})

const protoOptions = [
  { label: 'TCP', value: 'tcp' },
  { label: 'UDP', value: 'udp' },
  { label: 'TCP + UDP', value: 'both' },
]
const ruleCols = computed(() => [
  { title: t('hosts.firewall.protocol'), key: 'protocol', width: 78 },
  { title: t('hosts.firewall.port'), key: 'port', width: 110 },
  { title: t('hosts.firewall.source'), key: 'source', width: 140 },
  { title: t('hosts.firewall.comment'), key: 'comment', ellipsis: true },
  { title: t('hosts.firewall.enabled'), key: 'enabled', width: 56 },
  { title: t('common.actions'), key: 'ops', width: 110 },
])
const revCols = computed(() => [
  { title: t('common.time'), key: 'time', width: 170 },
  { title: t('common.version'), dataIndex: 'revision', key: 'revision', width: 100 },
  { title: t('common.status'), key: 'status', width: 90 },
  { title: t('common.error'), key: 'error', ellipsis: true },
])

const splitSources = (spec: string) => String(spec || '').split(/[,;\s]+/).map(s => s.trim()).filter(Boolean)
const portFromSpec = (spec: string) => {
  const s = String(spec || '').trim()
  if (!s) return 0
  const first = s.split('-')[0].trim()
  const n = Number(first)
  return Number.isInteger(n) && n > 0 ? n : 0
}
const revLabel = (s: string) => ({
  applying: t('hosts.firewall.revApplying'), pending: t('hosts.firewall.revPending'), confirmed: t('hosts.firewall.revConfirmed'),
  rolled_back: t('hosts.firewall.revRolledBack'), failed: t('hosts.firewall.revFailed'),
} as any)[s] || s
const revColor = (s: string) => ({
  applying: 'blue', pending: 'orange', confirmed: 'green', rolled_back: 'default', failed: 'red',
} as any)[s] || 'default'

const applyState = (st: any) => {
  if (!st) return
  if (st.policy) Object.assign(policy, st.policy)
  panelPort.value = st.panelPort || 0
  advanced.value = !!st.advanced
  previousRestricted.value = !!st.previousManagementRestricted
  if ('rules' in st) rules.value = Array.isArray(st.rules) ? st.rules : []
  if ('proxiedPorts' in st && Array.isArray(st.proxiedPorts)) proxiedPorts.value = st.proxiedPorts
  if (Array.isArray(st.portForwardAllows)) portForwardAllows.value = st.portForwardAllows
  agent.value = st.agent || {}
  loadedAt.value = Date.now()
}

let stateRequest = 0
const load = async () => {
  const request = ++stateRequest
  const hostId = props.hostId
  if (!hostId) return
  loading.value = true
  try {
    const st = await get<any>(`/api/hosts/${hostId}/firewall/state`)
    if (request !== stateRequest || hostId !== props.hostId) return
    applyState(st)
    await loadRevisions()
  } catch (e: any) {
    if (request !== stateRequest || hostId !== props.hostId) return
    agent.value = { statusError: true }
    message.error(e?.response?.data?.error || t('hosts.firewall.loadFailed'))
  } finally {
    if (request === stateRequest) loading.value = false
  }
}

let quietBusy = false
const loadQuiet = async () => {
  const hostId = props.hostId
  if (!hostId || quietBusy || loading.value || applying.value || confirming.value || rolling.value) return
  quietBusy = true
  const request = ++stateRequest
  try {
    const st = await getQuiet<any>(`/api/hosts/${hostId}/firewall/state`)
    if (request !== stateRequest || hostId !== props.hostId || applying.value) return
    // 草稿在 ruleForm 内，不能把其他客户端的新版本号和本地旧列表拼成已生效状态。
    if (!ruleOpen.value && !preview.value) applyState(st)
    else {
      agent.value = st.agent || {}
      loadedAt.value = Date.now()
      if (st.policy?.revision !== policy.revision || st.policy?.dirty) policy.dirty = true
    }
  } catch {
    if (request === stateRequest && hostId === props.hostId) agent.value = { statusError: true }
  } finally {
    quietBusy = false
  }
}

const loadRevisions = async () => {
  const hostId = props.hostId
  if (!hostId) return
  try {
    const list = await getQuiet<any[]>(`/api/hosts/${hostId}/firewall/revisions?limit=100`)
    if (hostId !== props.hostId) return
    revisions.value = Array.isArray(list) ? list : []
  } catch { /* ignore */ }
}

function review(candidate = currentBundle.value, restore = 0) {
  preview.value = { before: currentBundle.value, candidate, base: policy.revision, restore }
}
async function showVersion(revision: number) {
  const id = props.hostId
  try {
    const version = await get<Version>(`/api/hosts/${id}/firewall/revisions/${revision}`)
    if (id === props.hostId) historyVersion.value = version
  } catch { /* 请求层显示原因 */ }
}
function restoreVersion() {
  if (!historyVersion.value) return
  review(historyVersion.value, historyVersion.value.revision)
  historyVersion.value = undefined
}

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))

// 预览持有不可变的基准版本；服务端在锁内检查该版本并重新读取恢复快照。
const applyAll = async (draft: Bundle, managementAck: boolean) => {
  const hostId = props.hostId
  const change = preview.value
  if (!hostId || applying.value || !change) return
  const base = `/api/hosts/${hostId}/firewall`
  ++stateRequest
  applying.value = true
  try {
    const r = await post<any>(`${base}/apply`, {
      ...(change.restore ? { restoreRevision: change.restore } : { ...draft.policy, rules: draft.rules }),
      baseRevision: change.base, managementAck, allowConflict: allowConflict.value,
    }, { timeout: 75000, silent: true })
    if (hostId !== props.hostId) return
    preview.value = undefined
    const enabled = r.policy.enabled
    if (r?.agent) agent.value = r.agent
    portForwardError.value = String(r?.agent?.portForwardError || '')
    if (portForwardError.value) message.warning(t('hosts.firewall.portForwardError', { error: portForwardError.value }))
    if (r?.policy) Object.assign(policy, r.policy)
    if (Array.isArray(r?.rules)) rules.value = r.rules
    if (r?.revision) policy.revision = r.revision
    loadedAt.value = Date.now()

    // 关闭操作由后端直接确认；开启时只有浏览器、面板、执行器三方的版本和规则都一致才确认。
    if (r.manualRequired) {
      message.info(t('fw.waitManual'))
      await load()
      return
    }
    if (enabled) {
      await sleep(1500)
      if (hostId !== props.hostId) return
      const state = await getQuiet<any>(`${base}/state`)
      if (hostId !== props.hostId) return
      const current = state?.agent?.managed
      if (!state?.online || state.policy?.dirty !== false || state.policy?.revision !== r.revision ||
          !state.policy.enabled || state.agent?.statusError || state.agent?.drift !== false ||
          state.agent?.nftAvailable !== true || !current?.protocolScoped || !current.enabled ||
          current.status !== 'pending_confirm' || current.revision !== r.revision || !current.hash ||
          current.hash !== r.agent?.managed?.hash || !(current.remainingSeconds > 0)) {
        throw new Error('firewall_unverified')
      }
      await post(`${base}/confirm`, { revision: r.revision }, { timeout: 95000, silent: true })
      if (hostId !== props.hostId) return
    }
    message.success(enabled ? t('hosts.firewall.applied') : t('hosts.firewall.disabledApplied'))
    await load()
  } catch (e: any) {
    if (hostId !== props.hostId) return
    if (e?.response?.data?.code === 'network.firewall_stale') preview.value = undefined
    const err = e?.response?.data?.error
    if (err) message.error(err)
    else message.error(t('hosts.firewall.verifyFailed'))
    await load()
  } finally {
    applying.value = false
  }
}

const onToggleEnabled = (checked: boolean) => {
  const draft = copyBundle(policy, rules.value)
  draft.policy.enabled = checked
  review(draft)
}

const openAdd = () => {
  editingId.value = 0
  Object.assign(ruleForm, { protocol: 'tcp', portSpec: '', sourceCidr: '', comment: '', enabled: true })
  ruleOpen.value = true
}
const openEdit = (r: Rule) => {
  editingId.value = r.id ?? 0
  Object.assign(ruleForm, {
    protocol: r.protocol || 'tcp', portSpec: r.portSpec || '', sourceCidr: r.sourceCidr || '',
    comment: r.comment || '', enabled: r.enabled,
  })
  ruleOpen.value = true
}
const saveRule = async () => {
  if (!ruleForm.portSpec && !String(ruleForm.sourceCidr || '').trim()) {
    message.warning(t('hosts.firewall.sourceRequired'))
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
  const draft = copyBundle(policy, rules.value)
  if (editingId.value > 0) {
    draft.rules = draft.rules.map(r => r.id === editingId.value ? row : r)
  } else {
    delete row.id
    draft.rules.push(row)
  }
  ruleOpen.value = false
  review(draft)
}
const toggleRule = (rule: Rule, enabled: boolean) => {
  const draft = copyBundle(policy, rules.value)
  draft.rules = draft.rules.map(r => r.id === rule.id ? { ...r, enabled } : r)
  review(draft)
}
const removeRule = (rule: Rule) => {
  const draft = copyBundle(policy, rules.value)
  draft.rules = draft.rules.filter(r => r.id !== rule.id)
  review(draft)
}

const confirmApply = async () => {
  const hostId = props.hostId
  if (!hostId || confirming.value) return
  ++stateRequest
  confirming.value = true
  try {
    const r = await post<any>(`/api/hosts/${hostId}/firewall/confirm`, { revision: Number(managed.value.revision) || 0, manual: true }, { timeout: 95000, silent: true })
    if (hostId !== props.hostId) return
    if (r) agent.value = r
    message.success(t('hosts.firewall.confirmed'))
    await load()
    await loadRevisions()
  } catch (e: any) {
    if (hostId !== props.hostId) return
    message.error(e?.response?.data?.error || t('hosts.firewall.confirmFailed'))
    await load()
  } finally { confirming.value = false }
}
const rollback = async () => {
  const hostId = props.hostId
  if (!hostId || rolling.value) return
  ++stateRequest
  rolling.value = true
  try {
    const r = await post<any>(`/api/hosts/${hostId}/firewall/rollback`)
    if (hostId !== props.hostId) return
    if (r) agent.value = r
    message.success(t('hosts.firewall.rolledBack'))
    await load()
    await loadRevisions()
  } catch (e: any) {
    if (hostId !== props.hostId) return
    message.error(e?.response?.data?.error || t('hosts.firewall.rollbackFailed'))
  } finally { rolling.value = false }
}

const takeover = async () => {
  const hostId = props.hostId
  takingOver.value = true
  try {
    const r = await post<any>(`/api/hosts/${hostId}/firewall/takeover`, { force: allowConflict.value })
    if (hostId !== props.hostId) return
    message.success(r.output || t('hosts.firewall.takeoverDone'))
    await load()
  } catch (e: any) {
    if (hostId !== props.hostId) return
    message.error(e?.response?.data?.error || t('hosts.firewall.takeoverFailed'))
  } finally { takingOver.value = false }
}
const doTakeover = () => takeover()

const panic = async () => {
  const hostId = props.hostId
  panicking.value = true
  try {
    const r = await post<any>(`/api/hosts/${hostId}/firewall/panic`)
    if (hostId !== props.hostId) return
    message.success(r.output || t('hosts.firewall.panicDone'))
    await load()
  } catch (e: any) {
    if (hostId !== props.hostId) return
    message.error(e?.response?.data?.error || t('hosts.firewall.panicFailed'))
  } finally { panicking.value = false }
}
const doPanic = () => panic()

const pageVisible = usePageVisible()
usePolling(() => { nowTs.value = Date.now() }, 1000, { enabled: () => props.active && pending.value })

onMounted(() => {
  narrow.value = window.matchMedia('(max-width: 767px)').matches
})

watch(() => props.hostId, () => {
  ++stateRequest
  ruleOpen.value = false
  preview.value = undefined
  historyVersion.value = undefined
  panelPort.value = 0
  advanced.value = false
  previousRestricted.value = false
  allowConflict.value = false
  loading.value = false
  rules.value = []
  Object.assign(policy, { settings: defaults(), confirmTimeoutSec: 180, enabled: false, revision: 0, appliedRevision: 0, status: 'disabled', dirty: false })
  revisions.value = []
  agent.value = {}
  portForwardAllows.value = []
  portForwardError.value = ''
})
// 切换主机/标签时先完整加载，避免在同一帧又发起一次静默轮询。
let needsLoad = true
watch([pageVisible, () => props.active, () => props.hostId, () => props.online],
  ([visible, active, id, online], [, wasActive, prevId, wasOnline]) => {
    if (!wasActive || id !== prevId || online !== wasOnline) needsLoad = true
    if (!visible || !active || !needsLoad) return
    needsLoad = false
    void load()
  }, { immediate: true })
usePolling(async () => {
  if (loading.value) return
  await Promise.all([loadQuiet(), pending.value && loadRevisions()])
}, 5000, { immediate: false, enabled: () => props.active && props.online })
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
.base-desc :deep(.ant-descriptions-item-label) { width: 88px; color: var(--color-slate); font-size: 12px; }
.pf-allows { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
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
