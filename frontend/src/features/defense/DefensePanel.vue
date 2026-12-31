<template>
  <section class="host-defense" data-testid="host-defense">
    <div class="def-bar">
      <div class="def-row">
        <strong>{{ t('defense.health') }}</strong>
        <StateTag :state="status" />
        <span v-if="health" class="def-hint">{{ t('defense.reported', { at: fmtDateTime(health.receivedAt) }) }}</span>
      </div>
      <div class="def-row">
        <a-button :loading="summary.pending || checks.pending" @click="refresh"><ReloadOutlined />{{ t('common.refresh') }}</a-button>
        <a-button type="primary" :disabled="!canAudit" :loading="!!task || submitting" @click="audit('all')">{{ t('hosts.defense.runAll') }}</a-button>
      </div>
    </div>
    <a-alert v-if="failed" show-icon type="warning" :message="t('defense.fetchFailed')" />
    <a-alert v-if="supported && online && !v2" show-icon type="info" :message="t('defense.legacyHint')" />
    <a-alert v-if="task" type="info" show-icon :message="t('defense.running', { item: t(`defense.kind.${task.kind}`), done: task.done, total: task.total })">
      <template v-if="task.kind === 'webshell' && health?.scan?.running" #description>{{ t('defense.coverage', { ...health.scan }) }}</template>
    </a-alert>
    <nav :aria-label="t('hosts.list.tabDefense')" class="def-nav">
      <button v-for="item in sections" :key="item" type="button" :aria-current="section === item ? 'page' : undefined" :data-section="item" @click="navigate(item)">{{ t(`defense.tabs.${item}`) }}</button>
    </nav>

    <template v-if="section === 'overview'">
      <div class="def-summary">
        <button class="def-tile" type="button" @click="navigate('events', true)">
          <span>{{ t('defense.pending') }}</span><b>{{ pending ?? '—' }}</b>
          <small>{{ pending == null ? t('defense.state.unknown') : t('defense.pendingHint', { n: critical }) }}</small>
        </button>
        <button class="def-tile" type="button" @click="navigate('baseline')">
          <span>{{ t('defense.findings') }}</span><b>{{ assessed ? risks : '—' }}</b>
          <small>{{ t('defense.completeness', { count: complete, total: audits.length }) }}</small>
        </button>
        <button class="def-tile" type="button" @click="navigate('settings')">
          <span>{{ t('defense.effective') }}</span><StateTag :state="verified" />
          <small>{{ desired ? `${desired.source} · v${desired.revision}` : '—' }}</small>
        </button>
      </div>
      <div class="def-box">
        <div class="def-bar"><strong>{{ t('defense.detectors') }}</strong><span class="def-hint">{{ t('defense.local') }}</span></div>
        <div class="def-line" v-for="row in monitors" :key="row.key">
          <span>{{ t(`defense.${row.key}`) }}</span><StateTag :state="row.state" />
          <span class="def-hint">{{ row.detail || '—' }}</span>
        </div>
        <div class="def-line">
          <span>{{ t('defense.queue') }}</span><span>{{ health ? t('defense.backlog', { n: health.backlog, lost: health.lost }) : '—' }}</span>
          <span class="def-hint">{{ health?.error }}</span>
        </div>
      </div>
      <div class="def-box">
        <div class="def-bar"><strong>{{ t('defense.latest') }}</strong><span class="def-hint">{{ t('defense.schedule') }}</span></div>
        <button v-for="kind in audits" :key="kind" type="button" class="def-line audit-link" @click="openAudit(kind)">
          <span>{{ t(`defense.kind.${kind}`) }}</span><StateTag :state="coverageState(checks.data?.[kind])" />
          <span class="def-hint">{{ fmtDateTime(checks.data?.[kind]?.checkedAt || '') }}</span>
          <StateTag v-if="riskCount(checks.data?.[kind])" :state="riskCount(checks.data?.[kind], 'critical') ? 'critical' : 'warn'" />
          <RightOutlined />
        </button>
      </div>
    </template>

    <template v-if="['baseline', 'files', 'exposure'].includes(section)">
      <div v-if="section === 'baseline'" class="def-row">
        <a-select v-model:value="selected" :aria-label="t('defense.tabs.baseline')" style="min-width: 180px" :options="audits.map(k => ({ label: t(`defense.kind.${k}`), value: k }))" />
      </div>
      <div v-if="section === 'exposure'" class="def-bar">
        <span class="def-hint">{{ t('defense.exposureHint') }}</span>
        <a-button v-if="supported" size="small" @click="emit('firewall')">{{ t('hosts.list.tabFirewall') }}</a-button>
      </div>
      <AuditResults :key="currentKind" :base="base" :check="checks.data?.[currentKind]" :kind="currentKind"
        :can-audit="canAudit" :can-act="v2 && canAudit && checks.phase === 'ready'" @audit="audit" @changed="refresh" />
    </template>
    <template v-if="section === 'login'">
      <a-alert v-if="!health?.enabled || !desired?.loginAudit || verified !== 'verified'" show-icon type="info" :message="t('defense.loginHint')" />
      <LiveSessions v-if="online && v2" :base="base" />
    </template>
    <div v-if="section === 'process' || section === 'files'" class="def-bar">
      <strong>{{ t(section === 'process' ? 'defense.processes' : 'defense.files') }}</strong>
      <StateTag :state="selectedMonitor?.state" /><span class="def-hint">{{ monitorText(selectedMonitor) }}</span>
      <a-button size="small" @click="navigate('settings')">{{ t('defense.tabs.settings') }}</a-button>
    </div>
    <BanPanel v-if="section === 'ban'" :host-id="hostId" :online="online" @changed="refresh" />
    <DefenseEvents v-if="category !== undefined" :key="`${section}:${pendingOnly}`" :base="base" :category="category" :pending-only="pendingOnly" :revision="revision" @review="summary.reload" />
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

