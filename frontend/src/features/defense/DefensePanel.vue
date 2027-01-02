<template>
  <section class="host-defense" data-testid="host-defense">
    <div class="def-pipeline">
      <span class="pipe-title">{{ t('defense.health') }}</span>
      <span class="pipe-node" :class="statusTone"><i class="pipe-dot" aria-hidden="true"></i>{{ t(`defense.state.${status}`) }}</span>
      <template v-if="health && desired">
        <span class="pipe-arrow" aria-hidden="true">→</span>
        <span class="pipe-node"><i class="pipe-dot" aria-hidden="true"></i>{{ t('defense.effective') }} · {{ desired.source }} v{{ desired.revision }}</span>
      </template>
      <HelpTip :text="t('defense.local')" />
      <span v-if="health" class="pipe-meta">{{ t('defense.reported', { at: fmtDateTime(health.receivedAt) }) }}</span>
      <div class="pipe-actions">
        <a-button size="small" :loading="summary.pending || checks.pending" @click="refresh"><ReloadOutlined />{{ t('common.refresh') }}</a-button>
        <a-button size="small" type="primary" :disabled="!canAudit" :loading="!!task || submitting" @click="audit('all')">{{ t('hosts.defense.runAll') }}</a-button>
      </div>
    </div>
    <a-alert v-if="failed" show-icon type="warning" :message="t('defense.fetchFailed')" />
    <a-alert v-if="task" type="info" show-icon :message="t('defense.running', { item: t(`defense.kind.${task.kind}`), done: task.done, total: task.total })">
      <template v-if="task.kind === 'webshell' && health?.scan?.running" #description>{{ t('defense.coverage', { ...health.scan }) }}</template>
    </a-alert>

    <nav :aria-label="t('hosts.list.tabDefense')" class="def-nav">
      <button v-for="item in sections" :key="item" type="button" :aria-current="section === item ? 'page' : undefined" :data-section="item" @click="navigate(item)">{{ t(`defense.tabs.${item}`) }}</button>
    </nav>

    <template v-if="section === 'overview'">
      <section class="def-band">
        <div class="band-head">
          <span class="band-index">01</span>
          <div>
            <h3 class="band-title">{{ t('defense.overviewTitle') }}</h3>
            <p class="band-sub">{{ t('defense.overviewSub') }}</p>
          </div>
        </div>
        <div class="def-summary">
          <button class="def-tile" type="button" @click="navigate('events', true)">
            <span class="tile-label">{{ t('defense.pending') }}<RightOutlined /></span>
            <b>{{ pending ?? '—' }}</b>
            <small>{{ pending == null ? t('defense.state.unknown') : t('defense.pendingHint', { n: critical }) }}</small>
          </button>
          <button class="def-tile" type="button" @click="navigate('checks')">
            <span class="tile-label">{{ t('defense.findings') }}<RightOutlined /></span>
            <b>{{ assessed ? risks : '—' }}</b>
            <small>{{ t('defense.completeness', { count: complete, total: audits.length }) }}</small>
          </button>
          <button class="def-tile" type="button" @click="navigate('settings')">
            <span class="tile-label">{{ t('defense.effective') }}<RightOutlined /></span>
            <span class="tile-state"><StateTag :state="verified" /></span>
            <small>{{ desired ? `${desired.source} · v${desired.revision}` : '—' }}</small>
          </button>
        </div>
      </section>

      <section class="def-band">
        <div class="band-head">
          <span class="band-index">02</span>
          <div>
            <h3 class="band-title">{{ t('defense.detectors') }}</h3>
            <p class="band-sub">{{ t('defense.detectorsSub') }}</p>
          </div>
        </div>
        <section class="def-box">
          <div v-for="row in monitors" :key="row.key" class="def-kv">
            <span class="def-kv-label">{{ t(`defense.${row.key}`) }}</span>
            <span class="def-kv-value"><StateTag :state="row.state" /><span class="def-hint">{{ row.detail || '—' }}</span></span>
          </div>
          <div class="def-kv">
            <span class="def-kv-label">{{ t('defense.queue') }}</span>
            <span class="def-kv-value">
              <span>{{ health ? t('defense.backlog', { n: health.backlog, lost: health.lost }) : '—' }}</span>
              <span v-if="health?.error" class="def-hint">{{ health.error }}</span>
            </span>
          </div>
        </section>
      </section>

      <section class="def-band">
        <div class="band-head">
          <span class="band-index">03</span>
          <div>
            <h3 class="band-title">{{ t('defense.checks') }}</h3>
            <p class="band-sub">{{ t('defense.checksSub') }}</p>
          </div>
        </div>
        <section class="def-box">
          <div class="def-check-grid">
            <button v-for="kind in audits" :key="kind" type="button" class="audit-link" @click="openAudit(kind)">
              <span class="check-name">{{ t(`defense.kind.${kind}`) }}</span>
              <span class="check-tags">
                <StateTag :state="coverageState(checks.data?.[kind])" />
                <StateTag v-if="riskCount(checks.data?.[kind])" :state="riskCount(checks.data?.[kind], 'critical') ? 'critical' : 'warn'" />
              </span>
              <span class="check-meta">
                <span class="def-hint">{{ fmtDateTime(checks.data?.[kind]?.checkedAt || '') }}</span>
                <RightOutlined class="audit-arrow" />
              </span>
            </button>
          </div>
        </section>
      </section>
    </template>

    <template v-if="section === 'checks'">
      <div v-if="supported" class="kind-nav">
        <button
          v-for="kind in audits" :key="kind" type="button" class="kind-btn"
          :aria-pressed="currentKind === kind" :data-kind="kind"
          @click="selectedKind = kind"
        >
          <span>{{ t(`defense.kind.${kind}`) }}</span>
          <StateTag :state="coverageState(checks.data?.[kind])" />
        </button>
        <a-button size="small" class="fw-link" @click="emit('firewall')">{{ t('hosts.list.tabFirewall') }}</a-button>
        <HelpTip v-if="currentKind === 'exposure'" :text="t('defense.exposureHint')" />
      </div>
      <AuditResults :key="currentKind" :base="base" :check="checks.data?.[currentKind]" :kind="currentKind"
        :can-audit="canAudit" :can-act="canAudit && checks.phase === 'ready'" @audit="audit" @changed="refresh" />
    </template>

    <template v-if="section === 'events'">
      <div class="events-head">
        <a-checkbox v-model:checked="pendingOnly">{{ t('defense.pendingOnly') }}</a-checkbox>
      </div>
      <DefenseEvents :key="`events:${pendingOnly}`" :base="base" category="" :pending-only="pendingOnly" :revision="revision" @review="summary.reload" />
      <a-collapse v-if="online" class="def-collapse">
        <a-collapse-panel key="sessions" :header="t('defense.sessions')">
          <a-alert v-if="!health?.enabled || !desired?.loginAudit || verified !== 'verified'" show-icon type="info" :message="t('defense.loginHint')" style="margin-bottom: 8px" />
          <LiveSessions :base="base" />
        </a-collapse-panel>
      </a-collapse>
    </template>

    <BanPanel v-if="section === 'ban'" :host-id="hostId" :online="online" @changed="refresh" />
    <PolicyEditor v-if="section === 'settings' && supported" :base="base" :group="group" :online="online" :verified="verified" :health="health" @changed="summary.reload" />
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ReloadOutlined, RightOutlined } from '@ant-design/icons-vue'
import { getQuiet, post } from '../../api'
import { useResource } from '../../composables/useResource'
import { usePolling } from '../../composables/usePolling'
import { fmtDateTime } from '../../utils/format'
import { coverageState, kinds, policyState, riskCount, type Checks, type Kind, type Monitor, type Summary } from './types'
import StateTag from './StateTag.vue'
import AuditResults from './AuditResults.vue'
import DefenseEvents from './DefenseEvents.vue'
import PolicyEditor from './PolicyEditor.vue'
import BanPanel from './BanPanel.vue'
import LiveSessions from './LiveSessions.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'

