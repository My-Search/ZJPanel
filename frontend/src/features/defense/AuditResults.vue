<template>
  <section class="def-box">
    <div class="def-bar">
      <div class="def-row">
        <strong>{{ t(`defense.kind.${kind}`) }}</strong>
        <StateTag :state="coverageState(display)" />
        <span class="def-hint">{{ fmtDateTime(display?.checkedAt || '') }} · {{ result?.platform || '—' }}</span>
      </div>
      <div class="def-row">
        <a-button size="small" @click="loadHistory">{{ t('defense.history') }}</a-button>
        <a-button size="small" :disabled="!canAudit" @click="emit('audit', kind)">{{ t('hosts.defense.check') }}</a-button>
      </div>
    </div>
    <a-alert v-if="past" show-icon type="info" :message="t('defense.historical')">
      <template #action><a-button size="small" @click="past = undefined">{{ t('defense.latest') }}</a-button></template>
    </a-alert>
    <a-alert v-if="display?.error" type="error" show-icon :message="display.error" />
    <div v-if="result?.coverage" class="def-hint scan">
      {{ t('defense.coverage', { ...result.coverage }) }} <StateTag v-if="result.coverage.truncated" state="truncated" />
    </div>
    <template v-if="result?.findings?.length">
      <div class="def-bar filters">
        <span>{{ t('defense.riskBreakdown', { n: riskCount(display, 'critical'), warn: riskCount(display, 'warn'), total: result.findings.length }) }}</span>
        <a-checkbox v-model:checked="onlyRisks">{{ t('defense.onlyRisks') }}</a-checkbox>
      </div>
      <a-table :data-source="rows" :columns="columns" row-key="index" :pagination="{ pageSize: 10, size: 'small', hideOnSinglePage: true, showSizeChanger: false }" :scroll="{ x: 620 }" size="small">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'key'">
            <strong>{{ record.name || record.id }}</strong><div class="def-hint">{{ record.id }}</div>
            <StateTag :state="record.risk" />
          </template>
          <template v-if="column.key === 'value'">
            <div v-if="record.source" class="def-evidence">{{ record.source }}</div>
            <div v-if="record.access">{{ t(`defense.access.${record.access}`) }}</div>
            <div class="def-evidence">{{ record.value || '—' }}</div>
            <div v-if="record.expected" class="def-hint">{{ t('defense.expected', { value: record.expected }) }}</div>
            <div v-if="record.digest" class="def-evidence">SHA-256: {{ record.digest }}</div>
          </template>
          <template v-if="column.key === 'advice'">
            <div>{{ record.advice || '—' }}</div>
            <a-button v-if="record.fix && !past" :disabled="!canAct || acting" size="small" danger @click="askFix(record)">{{ t(`defense.actions.${record.fix}`) }}</a-button>
          </template>
        </template>
      </a-table>
    </template>
    <span v-else-if="!display?.error" class="def-hint">{{ display ? t('defense.noEvidence') : t('hosts.defense.noResults') }}</span>
    <div v-if="['accounts', 'webshell'].includes(kind)" class="def-row filters">
      <a-button size="small" :disabled="!canAct" @click="loadRecovery">{{ t('defense.recovery') }}</a-button>
      <span class="def-hint">{{ t('defense.recoveryHint') }}</span>
    </div>
  </section>
  <a-modal :open="!!history" :title="t('defense.history')" :footer="null" @cancel="history = undefined">
    <a-empty v-if="!history?.length" />
    <p v-for="run in history" :key="run.id" class="history-line">
      <StateTag :state="run.state" />
      <a-button type="link" :loading="loading === run.id" :disabled="!!loading" @click="showRun(run)">{{ fmtDateTime(run.checkedAt) }} · #{{ run.id }}</a-button>
    </p>
  </a-modal>
  <a-modal :open="!!recovery && !confirm" :title="t('defense.recovery')" :footer="null" @cancel="recovery = undefined">
    <a-empty v-if="!recovery?.length" />
    <p v-for="r in recovery" :key="r.id" class="def-evidence">
      {{ t(`defense.actions.${r.kind}`) }} · {{ fmtDateTime(r.time) }}<br />{{ r.source }} · {{ r.mode }}<br />{{ r.id }}
      <a-button danger size="small" :disabled="!canAct || acting" @click="confirm = { action: 'restore', source: r.source, id: r.id }">{{ t('defense.actions.restore') }}</a-button>
    </p>
  </a-modal>
  <a-modal :open="!!confirm" :title="confirm && t(`defense.actions.${confirm.action}`)" :confirm-loading="acting" :ok-button-props="{ danger: true, disabled: !canAct }" :mask-closable="false" @ok="apply" @cancel="confirm = undefined">
    <template v-if="confirm">
      <p>{{ t(`defense.confirm.${confirm.action}`) }}</p>
      <p class="def-evidence">{{ confirm.source }}<br />{{ confirm.id || confirm.checkedAt }}</p>
    </template>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post } from '../../api'
