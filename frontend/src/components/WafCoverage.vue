<template>
  <div class="coverage">
    <component :is="warning ? ExclamationCircleOutlined : InfoCircleOutlined" aria-hidden="true" />
    <strong>{{ t('edge.coverage') }}</strong>
    <span class="brief">{{ summary }}</span>
    <a-button size="small" type="link" @click="open = true">{{ t('edge.checkSites') }}</a-button>
    <a-button size="small" @click="emit('configure')">{{ t('waf.tab.edge') }}</a-button>
  </div>
  <a-drawer v-model:open="open" :title="t('edge.coverage')" width="min(720px, 100vw)" destroy-on-close>
    <template #extra><a-button :loading="loading" @click="load">{{ t('common.refresh') }}</a-button></template>
    <a-alert v-if="!data" type="warning" show-icon :message="t('edge.healthUnknown')" />
    <template v-else>
      <a-alert :type="warning ? 'warning' : 'info'" show-icon :message="summary" :description="t('edge.coverageHint')" />
      <a-alert v-if="data.sampleError" class="section" type="warning" show-icon :message="t('edge.samplesUnavailable')" />
      <a-alert v-if="data.unconfirmed" class="section" type="warning" show-icon :message="t('edge.receiptWarning', { n: data.unconfirmed })" />
      <a-alert v-if="data.proxySamples" class="section" type="warning" show-icon :message="t('edge.proxyWarning', { n: data.proxySamples, total: data.logSamples })">
        <template #action><a-button size="small" @click="open = false; emit('proxy')">{{ t('waf.realIp.title') }}</a-button></template>
      </a-alert>
      <a-alert v-if="losses" class="section" type="warning" show-icon :message="t('edge.lossWarning', { n: losses })" :description="t('edge.lossHint')" />
      <a-input v-model:value="search" allow-clear :placeholder="t('edge.site')" class="section" />
      <a-empty v-if="!rows.length" :description="t('common.empty')" />
      <a-list v-else size="small" :data-source="rows" :pagination="rows.length > 10 ? { pageSize: 10, size: 'small' } : false">
        <template #renderItem="{ item }">
          <a-list-item>
            <div class="site">
              <div class="title"><strong>{{ item.domain }}</strong>
                <span v-if="item.enabled && item.include !== 'panel'">{{ t('edge.' + item.mode) }}<template v-if="item.routes"> · {{ t('edge.routeCount', { n: item.routes }) }}</template></span>
              </div>
              <div>{{ t('edge.cover.' + status(item)) }}</div>
              <div v-if="item.last" class="muted">HTTP {{ item.http }} · HTTPS {{ item.https }} · HTTP/2 {{ item.http2 }} · {{ t('edge.bodies', { n: item.bodies }) }} · {{ fmtDateTime(item.last * 1000) }}</div>
              <div v-if="item.bodies" class="muted">{{ t('edge.bodyCoverage', { n: item.inspected, h2: item.http2Inspected }) }}</div>
              <div v-if="item.rewritten" class="muted">{{ t('edge.rewritten', { n: item.rewritten }) }}</div>
              <div v-if="item.skipped">{{ t('edge.skipped', { n: item.skipped }) }}</div>
              <div v-if="item.enabled && item.include !== 'panel' && item.mode !== 'off'" class="muted">{{ t('edge.inspection') }} · {{ t('edge.' + (item.inspection || 'off')) }}</div>
            </div>
          </a-list-item>
        </template>
      </a-list>
      <a-collapse class="section" ghost>
        <a-collapse-panel key="worker" :header="t('edge.workerState')">
          <a-descriptions size="small" :column="1">
            <a-descriptions-item :label="t('edge.revisions')">#{{ data.revision }} / #{{ data.running }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.workerState')">{{ t(data.worker.online ? 'edge.connected' : 'edge.statusOffline') }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.latency')">{{ data.worker.samples ? `${data.worker.p95} / ${data.worker.p99} μs (${data.worker.samples})` : '—' }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.queue')">{{ data.worker.queue }} / {{ data.worker.errors }} / {{ data.worker.overloads || 0 }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.memory')">{{ fmtBytes(data.worker.bodyBytes || 0) }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.workerTraffic')">{{ (data.worker.qps || 0).toFixed(2) }} QPS · {{ t('edge.workerAllowed', { p: (data.worker.allowPercent || 0).toFixed(1) }) }} · {{ t('edge.workerTimeout', { p: (data.worker.timeoutPercent || 0).toFixed(2) }) }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.workerResources')">{{ (data.worker.cpu || 0).toFixed(1) }}% · {{ fmtBytes(Number(data.worker.rss || 0)) }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.workerDrops')">
              {{ t('edge.workerDropEvents', { n: data.worker.droppedEvents || 0 }) }} · {{ t('edge.workerDropReceipts', { n: data.worker.droppedReceipts || 0 }) }}
            </a-descriptions-item>
            <a-descriptions-item :label="t('edge.workerResponses')">
              {{ t('edge.workerResponseCounts', { n: data.worker.responses || 0, missed: data.worker.missedResponses || 0, truncated: data.worker.truncated || 0 }) }}
            </a-descriptions-item>
            <a-descriptions-item v-if="data.worker.loaded?.length" :label="t('edge.workerLoaded')">{{ data.worker.loaded.map(id => '#' + id).join(' / ') }}</a-descriptions-item>
          </a-descriptions>
          <div class="rule-head">
            <strong>{{ t('edge.rulePerf') }}</strong>
            <span class="muted">{{ t('edge.rulePerfHint') }}</span>
          </div>
          <a-empty v-if="!ruleRows.length" :description="t('common.empty')" />
          <a-table v-else :data-source="ruleRows" row-key="key" size="small" :pagination="false" :scroll="{ x: 560 }">
            <a-table-column key="revision" :title="t('edge.revision')" :width="70"><template #default="{ record }">#{{ record.revision }}</template></a-table-column>
            <a-table-column key="name" :title="t('waf.column.rule')" data-index="name" />
            <a-table-column key="checks" :title="t('edge.ruleChecks')" data-index="checks" :width="80" />
            <a-table-column key="matches" :title="t('edge.ruleMatches')" data-index="matches" :width="80" />
            <a-table-column key="avg" :title="t('edge.ruleAvg')" :width="100">
              <template #default="{ record }">{{ record.avgUS.toFixed(1) }} μs</template>
            </a-table-column>
            <a-table-column key="rate" :title="t('edge.ruleRate')" :width="80">
              <template #default="{ record }">{{ record.rate.toFixed(2) }}%</template>
            </a-table-column>
          </a-table>
        </a-collapse-panel>
      </a-collapse>
    </template>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ExclamationCircleOutlined, InfoCircleOutlined } from '@ant-design/icons-vue'
