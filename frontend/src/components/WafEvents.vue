<template>
  <div class="tools">
    <a-select v-model:value="site" show-search :options="['', ...domains].map(value => ({ value,label: value || t('edge.all') }))" />
    <a-select v-model:value="days" :options="[1,7,30].map(value => ({ value,label:t('edge.period',{days:value}) }))" />
    <a-button @click="load">{{ t('common.refresh') }}</a-button>
    <a-button :disabled="!report" @click="download({ site, days, report }, 'waf-report')">{{ t('edge.report') }}</a-button>
    <HelpTip :text="t('edge.eventHint')" />
  </div>
  <div v-if="report" class="report">
    <span v-for="key in fields" :key="key" class="report-item">
      <span class="dim">{{ t('edge.' + key) }}</span>
      <b>{{ fmtNumber(report[key]) }}</b>
    </span>
  </div>
  <a-table row-key="id" :data-source="events" size="small" :loading="loading" :pagination="{pageSize:15}" :scroll="{ x: 830 }">
    <a-table-column key="time" :title="t('waf.column.time')"><template #default="{record}">{{ fmtDateTime(record.time) }}<div class="dim">#{{ record.revision }} · {{ record.profile }}</div></template></a-table-column>
    <a-table-column key="source" :title="t('waf.column.source')"><template #default="{record}">{{ record.ip }}<div class="dim">{{ record.site }}</div></template></a-table-column>
    <a-table-column key="path" :title="t('waf.column.request')" :width="220"><template #default="{record}"><div class="path">{{ record.method }} {{ record.path }}</div></template></a-table-column>
    <a-table-column key="reason" :title="t('waf.column.rule')"><template #default="{record}">{{ t('edge.reason.'+record.reason) }}<div class="dim">{{ record.custom || record.ruleIds }}</div></template></a-table-column>
    <a-table-column key="result" :title="t('waf.column.disposal')"><template #default="{record}">{{ t('edge.result.' + record.outcome) }} {{ record.status || '' }}</template></a-table-column>
    <a-table-column key="review" :title="t('waf.column.action')" :width="150"><template #default="{record}">
      <a-space :size="4" wrap>
        <a-button v-if="!record.review" size="small" type="primary" :loading="marking === record.id" @click="markFalsePositive(record)">{{ t('edge.markFalsePositive') }}</a-button>
        <a-button size="small" @click="show(record)">{{ t(record.review ? 'edge.reviewed' : 'edge.details') }}</a-button>
      </a-space>
    </template></a-table-column>
  </a-table>
  <a-modal :open="!!selected" :title="t('edge.details')" :footer="null" @cancel="selected = undefined">
    <template v-if="selected">
      <a-descriptions :column="1" size="small" bordered>
        <a-descriptions-item label="ID">{{ selected.id }}</a-descriptions-item>
        <a-descriptions-item :label="t('edge.site')">{{ selected.site }} · {{ selected.ip }}</a-descriptions-item>
        <a-descriptions-item :label="t('waf.column.request')"><span class="path">{{ selected.method }} {{ selected.path }}</span></a-descriptions-item>
        <a-descriptions-item :label="t('edge.score')">{{ selected.score || '—' }}</a-descriptions-item>
        <a-descriptions-item label="CRS ID">{{ selected.ruleIds || '—' }}</a-descriptions-item>
        <a-descriptions-item :label="t('edge.arg')">{{ selected.param || '—' }}</a-descriptions-item>
        <a-descriptions-item v-if="selected.banUntil && !selected.banUntil.startsWith('0001')" :label="t('edge.until')">{{ fmtDateTime(selected.banUntil) }}</a-descriptions-item>
      </a-descriptions>
      <a-textarea v-model:value="reason" :rows="3" :maxlength="160" :placeholder="t('edge.reviewHint')" />
      <a-space wrap style="margin-top:12px">
        <a-button type="primary" :loading="saving" :disabled="reason.trim() === selected.review" @click="save">{{ t('common.save') }}</a-button>
        <a-button v-if="selected.review && selected.rule && selected.param" @click="propose">{{ t('edge.propose') }}</a-button>
      </a-space>
    </template>
  </a-modal>
</template>
<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, put } from '../api'
import { fmtDateTime, fmtNumber } from '../utils/format'
import { edgeURL, download, type EdgeEvent, type Exception } from './edgeWaf'
import HelpTip from '../shared/ui/HelpTip.vue'
const props = defineProps<{ domains: string[]; onlyReviews: boolean }>()
const emit = defineEmits<{ exception: [value: Exception] }>()
const { t } = useI18n()
const fields = ['checks', 'matches', 'blocked', 'unconfirmed', 'bans', 'reviews'] as const
type Report = Record<typeof fields[number], number>
const report = ref<Report>()
const events = ref<EdgeEvent[]>([])
const site = ref(''), days = ref(1), loading = ref(false), saving = ref(false), marking = ref('')
const selected = ref<EdgeEvent>(), reason = ref('')
let sequence = 0
async function load() {
  const order = ++sequence
  loading.value = true
  report.value = undefined
  events.value = []
  const filter = { site: site.value, days: days.value }
  try {
    const [r, list] = await Promise.all([
      get<Report>(edgeURL + '/report', filter),
      get<EdgeEvent[]>(edgeURL + '/events', { ...filter, review: props.onlyReviews ? 1 : 0 }),
    ])
    if (order === sequence) { report.value = r; events.value = list || [] }
  } catch { /* 请求拦截器已提示，不展示上一次的结果 */ }
  finally { if (order === sequence) loading.value = false }
}
async function markFalsePositive(event: EdgeEvent) {
  if (marking.value) return
  marking.value = event.id
  try {
    const note = t('edge.falsePositiveNote')
    await put(`${edgeURL}/events/${event.id}/review`, { reason: note })
    event.review = note
    if (event.rule && event.param) {
      emit('exception', { site: event.site, method: event.method, path: event.path, rule: event.rule, arg: event.param })
    } else {
      message.info(t('edge.reviewNoException'))
      await load()
    }
  } catch { /* 保存失败保留原状态 */ }
  finally { marking.value = '' }
}
function show(item: EdgeEvent) { selected.value = item; reason.value = item.review }
async function save() {
  const event = selected.value, note = reason.value.trim()
  if (!event || saving.value) return
  saving.value = true
  try {
    await put(`${edgeURL}/events/${event.id}/review`, { reason: note })
    event.review = note
    await load()
  } catch { /* 保存失败保留输入 */ }
  finally { saving.value = false }
}
function propose() {
  if (!selected.value) return
  const { site, path, method, rule, param } = selected.value
  selected.value = undefined
  emit('exception', { site, path, method, rule, arg: param })
}
watch([site, days, () => props.onlyReviews], load, { immediate: true })
</script>
<style scoped>.tools { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-bottom: 8px; }
.tools > .ant-select { width: 150px; max-width: 100%; }
.report { display: flex; flex-wrap: wrap; gap: 6px 18px; margin-bottom: 8px; font-size: 12px; font-variant-numeric: tabular-nums; }
.report-item { display: inline-flex; align-items: baseline; gap: 6px; }
.report-item b { font-size: 13px; color: var(--color-ink); }
.path { overflow-wrap: anywhere; font-family: monospace; }
</style>
