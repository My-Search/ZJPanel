<template>
  <a-button class="records-open" size="small" @click="show">
    <span v-if="lastRun && !running && lastRun.status !== 'running'" class="verdict">{{ label(lastRun.status) }} · </span>{{ t('opsRecords.title') }}
  </a-button>
  <a-drawer v-model:open="open" :title="t('opsRecords.title')" width="min(610px, 100vw)" :z-index="1050">
    <div class="tools">
      <a-checkbox v-model:checked="onlySession" :disabled="!sessionId || !!selected">{{ t('opsRecords.onlySession') }}</a-checkbox>
      <a-button size="small" :loading="loading" @click="load()">{{ t('opsRecords.refresh') }}</a-button>
    </div>
    <a-tabs v-model:active-key="tab" @change="selected = undefined">
      <a-tab-pane v-for="key in tabs" :key="key" :tab="t(`opsRecords.${key}`)" />
    </a-tabs>
    <a-alert v-if="tab !== 'incidents'" type="info" :message="t('opsRecords.scope')" />
    <template v-if="selected">
      <a-button type="link" @click="selected = undefined">← {{ t('opsRecords.incidents') }}</a-button>
      <h4>#{{ selected.id }} · {{ selected.resource }}</h4>
      <section v-if="report" class="report">
        <b>{{ t('opsRecords.report', { sessions: report.sessions, changes: report.changes }) }}</b>
        <p class="muted">{{ t('opsRecords.reportHint') }}</p>
        <div v-for="item in report.recent" :key="item.id" class="action">
          <div class="muted">{{ fmtDateTime(item.createdAt) }} · {{ t('opsRecords.session', { id: item.sessionId }) }}</div>
          <a-tag :color="color(item.status)">{{ label(item.status) }}</a-tag>
          #{{ item.id }} {{ item.tool }} {{ item.action }} {{ item.operation }} · {{ item.target }}
          <pre v-if="item.evidence">{{ item.evidence }}</pre>
        </div>
      </section>
      <a-textarea v-model:value="review" :maxlength="2000" :rows="4" :placeholder="t('opsRecords.reviewHint')" />
      <div class="tools review">
        <span>{{ t('opsRecords.days') }} <a-input-number v-model:value="days" :min="1" :max="365" :precision="0" size="small" /></span>
        <a-checkbox v-if="selected.status === 'open'" v-model:checked="resolve">{{ t('opsRecords.resolve') }}</a-checkbox>
        <a-button type="primary" size="small" :loading="saving" @click="saveReview">{{ t('opsRecords.review') }}</a-button>
      </div>
      <p class="muted">{{ t('opsRecords.trust') }}</p>
    </template>
    <a-spin :spinning="loading">
      <a-empty v-if="!rows.length && !loading" />
      <article v-for="row in rows" :key="`${kind}-${row.id}`">
        <header>
          <b>#{{ row.id }} · {{ heading(row) }}</b>
          <a-tag :color="color(row.status)">{{ label(row.status) }}</a-tag>
        </header>
        <div class="muted">{{ fmtDateTime(row.createdAt) }} <span v-if="'sessionId' in row && row.sessionId"> · {{ t('opsRecords.session', { id: row.sessionId }) }}</span></div>
        <template v-if="'tool' in row">
          <div class="muted">{{ t('opsRecords.run', { id: row.runId }) }} · {{ t(`opsRecords.approval.${row.approval}`) }}</div>
          <OpsChangeInfo :change="row" />
          <a-popconfirm v-if="row.recovery !== 'none' && ['verified','failed','unverified'].includes(row.status)" :title="t('opsRecords.restoreConfirm', { target: row.target })" @confirm="restore(row)">
            <a-button size="small" danger :disabled="saving">{{ t('opsRecords.restore') }}</a-button>
          </a-popconfirm>
        </template>
        <template v-else-if="'resource' in row">
          <div>{{ row.latest }} · {{ t('opsRecords.count', { n: row.count, level: row.severity }) }}</div>
          <div v-if="row.previousId">{{ t('opsRecords.previous', { id: row.previousId }) }}</div>
          <p v-if="row.review" class="lesson">{{ row.review }}</p>
          <div v-if="row.reviewUntil" class="muted">{{ t('opsRecords.until', { time: fmtDateTime(row.reviewUntil) }) }}</div>
          <a-button size="small" @click="inspect(row)">{{ t('opsRecords.timeline') }}</a-button>
        </template>
        <div v-else-if="'steps' in row">{{ t('opsRecords.usage', { steps: row.steps, tokens: row.tokens, seconds: (row.durationMs / 1000).toFixed(1) }) }}</div>
        <div v-else>{{ t('opsRecords.count', { n: row.count, level: row.severity }) }}</div>
      </article>
      <a-button v-if="more" block :disabled="loading" @click="load(true)">{{ t('opsRecords.more') }}</a-button>
    </a-spin>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post, put } from '../../api'