import { getQuiet, fmtBytes } from '../api'
import { fmtDateTime } from '../utils/format'
import { edgeURL, type Coverage } from './edgeWaf'
import { usePolling } from '../composables/usePolling'
const props = defineProps<{ active: boolean }>()
const emit = defineEmits<{ configure: []; proxy: [] }>()
const { t } = useI18n()
const data = ref<Coverage>(), loading = ref(false), open = ref(false), search = ref('')
type Site = Coverage['sites'][number]
function status(s: Site) {
  if (!s.enabled || s.include === 'panel') return s.include
  if (s.mode === 'off' && !s.routes) return 'off'
  if (s.include !== 'present') return s.include
  if (!data.value?.ready) return 'unready'
  if (data.value.sampleError) return 'unknownSamples'
  return s.last ? 'seen' : 'waiting'
}
const attention = (s: Site) => !!s.skipped || ['missing', 'partial', 'unready', 'unknown'].includes(status(s))
const rows = computed(() => (data.value?.sites || []).filter(s => s.domain.toLowerCase().includes(search.value.trim().toLowerCase())).sort((a, b) => Number(attention(b)) - Number(attention(a))))
const managed = computed(() => data.value?.sites.filter(s => s.enabled && s.include !== 'panel') || [])
const problems = computed(() => managed.value.filter(attention).length)
const ruleRows = computed(() => (data.value?.worker.rules || []).map(r => ({
  ...r, key: `${r.revision}-${r.name}`,
  avgUS: r.checks ? r.nanos / r.checks / 1000 : 0,
  rate: r.checks ? 100 * r.matches / r.checks : 0,
})))
const losses = computed(() => {
  const w = data.value?.worker
  return w ? (w.droppedEvents || 0) + (w.droppedReceipts || 0) + (w.missedResponses || 0) + (w.truncated || 0) : 0
})
const warning = computed(() => !!data.value && (!!problems.value || !!data.value.sampleError || !!data.value.unconfirmed || !!data.value.proxySamples || !!losses.value || (data.value.active && !data.value.ready)))
const summary = computed(() => {
  const d = data.value
  if (!d) return t(loading.value ? 'edge.statusUnknown' : 'edge.healthUnknown')
  if (d.active && !d.ready) return t(d.worker.writeFailed ? 'edge.writeFailed' : !d.worker.online ? 'edge.statusOffline' : 'edge.drift')
  if (d.sampleError) return t('edge.samplesUnavailable')
  if (d.unconfirmed) return t('edge.receiptWarning', { n: d.unconfirmed })
  if (d.proxySamples) return t('edge.proxyRisk')
  if (losses.value) return t('edge.lossWarning', { n: losses.value })
  if (!d.active) return t('edge.statusInactive')
  return t('edge.coverageSummary', { total: managed.value.length, seen: managed.value.filter(s => status(s) === 'seen').length, n: problems.value })
})
async function load() {
  if (loading.value) return
  loading.value = true
  try {
    const v = await getQuiet<Coverage>(edgeURL + '/coverage')
    data.value = v?.worker && Array.isArray(v.sites) ? v : undefined
  } catch { data.value = undefined } finally { loading.value = false }
}
watch(() => props.active, on => { if (on) void load() }, { immediate: true })
usePolling(load, 60000, { immediate: false, enabled: () => props.active })
</script>

<style scoped>
.coverage, .title { display: flex; align-items: center; gap: 6px 10px; flex-wrap: wrap; }
.coverage { border: 1px solid var(--border-card); border-radius: var(--radius-cards); background: var(--surface-card); padding: 9px 12px; font-size: 13px; }
.brief { flex: 1 1 200px; }
.section { margin-top: 14px; }
.site { display: grid; gap: 3px; min-width: 0; font-size: 13px; overflow-wrap: anywhere; }
.muted { color: var(--color-slate); font-size: 12px; }
.rule-head { display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px 10px; margin: 12px 0 6px; }
</style>
