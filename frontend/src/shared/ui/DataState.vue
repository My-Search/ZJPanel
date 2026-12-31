<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import StatusBadge from './StatusBadge.vue'
import type { DataPhase } from './metrics'

defineProps<{ phase: DataPhase; label?: string; retry?: boolean }>()
defineEmits<{ retry: [] }>()
const { t } = useI18n()
</script>

<template>
  <div v-if="phase !== 'ready'" class="data-state" role="status">
    <template v-if="phase === 'loading'"><a-spin size="small" />{{ t('common.loading') }}</template>
    <StatusBadge v-else :tone="phase === 'error' ? 'critical' : phase === 'stale' ? 'warn' : 'muted'">
      {{ label || t(`uiState.${phase}`) }}
    </StatusBadge>
    <a-button v-if="retry && (phase === 'error' || phase === 'stale')" size="small" type="link" @click="$emit('retry')">{{ t('common.retry') }}</a-button>
  </div>
</template>

<style scoped>
.data-state { display: flex; align-items: center; flex-wrap: wrap; gap: var(--row-gap); color: var(--color-slate); font-size: 12px; }
.data-state :deep(.status-badge) { white-space: normal; overflow-wrap: anywhere; }
</style>