const props = defineProps<{ hostId: number; group: string; online: boolean; supported: boolean }>()
const emit = defineEmits<{ firewall: [] }>()
const { t, locale } = useI18n()
const sections = ['overview', 'checks', 'events', 'ban', 'settings'] as const
type Section = typeof sections[number]
const section = ref<Section>('overview')
const selectedKind = ref<Kind>('ssh')
const currentKind = computed(() => selectedKind.value)
const pendingOnly = ref(false)
const base = `/api/hosts/${props.hostId}/defense`
const revision = ref(0)
const summary = useResource(() => getQuiet<Summary>(base), 5000)
const checks = useResource(() => getQuiet<Checks>(`/api/hosts/${props.hostId}/checks`), 30000)
const failed = computed(() => [checks.phase, summary.phase].some(p => p === 'error' || p === 'stale'))
const task = computed(() => summary.data?.task)
const desired = computed(() => summary.phase === 'ready' ? summary.data?.desired : undefined)
const status = computed(() => !props.supported ? 'unsupported' : !props.online ? 'offline' : summary.phase === 'ready' ? summary.data?.health?.status : 'unknown')
const health = computed(() => status.value && !['unknown', 'offline', 'stale', 'unsupported'].includes(status.value) ? summary.data?.health : undefined)
const verified = computed(() => policyState(health.value ? summary.data : undefined))
const statusTone = computed(() => status.value === 'ready' ? 'on' : ['degraded', 'stale', 'error'].includes(status.value || '') ? 'warn' : 'off')
const audits = computed(() => kinds)
const pending = computed(() => summary.phase === 'ready' ? (summary.data?.pending || []).reduce((n, r) => n + r.total, 0) : undefined)
const critical = computed(() => summary.data?.pending?.find(r => r.severity === 'critical')?.total ?? 0)
const complete = computed(() => audits.value.filter(k => coverageState(checks.data?.[k]) === 'complete').length)
const risks = computed(() => audits.value.reduce((n, k) => n + riskCount(checks.data?.[k]), 0))
const assessed = computed(() => checks.phase === 'ready' && (complete.value || risks.value))
function monitorText(m?: Monitor) {
  return m?.time && m.state !== 'disabled' ? t('defense.monitored', { n: m.checked, failed: m.failed, at: fmtDateTime(m.time * 1000) }) : '—'
}
const monitors = computed(() => {
  const h = health.value
  return [
    { key: 'log', state: h?.logStatus, detail: h?.source && h.enabled ? `${h.source} · ${t('defense.lastRead', { at: fmtDateTime(h.lastRead * 1000) })}` : '' },
    { key: 'enforcement', state: h?.banStatus, detail: 'nftables' },
    { key: 'files', state: h?.files?.state, detail: monitorText(h?.files) },
    { key: 'processes', state: h?.processes?.state, detail: monitorText(h?.processes) },
  ]
})
function navigate(target: Section, pending = false) { section.value = target; pendingOnly.value = pending }
function openAudit(kind: Kind) {
  selectedKind.value = kind
  navigate('checks')
}
async function refresh() {
  revision.value++
  await Promise.all([summary.reload(), checks.reload()])
}
const submitting = ref(false)
const canAudit = computed(() => props.online && !task.value && !submitting.value)
async function audit(kind: Kind | 'all') {
  if (!canAudit.value) return
  submitting.value = true
  try {
    await post(`${base}/audit/${kind}`)
    await refresh()
  } catch { /* 接口拦截器已提示 */ } finally { submitting.value = false }
}
usePolling(summary.refresh, 1800, { enabled: () => !!task.value, immediate: false })
watch(() => task.value?.kind, (_, previous) => { if (previous) void checks.reload() })
watch([locale, () => props.online], refresh)
</script>

