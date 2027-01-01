<template>
  <a-card size="small" :title="t('edge.timeline')">
    <template #extra>
      <a-dropdown :disabled="!rows.length">
        <a-button size="small">{{ t('edge.export') }}</a-button>
        <template #overlay><a-menu @click="({key}: {key: string | number}) => save(key === 'csv')">
          <a-menu-item key="json">JSON</a-menu-item><a-menu-item key="csv">CSV</a-menu-item>
        </a-menu></template>
      </a-dropdown>
    </template>
    <div class="filters">
      <a-select v-model:value="filter.site" show-search :options="[{ value: '', label: t('edge.all') }, ...domainNames]" />
      <a-select v-model:value="filter.days" :options="[1,7,30].map(value => ({ value, label: t('edge.period', { days: value }) }))" />
      <a-input v-model:value="filter.ip" allow-clear placeholder="IP" @press-enter="load" />
      <a-button :loading="loading" @click="load">{{ t('waf.hits.query') }}</a-button>
      <a-button type="link" @click="expanded = !expanded">{{ t('edge.filters') }}</a-button>
    </div>
    <div v-if="expanded" class="filters">
      <a-input v-model:value="filter.path" allow-clear :placeholder="t('edge.pathFilter')" @press-enter="load" />
      <a-input v-model:value="filter.rule" allow-clear :placeholder="t('edge.ruleId')" @press-enter="load" />
      <a-input v-model:value="filter.requestId" allow-clear placeholder="Request ID" @press-enter="load" />
      <a-button @click="reset">{{ t('common.reset') }}</a-button>
    </div>
    <p class="hint">{{ t('edge.timelineHint') }}</p>
    <a-table :data-source="rows" row-key="key" size="small" :loading="loading" :pagination="{ pageSize: 15, size: 'small' }" :scroll="{ x: 720 }">
      <a-table-column key="time" :title="t('waf.column.time')"><template #default="{record}">{{ fmtDateTime(record.time) }}<div class="hint">{{ t('edge.sources.' + record.source) }}</div></template></a-table-column>
      <a-table-column key="site" :title="t('waf.column.source')"><template #default="{record}">{{ record.site || '—' }}<div><a v-if="record.ip" @click="focus(record.ip, '')">{{ record.ip }}</a></div></template></a-table-column>
      <a-table-column key="rule" :title="t('waf.column.rule')">
        <template #default="{record}">
          {{ reason(record) }}
          <div class="hint">{{ record.rule }} <template v-if="record.count > 1">× {{ record.count }}</template></div>
          <div v-if="record.location" class="hint path">{{ t('edge.loc.' + record.location) }} {{ record.param }}</div>
        </template>
      </a-table-column>
      <a-table-column key="path" :width="210" :title="t('waf.column.request')"><template #default="{record}"><div class="path">{{ record.method }} {{ record.path }}</div>
        <a v-if="record.requestId" @click="focus('', record.requestId)">{{ t(record.count > 1 ? 'edge.first' : 'edge.related') }}</a></template></a-table-column>
      <a-table-column key="outcome" :title="t('waf.column.disposal')"><template #default="{record}">{{ result(record) }}<div v-if="record.banSite" class="hint">{{ record.banSite }}</div></template></a-table-column>
    </a-table>
  </a-card>
</template>
<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { get } from '../../api'
import { fmtDateTime } from '../../utils/format'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { download, edgeURL } from '../edgeWaf'
interface Row {
  source: 'edge' | 'log' | 'behavior'; time: string; count: number; site: string; ip: string; path: string; requestId?: string
  rule: string; reason: string; outcome: string; method?: string; severity?: string; banSite?: string
  revision?: number; location?: string; param?: string; confidence?: string; action?: string
}
const { t } = useI18n()
const { domainNames, ensureLoaded } = useEdgeWaf()
const initial = { site: '', days: 1, ip: '', rule: '', path: '', requestId: '' }
const filter = reactive({ ...initial })
const expanded = ref(false), loading = ref(false), rows = ref<(Row & { key: number })[]>([])
const reason = (r: Row) => r.source === 'edge' ? t('edge.reason.' + r.reason) : r.reason
const result = (r: Row) => r.source === 'edge' ? t('edge.result.' + r.outcome) : r.source === 'log' ? t('edge.outcome.' + (r.outcome || 'unknown')) : t('edge.alertOnly')
let seq = 0
async function load() {
  const request = ++seq
  loading.value = true
  rows.value = []
  try {
    const items = await get<Row[]>(edgeURL + '/timeline', { ...filter })
    if (request === seq) rows.value = items.map((r, key) => ({ ...r, key }))
  } catch { /* 由 API 层显示错误，绝不保留上一次结果 */ }
  finally { if (request === seq) loading.value = false }
}
function focus(ip: string, requestId: string) {
  Object.assign(filter, initial, { days: filter.days, ip, requestId })
  expanded.value = !!requestId
  void load()
}
function reset() { Object.assign(filter, initial); void load() }
function save(csv: boolean) {
  const data = rows.value.map(({ key: _, ...r }) => r)
  if (!csv) { download(data, 'waf-events'); return }
  const keys: (keyof Row)[] = [
    'time', 'source', 'requestId', 'site', 'ip', 'method', 'path', 'rule', 'reason', 'revision',
    'location', 'param', 'confidence', 'severity', 'action', 'outcome', 'banSite', 'count',
  ]
  const cell = (value: unknown) => {
    const text = String(value ?? '').replace(/"/g, '""')
    return `"${/^\s*[=+@-]/.test(text) ? "'" : ''}${text}"`
  }
  download('\ufeff' + [keys.join(','), ...data.map(r => keys.map(k => cell(r[k])).join(','))].join('\r\n'), 'waf-events')
}
onMounted(() => { void ensureLoaded(); void load() })
</script>
<style scoped>
.filters { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 10px; }
.filters > :is(.ant-select, .ant-input-affix-wrapper) { flex: 1 1 135px; max-width: 320px; min-width: 0; }
.hint { font-size: 12px; color: var(--color-slate); }
.path { overflow-wrap: anywhere; }
</style>