import type { OpsChange, OpsRun } from '../../store/opsagent'
import { fmtDateTime } from '../../utils/format'
import OpsChangeInfo from './OpsChangeInfo.vue'

interface EventRow { id: number; status: string; createdAt: string; severity: number; count: number }
interface Incident extends EventRow { resource: string; latest: string; previousId: number; review: string; reviewUntil?: string }
interface Report {
  sessions: number; changes: number
  recent: Pick<OpsChange, 'id' | 'sessionId' | 'tool' | 'action' | 'operation' | 'target' | 'status' | 'evidence' | 'createdAt'>[] | null
}
interface Signal extends EventRow { sessionId: number; event: string }
type Row = OpsChange | OpsRun | Incident | Signal
const props = defineProps<{ sessionId: number | null; lastRun?: OpsRun; running: boolean }>()
const { t } = useI18n()
const tabs = ['changes', 'runs', 'incidents'] as const
const tab = ref<typeof tabs[number]>('changes')
const open = ref(false), onlySession = ref(false), loading = ref(false), saving = ref(false), more = ref(false)
const selected = ref<Incident>()
const report = ref<Report>()
const kind = computed(() => selected.value ? 'signals' : tab.value)
const rows = ref<Row[]>([])
const review = ref(''), days = ref(90), resolve = ref(false)
const label = (s: string) => t(`opsRecords.status.${s}`)
const color = (s: string) => ['verified', 'resolved'].includes(s) ? 'green' : ['failed','unknown','error','conflict'].includes(s) ? 'red' : ['unverified','rolled_back','open','busy'].includes(s) ? 'orange' : 'default'
function heading(row: Row) {
  if ('tool' in row) return row.tool
  if ('resource' in row) return row.resource
  if ('source' in row) return `${row.source} · ${t(`opsagent.mode.${row.mode}`)}`
  return row.event
}
function show() {
  selected.value = undefined
  onlySession.value = !!props.sessionId
  open.value = true
}
function inspect(row: Incident) {
  selected.value = row
  review.value = row.review
  resolve.value = false
  days.value = 90
}
let seq = 0
async function load(append = false) {
  const request = ++seq
  loading.value = true
  if (!append) { rows.value = []; more.value = false; report.value = undefined }
  try {
    const data = await get<{ items: Row[]; report?: Report }>(`/api/opsagent/records/${kind.value}`, {
      sessionId: !selected.value && onlySession.value ? props.sessionId : undefined,
      incidentId: selected.value?.id, before: append ? rows.value.at(-1)?.id : undefined,
    })
    if (request !== seq) return
    if (!append) report.value = data.report
    rows.value = append ? [...rows.value, ...data.items] : data.items
    more.value = data.items.length === 30
  } catch { /* 公共 HTTP 拦截器提示 */ }
  finally { if (request === seq) loading.value = false }
}
watch([open, kind, onlySession, () => props.sessionId], () => { if (open.value) void load(); else seq++ })
async function saveReview() {
  if (!selected.value || saving.value) return
  saving.value = true
  try {
    const id = selected.value.id
    await put(`/api/opsagent/incidents/${id}/review`, { review: review.value, days: days.value, resolve: resolve.value })
    message.success(t('opsRecords.saved'))
    if (selected.value?.id === id) selected.value = undefined
  } catch { /* 公共 HTTP 拦截器提示 */ }
  finally { saving.value = false }
}
async function restore(change: OpsChange) {
  if (saving.value) return
  saving.value = true
  try {
    await post(`/api/opsagent/changes/${change.id}/restore`, { changeId: change.id }, { timeout: 0 })
    message.success(t('opsRecords.restored'))
  } catch { /* 公共 HTTP 拦截器提示 */ }
  finally { saving.value = false; if (open.value) void load() }
}
</script>

<style scoped>
.records-open { margin-left: auto; flex-shrink: 0; }
.tools, header { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; justify-content: space-between; }
.review { margin-top: 10px; }
.report { overflow-wrap: anywhere; margin: 10px 0; font-size: 13px; }
.action { margin-bottom: 8px; }
.action pre { white-space: pre-wrap; font-size: 12px; margin: 4px 0; }
article { padding: 15px 0; border-bottom: 1px solid var(--border-card, rgba(128,128,128,.22)); font-size: 13px; overflow-wrap: anywhere; }
header b { flex: 1; min-width: 0; }
.muted { color: var(--color-slate); font-size: 12px; margin: 4px 0; }
.lesson { white-space: pre-wrap; margin: 8px 0; }
@media (max-width: 600px) { .verdict { display: none; } }
</style>