<style>
.host-defense { display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; margin-top: 8px; overflow-wrap: anywhere; }
.host-defense .def-row, .host-defense .def-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; }
.host-defense .def-bar { justify-content: space-between; gap: 10px; }
.host-defense .def-hint, .def-tile small { color: var(--color-slate); font-size: 12px; }
.host-defense .def-box { border: 1px solid var(--border-card); border-radius: var(--radius-cards); background: var(--surface-card); padding: 14px; min-width: 0; }
.host-defense .def-collapse { border: 1px solid var(--border-card); border-radius: var(--radius-cards); background: var(--surface-card); padding: 0 14px; }
.host-defense .def-collapse :deep(.ant-collapse-header) { padding-inline: 0 !important; }
.host-defense .def-box > .def-bar:first-child { margin-bottom: 10px; }
.host-defense .def-line { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; border: 0; border-top: 1px solid var(--border-card); padding: 10px 0; width: 100%; background: none; color: inherit; font: inherit; text-align: start; }
.host-defense .def-line > :first-child { flex: 0 1 155px; }
.host-defense .def-line > .def-hint { flex: 1 1 160px; }
.host-defense .def-evidence { overflow-wrap: anywhere; word-break: break-word; white-space: pre-wrap; font-family: ui-monospace, monospace; font-size: 12px; }

