<template>
  <h4>{{ t('edge.replay') }}</h4>
  <p class="note">{{ t('edge.replayHint') }}</p>
  <a-textarea v-model:value="source" :aria-label="t('edge.replayInput')" :rows="7" :disabled="busy" spellcheck="false" autocomplete="off" />
  <div class="row">
    <a-button :loading="busy" :disabled="!source.trim()" @click="run">{{ t('edge.replay') }}</a-button>
    <a-button :disabled="busy" @click="fileInput?.click()">{{ t('edge.sampleImport') }}</a-button>
    <a-button :disabled="busy" @click="exportSamples">{{ t('edge.sampleExport') }}</a-button>
    <a-button v-if="result" @click="download(result, 'waf-replay')">{{ t('edge.export') }}</a-button>
    <span v-if="fileName" class="note">{{ fileName }}</span>
    <input ref="fileInput" type="file" accept=".json,application/json" class="hidden" @change="importFile" />
  </div>
  <template v-if="result">
    <a-alert show-icon :type="result.falsePositive || result.falseNegative || result.partial ? 'warning' : 'info'"
      :message="t('edge.replayResult', { ...result })" :description="t('edge.replayLabels', { ...result })" />
    <a-table :data-source="result.rows" row-key="index" size="small" :pagination="{ pageSize: 10, size: 'small' }" :scroll="{ x: 720 }">
      <a-table-column key="index" title="#" data-index="index" :width="50" />
      <a-table-column key="profile" :title="t('edge.profiles')" data-index="profile" />
      <a-table-column key="result" :title="t('waf.column.disposal')">
        <template #default="{ record }">
          {{ t('edge.result.' + outcome(record)) }} {{ record.status || '' }}
          <div v-if="record.expect" :class="{ mismatch: (record.expect === 'deny') !== !!record.status }">
            {{ t('edge.replayExpect', { value: t('edge.actions.' + record.expect) }) }}
          </div>
        </template>
      </a-table-column>
      <a-table-column key="latency" :title="t('edge.latencyMS')" :width="90">
        <template #default="{ record }">{{ record.latencyUS ? (record.latencyUS / 1000).toFixed(2) + ' ms' : '—' }}</template>
      </a-table-column>
      <a-table-column key="risk" :title="t('edge.riskScore')" :width="100">
        <template #default="{ record }">
          <span v-if="record.risk">{{ record.risk }}</span><span v-else>—</span>
          <div v-if="record.bot" class="note">{{ t('edge.botKinds.' + record.bot) }}</div>
        </template>
      </a-table-column>
      <a-table-column key="signals" :title="t('edge.signals')" :width="160">
        <template #default="{ record }">
          <a-tag v-for="s in record.signals || []" :key="s">{{ t('edge.signal.' + s) }}</a-tag>
          <span v-if="!(record.signals || []).length">—</span>
        </template>
      </a-table-column>
      <a-table-column key="rule" :title="t('waf.column.rule')">
        <template #default="{ record }">
          {{ record.reason ? t('edge.reason.' + record.reason) : '—' }}
          <div class="note">{{ record.custom || record.ruleIds }}</div>
          <div v-if="record.partial" class="note">{{ t('edge.partialEvent') }}</div>
        </template>
      </a-table-column>
    </a-table>
  </template>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { post } from '../../api'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { download, edgeURL, type Policy } from '../edgeWaf'

interface Row {
  index: number; profile: string; status: number; action: string; reason: string
  ruleIds: string; custom: string; partial: boolean; expect: string
  risk: number; bot: string; signals?: string[]; latencyUS: number; inspected: boolean
}
interface ReplayResult {
  rows: Row[]; wouldDeny: number; allowed: number; off: number; inspected: number; partial: number
  labeled: number; falsePositive: number; falseNegative: number
}
const props = defineProps<{ config: Policy }>()
const { t } = useI18n()
const { domains } = useEdgeWaf()
const source = ref(JSON.stringify([{
  site: domains.value[0] || 'example.org', ip: '192.0.2.1', method: 'POST', uri: '/order',
  headers: { 'Content-Type': ['application/json'] }, body: '{"order":42}', offsetMS: 0, expect: 'allow',
}], null, 2))
const busy = ref(false), result = ref<ReplayResult>(), fileName = ref('')
const fileInput = ref<HTMLInputElement>()
watch(source, () => { result.value = undefined })
function parseSamples(text: string): unknown[] | undefined {
  let samples: unknown
  try { samples = JSON.parse(text) } catch { return }
  return Array.isArray(samples) && samples.length && samples.length <= 200 ? samples : undefined
}
async function importFile(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  if (file.size > 4 << 20) return message.warning(t('edge.sampleTooLarge'))
  const samples = parseSamples(await file.text())
  if (!samples) return message.warning(t('edge.sampleInvalid'))
  source.value = JSON.stringify(samples, null, 2)
  fileName.value = file.name
  message.success(t('edge.sampleImported', { n: samples.length }))
}
function exportSamples() {
  const samples = parseSamples(source.value)
  if (!samples) return message.warning(t('edge.sampleInvalid'))
  download(samples, 'waf-samples')
}
function outcome(row: Row) {
  if (row.status) return 'wouldDeny'
  if (row.action === 'off') return 'off'
  return row.reason ? 'observe' : 'allow'
}
async function run() {
  result.value = undefined
  const samples = parseSamples(source.value)
  if (!samples) {
    message.warning(t('edge.replayInput'))
    return
  }
  busy.value = true
  try {
    result.value = await post<ReplayResult>(edgeURL + '/replay', { config: props.config, samples })
  } catch { /* 由 API 层显示错误，不保留旧结果 */ }
  finally { busy.value = false }
}
</script>

<style scoped>
textarea { font: 12px/1.6 ui-monospace, monospace; }
.mismatch { color: var(--ant-color-error, #cf1322); font-weight: 600; }
.hidden { display: none; }
</style>
