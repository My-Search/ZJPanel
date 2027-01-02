<template>
  <section class="def-box">
    <div class="def-bar">
      <strong>{{ t('defense.timeline') }}</strong>
      <span class="def-hint">{{ t('defense.retention') }}</span>
    </div>
    <div class="def-row filters">
      <a-select v-if="!category" v-model:value="filter.category" :placeholder="t('common.type')" allow-clear :options="categories" />
      <a-select v-model:value="filter.state" :placeholder="t('common.status')" allow-clear :options="states" />
      <a-select v-model:value="filter.severity" :placeholder="t('hosts.events.severity')" allow-clear :options="severities" />
      <a-select v-model:value="filter.days" :options="periods" :aria-label="t('common.time')" />
      <a-input-search v-model:value="query" allow-clear :placeholder="t('defense.query')" @search="filter.q = query.trim()" />
    </div>
    <a-alert v-if="error" show-icon type="warning" :message="t('defense.fetchFailed')" />
    <a-table v-if="data" :data-source="data.items || []" :columns="columns" :scroll="{ x: 660 }" row-key="id" size="small"
      :pagination="{ current: page, pageSize: 20, total: data.total, size: 'small', showSizeChanger: false, hideOnSinglePage: true }" @change="changePage">
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'time'">{{ fmtDateTime(record.time) }}<div><StateTag :state="record.severity" /></div></template>
        <template v-else-if="column.key === 'kind'">
          <a-button type="link" class="event-kind" @click="show(record.id)">{{ kindName(record.kind) }}</a-button>
          <div class="def-hint">#{{ record.id }} · ×{{ record.count }} {{ actionName(record.action) }}</div>
        </template>
        <template v-else-if="column.key === 'target'">
          <div class="def-evidence">{{ target(record) }}</div>
          <span class="def-hint">{{ [record.method, record.country].filter(Boolean).join(' · ') }}</span>
        </template>
        <StateTag v-else-if="column.key === 'state'" :state="record.state" />
      </template>
    </a-table>
    <a-spin v-else-if="!error" />
  </section>
  <a-drawer :open="!!detail" :width="'min(640px, 96vw)'" :title="detail && `#${detail.event.id} · ${kindName(detail.event.kind)}`" @close="close">
    <template v-if="detail">
      <a-space wrap><StateTag :state="detail.event.severity" /><StateTag :state="detail.event.state" />{{ fmtDateTime(detail.event.time) }}</a-space>
      <p class="def-evidence">{{ target(detail.event) }} · {{ actionName(detail.event.action) }}</p>
      <p>{{ t('defense.received', { time: fmtDateTime(detail.event.receivedAt) }) }}</p>
      <strong>{{ t('defense.evidence') }}</strong>
      <pre class="def-evidence event-json">{{ evidence }}</pre>
      <a-alert v-if="detail.chain" show-icon type="warning" :message="t('defense.chain')" />
      <h4>{{ t('defense.review') }}</h4>
      <a-space direction="vertical" style="width:100%">
        <a-textarea v-model:value="note" :rows="2" :maxlength="500" :placeholder="t('defense.note')" />
        <a-space wrap>
          <a-select v-model:value="nextState" :options="reviewOptions" :placeholder="t('common.status')" style="min-width:160px" />
          <a-button type="primary" :disabled="!nextState" :loading="saving" @click="review">{{ t('defense.saveReview') }}</a-button>
        </a-space>
      </a-space>
      <p v-for="r in detail.history" :key="r.id" class="event-line"><StateTag :state="r.action" /> {{ fmtDateTime(r.createdAt) }} · {{ r.note }}</p>
      <h4>{{ t('defense.related') }}</h4>
      <p>{{ t('defense.correlation', { count: detail.occurrences, hosts: detail.hosts, first: fmtDateTime(detail.first), last: fmtDateTime(detail.last) }) }}</p>
      <p v-for="r in detail.related" :key="r.id" class="event-line">
        <StateTag :state="r.severity" /> {{ fmtDateTime(r.time) }} · {{ t('defense.host', { id: r.hostId }) }} · {{ kindName(r.kind) }}
        <br /><span class="def-evidence">{{ target(r) }}</span>
      </p>
      <h4 v-if="detail.web?.length">{{ t('defense.web') }}</h4>
      <p v-for="(r, i) in detail.web" :key="i" class="event-line">{{ fmtDateTime(r.time) }} · {{ r.site }} · {{ r.category }} · {{ r.ruleId }} · {{ r.action }}</p>
    </template>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { get, getQuiet, post } from '../../api'