/* 顶部状态链路：对齐 WAF 实时防护的 pipeline 条 */
.host-defense .def-pipeline { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; padding: 10px 12px; font-size: 12px; background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.host-defense .pipe-title { color: var(--color-slate); font-weight: 500; }
.host-defense .pipe-node { display: inline-flex; align-items: center; gap: 6px; padding: 2px 9px; border-radius: 999px; background: rgba(128, 128, 128, 0.09); color: var(--color-ink); line-height: 1.6; }
.host-defense .pipe-dot { width: 6px; height: 6px; border-radius: 50%; background: #94a3b8; display: inline-block; flex-shrink: 0; }
.host-defense .pipe-node.on .pipe-dot { background: #10b981; }
.host-defense .pipe-node.warn .pipe-dot { background: #f59e0b; }
.host-defense .pipe-node.off { color: var(--color-slate); }
.host-defense .pipe-arrow { color: var(--color-slate); }
.host-defense .pipe-meta { color: var(--color-slate); font-size: 12px; }
.host-defense .pipe-actions { display: flex; flex-wrap: wrap; gap: 8px; margin-left: auto; }

/* 分区导航：对齐 WAF 实时防护的 section-nav 条 */
.host-defense .def-nav { display: flex; align-items: center; gap: 4px; padding: 6px 8px; overflow-x: auto; scrollbar-width: none; background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.host-defense .def-nav button { cursor: pointer; flex-shrink: 0; white-space: nowrap; background: none; border: 0; border-radius: 6px; padding: 5px 12px; font-size: 12px; color: var(--color-slate); }
.host-defense .def-nav button:hover { color: var(--color-ink); background: rgba(128, 128, 128, 0.09); }
.host-defense .def-nav button[aria-current='page'] { color: var(--color-corporate-blue); background: color-mix(in srgb, var(--color-corporate-blue) 10%, transparent); font-weight: 600; }

/* 编号分区：对齐 WAF 实时防护的 band-head */
.host-defense .def-band { display: grid; gap: 12px; min-width: 0; }
.host-defense .band-head { display: flex; align-items: center; gap: 10px; padding: 4px 2px 0; }
.host-defense .band-index { display: inline-flex; align-items: center; justify-content: center; width: 28px; height: 28px; border-radius: 8px; background: rgba(59, 130, 246, 0.14); color: #60a5fa; font-size: 13px; font-weight: 700; flex-shrink: 0; }
.host-defense .band-title { margin: 0; font-size: 15px; font-weight: 600; color: var(--color-ink); line-height: 1.4; }
.host-defense .band-sub { margin: 2px 0 0; font-size: 12px; color: var(--color-slate); line-height: 1.5; }

/* 运行概览指标卡 */
.host-defense .def-summary { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(200px, 100%), 1fr)); gap: 10px; }
.host-defense .def-tile { display: grid; gap: 6px; grid-template-rows: auto 32px auto; justify-items: start; align-items: center; min-width: 0; padding: 14px 16px; border: 1px solid var(--border-card); border-radius: var(--radius-cards); background: var(--surface-card); color: inherit; font: inherit; text-align: start; cursor: pointer; }
.host-defense .def-tile:hover { border-color: var(--color-corporate-blue); }
.host-defense .tile-label { display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; font-size: 12px; color: var(--color-slate); }
.host-defense .tile-label .anticon { font-size: 11px; color: var(--color-slate); }
.host-defense .def-tile b { font-variant-numeric: tabular-nums; font-size: 24px; line-height: 1; color: var(--color-ink); }
.host-defense .tile-state { display: flex; align-items: center; min-width: 0; }
.host-defense .def-tile small { line-height: 1.5; overflow-wrap: anywhere; }

/* 概览列表：标签列与状态值列对齐 */
.host-defense .def-kv { display: grid; grid-template-columns: minmax(104px, 0.65fr) minmax(0, 2fr); align-items: start; gap: 4px 12px; padding: 10px 2px; min-width: 0; }
.host-defense .def-kv + .def-kv { border-top: 1px solid var(--border-card); }
.host-defense .def-kv-label { color: var(--color-ink); font-size: 13px; line-height: 22px; }
.host-defense .def-kv-value { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 10px; min-width: 0; line-height: 22px; }
.host-defense .def-check-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 20px; }
.host-defense .audit-link { display: grid; grid-template-columns: minmax(0, 1fr) auto auto; align-items: center; gap: 4px 10px; width: 100%; min-width: 0; padding: 10px 2px; border: 0; border-bottom: 1px solid var(--border-card); background: none; color: inherit; font: inherit; text-align: start; cursor: pointer; }
.host-defense .check-name { font-size: 13px; line-height: 22px; color: var(--color-ink); }
.host-defense .check-tags { display: inline-flex; flex-wrap: wrap; justify-content: flex-end; align-items: center; gap: 4px 6px; min-width: 0; }
.host-defense .check-meta { display: inline-flex; align-items: center; gap: 8px; white-space: nowrap; }
.host-defense .audit-arrow { font-size: 11px; color: var(--color-slate); }
.host-defense .audit-link:hover .check-name, .host-defense .audit-link:hover .audit-arrow { color: var(--color-corporate-blue); }

.kind-nav { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.kind-btn { display: inline-flex; align-items: center; gap: 6px; padding: 5px 10px; font-size: 13px; color: var(--color-slate); background: var(--surface-card); border: 1px solid var(--border-card); border-radius: 8px; cursor: pointer; }
.kind-btn:hover { color: var(--color-ink); }
.kind-btn[aria-pressed='true'] { color: var(--color-corporate-blue); border-color: var(--color-corporate-blue); font-weight: 500; }
.kind-nav .fw-link { margin-inline-start: auto; }
.events-head { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; }
@media (max-width: 767px) {
  .host-defense .def-band { gap: 10px; }
  .host-defense .def-box { padding: 10px; }
  .host-defense .def-kv { grid-template-columns: minmax(0, 1fr); gap: 2px; }
  .host-defense .def-check-grid { grid-template-columns: minmax(0, 1fr); }
  .host-defense .audit-link { grid-template-columns: minmax(0, 1fr) auto; }
  .host-defense .check-meta { grid-column: 1 / -1; justify-content: space-between; }
  .host-defense .def-line > :first-child { flex: 1 1 130px; }
  .host-defense .def-line > .def-hint { flex: 1 1 100%; }
}
</style>