import { fmtDateTime } from '../../utils/format'
import StateTag from './StateTag.vue'
import { coverageState, riskCount, type AuditResult, type Check, type Finding, type Kind, type Recovery, type Run } from './types'

const props = defineProps<{ base: string; kind: Kind; check?: Check; canAudit: boolean; canAct: boolean }>()
const emit = defineEmits<{ audit: [kind: Kind]; changed: [] }>()
const { t } = useI18n()
const past = ref<Check>()
const display = computed(() => past.value || props.check)
const result = computed(() => display.value?.result)
const onlyRisks = ref(false)
const columns = computed(() => [
  { title: t('hosts.defense.colItem'), key: 'key', width: '26%' },
  { title: t('defense.evidence'), key: 'value', width: '39%' },
  { title: t('hosts.defense.colAdvice'), key: 'advice' },
])
// 处置序号来自原始快照，不能用筛选、分页后的行号。
const rows = computed(() => (result.value?.findings || []).map((f, index) => ({ ...f, index }))
  .filter(f => !onlyRisks.value || f.risk === 'critical' || f.risk === 'warn'))
const history = ref<Run[]>()
const recovery = ref<Recovery[]>()
const loading = ref<number>()
async function loadHistory() {
  history.value = await get<Run[]>(`${props.base}/history`, { kind: props.kind }).catch(() => undefined)
}
async function showRun(run: Run) {
  loading.value = run.id
  try {
    const r = await get<{ result: AuditResult }>(`${props.base}/history/${run.id}`)
    past.value = { ok: run.state !== 'failed', checkedAt: run.checkedAt, error: run.error, result: r.result }
    onlyRisks.value = false
    history.value = undefined
  } catch { /* 接口拦截器已提示 */ } finally { loading.value = undefined }
}
async function loadRecovery() {
  recovery.value = await get<Recovery[]>(`${props.base}/recovery`).catch(() => undefined)
}
const acting = ref(false)
const confirm = ref<{ action: string; source: string; id?: string; index?: number; checkedAt?: string }>()
function askFix(row: Finding & { index: number }) {
  if (!row.fix || !row.source || !props.check || past.value) return
  confirm.value = { action: row.fix, source: row.source, index: row.index, checkedAt: props.check.checkedAt }
}
async function apply() {
  if (acting.value || !props.canAct || !confirm.value) return
  const { action, index, checkedAt, id } = confirm.value
  const restoredKind = recovery.value?.find(r => r.id === id)?.kind === 'permissions' ? 'accounts' : 'webshell'
  acting.value = true
  try {
    const result = await post<{ id: string }>(`${props.base}/action`, { action, kind: props.kind, index, checkedAt, id, confirm: true }, { timeout: 40000 })
    message.success(t('defense.applied', { id: result.id }))
    confirm.value = undefined
    if (action === 'restore') await loadRecovery()
    emit('changed')
    emit('audit', action === 'restore' ? restoredKind : props.kind)
  } catch { /* 显示失败，保留原证据 */ } finally { acting.value = false }
}
</script>

<style scoped>
.filters, .scan { margin: 12px 0 8px; }
.history-line { display: flex; gap: 6px; align-items: center; flex-wrap: wrap; }
</style>
