<template>
  <div class="change-info">
    <div class="target">
      <a-tag :color="change.risk === 'high' ? 'red' : 'orange'">{{ t(`opsRecords.risk.${change.risk}`) }}</a-tag>
      <span v-if="change.hostId">{{ change.hostName }} {{ t('opsRecords.host', { id: change.hostId }) }} · </span>
      <strong>{{ change.target }}</strong>
      <span v-if="change.action || change.operation"> · {{ change.action }} {{ change.operation }}</span>
    </div>
    <div v-if="change.reason">{{ t('opsRecords.reason') }} {{ change.reason }}</div>
    <div v-if="change.risk === 'high'" class="meta">{{ t('opsRecords.impact') }}</div>
    <div v-if="change.siteNames?.length">{{ t('opsRecords.related') }} {{ change.siteNames.join(', ') }}</div>
    <div class="meta">{{ t(`opsRecords.check.${change.check}`) }} · {{ t(`opsRecords.recovery.${change.recovery}`) }}</div>
    <pre v-if="change.diff" class="diff"><span v-for="(line, i) in change.diff.split('\n')" :key="i" :class="{ add: line.startsWith('+'), remove: line.startsWith('-') }">{{ line }}{{ '\n' }}</span></pre>
    <code v-if="change.evidence">{{ change.evidence }}</code>
    <details v-if="change.before || change.after">
      <summary>SHA-256</summary>
      <code v-if="change.before">− {{ change.before }}</code>
      <code v-if="change.after">+ {{ change.after }}</code>
    </details>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { OpsChange } from '../../store/opsagent'

defineProps<{ change: OpsChange }>()
const { t } = useI18n()
</script>

<style scoped>
.change-info { grid-template-columns: minmax(0, 1fr); margin: 8px 0; display: grid; gap: 5px; overflow-wrap: anywhere; font-size: 13px; }
.meta, summary { color: var(--color-slate); font-size: 12px; }
summary { cursor: pointer; }
.diff, code { display: block; padding: 6px 9px; background: rgba(128,128,128,.08); font-size: 12px; border-radius: 6px; }
.diff { margin: 0; max-height: 170px; overflow: auto; white-space: pre-wrap; }
.add { background: rgba(16,185,129,.18); }
.remove { background: rgba(239,68,68,.16); }
</style>