const props = defineProps<{ hostId: number; group: string; online: boolean; v2: boolean; supported: boolean }>()
const emit = defineEmits<{ firewall: [] }>()
const { t, locale } = useI18n()
const sections = ['overview', 'baseline', 'login', 'process', 'files', 'exposure', 'events', 'ban', 'settings'] as const
type Section = typeof sections[number]
const section = ref<Section>('overview')
const selected = ref<Kind>('ssh')
const currentKind = computed(() => section.value === 'files' ? 'webshell' : section.value === 'exposure' ? 'exposure' : selected.value)
const pendingOnly = ref(false)
const category = computed(() => ({ login: 'login', process: 'process', files: 'files', exposure: 'exposure', events: '', ban: 'ban' } as Partial<Record<Section, string>>)[section.value])
const base = `/api/hosts/${props.hostId}/defense`
const revision = ref(0)
const summary = useResource(() => getQuiet<Summary>(base), 5000)
const checks = useResource(() => getQuiet<Checks>(`/api/hosts/${props.hostId}/checks`), 30000)
const failed = computed(() => [checks.phase, summary.phase].some(p => p === 'error' || p === 'stale'))
const task = computed(() => summary.data?.task)
const desired = computed(() => summary.phase === 'ready' ? summary.data?.desired : undefined)
const status = computed(() => !props.supported ? 'unsupported' : !props.online ? 'offline' : summary.phase === 'ready' ? summary.data?.health?.status : 'unknown')
const health = computed(() => props.v2 && status.value && !['unknown', 'offline', 'stale', 'unsupported'].includes(status.value) ? summary.data?.health : undefined)
const verified = computed(() => policyState(health.value ? summary.data : undefined))
const audits = computed(() => kinds.filter((k, i) => props.v2 || i < 5 || !!checks.data?.[k]))
const pending = computed(() => summary.phase === 'ready' ? (summary.data?.pending || []).reduce((n, r) => n + r.total, 0) : undefined)
const critical = computed(() => summary.data?.pending?.find(r => r.severity === 'critical')?.total ?? 0)
const complete = computed(() => audits.value.filter(k => coverageState(checks.data?.[k]) === 'complete').length)
const risks = computed(() => audits.value.reduce((n, k) => n + riskCount(checks.data?.[k]), 0))
const assessed = computed(() => checks.phase === 'ready' && (complete.value || risks.value))
const selectedMonitor = computed(() => section.value === 'files' ? health.value?.files : health.value?.processes)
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
  selected.value = kind
  navigate(kind === 'exposure' ? 'exposure' : kind === 'webshell' ? 'files' : 'baseline')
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
watch([locale, () => props.online, () => props.v2], refresh)
</script>

<style>
.host-defense { display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; margin-top: 8px; overflow-wrap: anywhere; }
.host-defense .def-row, .host-defense .def-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; }
.host-defense .def-bar { justify-content: space-between; gap: 10px; }
.host-defense .def-hint, .def-tile small { color: var(--color-slate); font-size: 12px; }
.host-defense .def-box, .host-defense .def-tile { border: 1px solid var(--border-card); border-radius: 12px; background: var(--surface-card); padding: 14px; }
.host-defense .def-box > .def-bar:first-child { margin-bottom: 10px; }
.host-defense .def-line { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; border: 0; border-top: 1px solid var(--border-card); padding: 10px 0; width: 100%; }
.host-defense .def-line > :first-child { flex: 0 1 155px; }
.host-defense .def-line > .def-hint { flex: 1 1 160px; }
.host-defense .def-nav { display: flex; flex-wrap: wrap; gap: 3px; border-bottom: 1px solid var(--border-card); padding-bottom: 8px; }
.host-defense button:not(.ant-btn):is(.def-tile, .audit-link), .def-nav button { cursor: pointer; color: inherit; text-align: start; font: inherit; }
.host-defense .audit-link, .def-nav button { background: none; }
.def-nav button { border: 0; border-radius: 7px; padding: 6px 10px; font-size: 13px; }
.host-defense .audit-link:hover, .def-nav button:hover, .def-nav button[aria-current] { color: var(--color-corporate-blue); background: color-mix(in srgb, var(--color-corporate-blue) 9%, transparent); }
.def-nav button[aria-current] { font-weight: 600; }
.def-summary { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(175px, 100%), 1fr)); gap: 10px; }
.def-summary .def-tile { display: grid; gap: 6px; justify-items: start; align-items: center; grid-template-rows: auto 32px auto; }
.def-summary .def-tile:hover { border-color: var(--color-corporate-blue); }
.def-tile b { font-variant-numeric: tabular-nums; font-size: 24px; line-height: 1; }
.def-evidence { overflow-wrap: anywhere; word-break: break-word; white-space: pre-wrap; font-family: ui-monospace, monospace; font-size: 12px; }
@media (max-width: 767px) {
  .def-summary { grid-template-columns: 1fr 1fr; }
  .def-summary .def-tile:last-child { grid-column: 1/-1; display: flex; flex-wrap: wrap; }
  .host-defense .def-box, .host-defense .def-tile { padding: 10px; }
  .host-defense .def-line > :first-child { flex: 1 1 130px; }
  .host-defense .def-line > .def-hint { flex: 1 1 100%; }
}
</style>