import { usePolling } from '../../composables/usePolling'
import { fmtDateTime } from '../../utils/format'
import type { DefenseEvent, EventDetail } from './types'
import StateTag from './StateTag.vue'

const props = defineProps<{ base: string; category: string; pendingOnly: boolean; revision: number }>()
const emit = defineEmits<{ review: [] }>()
const { t, te } = useI18n()
const kindName = (v: string) => te(`defense.event.${v}`) ? t(`defense.event.${v}`) : v
const actionName = (v: string) => v && te(`defense.actions.${v}`) ? t(`defense.actions.${v}`) : v
const target = (r: DefenseEvent) => [r.ip, r.user, r.process, r.path].filter(Boolean).join(' · ') || '—'
const columns = computed(() => [
  { title: t('common.time'), key: 'time', width: 162 }, { title: t('common.type'), key: 'kind', width: 190 },
  { title: t('defense.target'), key: 'target' }, { title: t('common.status'), key: 'state', width: 132 },
])
const options = (values: string[], key = 'state') => values.map(value => ({ value, label: t(`defense.${key}.${value}`) }))
const categories = computed(() => options(['login', 'process', 'files', 'exposure', 'honeypot', 'ban', 'health', 'action', 'baseline'], 'tabs'))
const reviewStates = ['open', 'investigating', 'verify', 'resolved', 'ignored', 'false_positive']
const reviewOptions = computed(() => options(reviewStates))
const states = computed(() => options(['pending', ...reviewStates, 'recorded', 'auto']))
const severities = computed(() => options(['critical', 'warn', 'info']))
const periods = computed(() => [0, 1, 7, 30, 90].map(value => ({ value, label: value ? t('defense.days', { n: value }) : t('defense.allTime') })))
const query = ref('')
const filter = reactive({ category: props.category || undefined, state: props.pendingOnly ? 'pending' : undefined, severity: undefined as string | undefined, q: '', days: 0 })
const data = ref<{ items: DefenseEvent[]; total: number }>()
const page = ref(1)
const error = ref(false)
let request = 0
async function load(reset = false) {
  const token = ++request
  if (reset) { data.value = undefined; error.value = false }
  const { days, ...filters } = filter
  const from = days ? new Date(Date.now() - days * 86400000).toISOString() : undefined
  try {
    const result = await getQuiet<{ items: DefenseEvent[]; total: number }>(`${props.base}/events`, { ...filters, from, page: page.value, limit: 20 })
    if (token !== request) return
    data.value = result
    error.value = false
    if (page.value > 1 && !result.items?.length) changePage({ current: 1 })
  } catch { if (token === request) error.value = true }
}
function changePage({ current }: { current: number }) { page.value = current; void load(true) }
watch(filter, () => changePage({ current: 1 }))
watch(() => props.revision, () => load())
usePolling(() => load(), 6000)

const detail = ref<EventDetail>()
const note = ref('')
const nextState = ref<string>()
const saving = ref(false)
const evidence = computed(() => {
  const raw = detail.value?.event.evidence || '{}'
  try { return JSON.stringify(JSON.parse(raw), null, 2) } catch { return raw }
})
let detailRequest = 0
function close() { detailRequest++; detail.value = undefined }
async function show(id: number) {
  const token = ++detailRequest
  try {
    const result = await get<EventDetail>(`${props.base}/events/${id}`)
    if (token !== detailRequest) return
    detail.value = result
    note.value = ''
    nextState.value = undefined
  } catch { /* 请求失败不展示空证据 */ }
}
async function review() {
  if (saving.value || !detail.value || !nextState.value) return
  const id = detail.value.event.id
  saving.value = true
  try {
    await post(`${props.base}/events/${id}/review`, { state: nextState.value, note: note.value })
    emit('review')
    void load()
    if (detail.value?.event.id === id) await show(id)
  } catch { /* 请求失败时保留备注 */ } finally { saving.value = false }
}
</script>

<style scoped>
.filters { margin-bottom: 12px; }
.filters > * { flex: 1 1 115px; min-width: 0; }
.filters > .ant-input-group-wrapper { flex: 2 1 208px; }
.event-kind { padding: 0; white-space: normal; height: auto; text-align: left; }
.event-json { border-radius: 8px; padding: 12px; background: var(--surface-page); max-height: 300px; overflow: auto; }
h4 { margin: 18px 0 8px; }
.event-line { border-top: 1px solid var(--border-card); margin: 8px 0; padding-top: 8px; overflow-wrap: anywhere; }
</style>
