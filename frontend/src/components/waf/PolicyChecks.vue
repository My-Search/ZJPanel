<template>
  <template v-if="historyMode">
    <p class="note">{{ t(autoSave ? 'edge.historyAutoHint' : 'edge.historyHint') }}</p>
    <a-empty v-if="!history.length" :description="t('common.empty')" />
    <div v-else class="history-list">
      <div v-for="version in history" :key="version.id" class="row group history-row">
        <span class="history-meta">
          <span>#{{ version.id }} · {{ fmtDateTime(version.createdAt) }}</span>
          <a-tag v-if="currentRevision === version.id" color="green">{{ t('edge.currentVersion') }}</a-tag>
        </span>
        <a-button :loading="restoring === version.id" :disabled="!!restoring" @click="loadVersion(version.id)">{{ t(autoSave ? 'edge.applyVersion' : 'edge.restore') }}</a-button>
      </div>
    </div>
  </template>
  <template v-else>
    <a-tabs v-model:activeKey="mode" size="small" class="verify-tabs">
      <a-tab-pane key="preview" :tab="t('edge.preview')">
        <p class="note">{{ t('edge.previewHint') }}</p>
        <a-button :loading="busy" @click="preview">{{ t('edge.preview') }}</a-button>
        <a-alert v-if="result" style="margin-top:12px" show-icon :type="result.successful ? 'warning' : 'info'" :message="t('edge.previewResult', { ...result })" />
      </a-tab-pane>

      <a-tab-pane key="simulate" :tab="t('edge.simulate')">
        <a-form layout="vertical">
          <p class="note">{{ t('edge.simHint') }}</p>
          <div class="grid">
            <a-form-item :label="t('edge.site')"><a-input v-model:value="sample.site" /></a-form-item>
            <a-form-item label="IP"><a-input v-model:value="sample.ip" /></a-form-item>
            <a-form-item label="HTTP"><a-input v-model:value="sample.method" /></a-form-item>
            <a-form-item label="URI"><a-input v-model:value="sample.uri" /></a-form-item>
          </div>
          <a-form-item label="Headers"><a-textarea v-model:value="headers" :rows="2" /></a-form-item>
          <a-form-item label="Body"><a-textarea v-model:value="sample.body" :rows="3" /></a-form-item>
          <a-button :loading="busy" @click="simulate">{{ t('edge.simulate') }}</a-button>
        </a-form>
        <a-alert
          v-if="decision" style="margin-top:12px" show-icon
          :type="decision.status ? 'warning' : 'info'"
          :message="t('edge.result.' + decision.outcome)"
          :description="[decision.profile, decision.status || '', decision.reason && t('edge.reason.' + decision.reason), decision.ruleIds, customRule(decision), decision.location, decision.param].filter(Boolean).join(' · ')"
        />
      </a-tab-pane>

      <a-tab-pane key="replay" :tab="t('edge.replay')">
        <ReplaySamples :config="config" />
      </a-tab-pane>
    </a-tabs>
  </template>
</template>
<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post } from '../../api'
import { fmtDateTime } from '../../utils/format'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { customRule, edgeURL, type EdgeEvent, type Policy, type EdgeView } from '../edgeWaf'
import ReplaySamples from './ReplaySamples.vue'

const props = defineProps<{
  config: Policy
  history: EdgeView['history']
  historyMode: boolean
  autoSave?: boolean
  currentRevision?: number
}>()
const emit = defineEmits<{ restore: [value: Policy] }>()
const { t } = useI18n()
const { domains } = useEdgeWaf()
const mode = ref<'preview' | 'simulate' | 'replay'>('preview')
const restoring = ref<number>(), busy = ref(false)
const sample = reactive({ site: domains.value[0] || 'example.org', ip: '192.0.2.1', method: 'POST', uri: '/', body: '{}' })
const headers = ref('Content-Type: application/json')
const result = ref<{ samples: number; matches: number; wouldDeny: number; successful: number }>()
const decision = ref<EdgeEvent>()
let generation = 0
watch([sample, headers], () => { generation++; decision.value = undefined })
async function loadVersion(id: number) {
  restoring.value = id
  try { emit('restore', await get<Policy>(`${edgeURL}/versions/${id}`)) }
  finally { restoring.value = undefined }
}
async function preview() {
  busy.value = true
  result.value = undefined
  try { result.value = await post<typeof result.value>(edgeURL + '/preview', props.config) }
  finally { busy.value = false }
}
async function simulate() {
  const parsed: Record<string, string[]> = Object.create(null)
  for (const line of headers.value.split('\n').filter(s => s.trim())) {
    const split = line.indexOf(':')
    if (split < 1) { message.warning(t('edge.invalidHeader')); return }
    const name = line.slice(0, split).trim()
    ;(parsed[name] ??= []).push(line.slice(split + 1).trim())
  }
  busy.value = true
  decision.value = undefined
  const current = generation
  try {
    const value = await post<EdgeEvent>(edgeURL + '/simulate', { config: props.config, ...sample, headers: parsed })
    if (current === generation) decision.value = value
  } finally { busy.value = false }
}
</script>
<style scoped>
.history-list { display: grid; gap: 6px; max-height: 360px; overflow-y: auto; padding-right: 2px; }
.history-row { margin: 0 !important; }
.history-meta { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
.verify-tabs :deep(.ant-tabs-nav) { margin-bottom: 10px; }
</style>
