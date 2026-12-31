<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import StatusBadge from './StatusBadge.vue'
import { isNumber, metricTone, type Metric } from './metrics'

const props = defineProps<{ metric: Metric; loading?: boolean }>()
const { t } = useI18n()
const tone = computed(() => metricTone(props.metric.percent))
</script>

<template>
  <article class="metric-card" :data-tone="tone" :aria-busy="loading" :title="metric.title || metric.detail">
    <div class="metric-heading">
      <span>{{ metric.label }}</span>
      <StatusBadge v-if="tone === 'warn' || tone === 'critical'" :tone="tone">{{ t(`uiState.${tone}`) }}</StatusBadge>
    </div>
    <div v-if="loading" class="placeholder" />
    <template v-else>
      <div class="metric-value">{{ metric.value ?? '—' }}<small v-if="metric.value != null">{{ metric.unit }}</small></div>
      <div class="metric-detail" :title="metric.detail">{{ metric.detail || (metric.value == null ? t('common.empty') : '') }}</div>
      <div v-if="isNumber(metric.percent)" class="meter" role="meter" :aria-label="metric.label" aria-valuemin="0" aria-valuemax="100" :aria-valuenow="Math.min(100, Math.max(0, metric.percent))">
        <div :style="{ width: `${Math.min(100, Math.max(0, metric.percent))}%` }" />
      </div>
    </template>
  </article>
</template>

<style scoped>
.metric-card { min-width: 0; position: relative; padding: 12px var(--section-padding) 16px; background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); font-variant-numeric: tabular-nums; }
.metric-heading { display: flex; align-items: center; flex-wrap: wrap; justify-content: space-between; gap: 4px; font-size: 13px; line-height: 20px; color: var(--color-slate); }
.metric-value { margin-block: 3px; font-size: clamp(21px, 2vw, 27px); font-weight: 650; line-height: 1.25; color: var(--color-ink); overflow-wrap: anywhere; }
[data-tone='warn'] .metric-value, [data-tone='critical'] .metric-value { color: var(--tone); }
small { margin-inline-start: 3px; font-size: 13px; font-weight: 500; }
.metric-detail { font-size: 12px; color: var(--color-slate); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.meter { position: absolute; inset: auto var(--section-padding) 8px; height: 3px; background: var(--border-card); border-radius: 4px; }
.meter div { height: 100%; border-radius: 4px; background: var(--metric-mark); }
[data-tone='warn'] .meter div, [data-tone='critical'] .meter div { background: var(--tone); }
.placeholder { height: 54px; background: linear-gradient(var(--border-card) 0 0) 0 6px / 42% 24px, linear-gradient(var(--border-card) 0 0) 0 41px / 75% 12px; background-repeat: no-repeat; }
/* 主机页有两级侧栏，实际可用宽度比视口窄，依容器宽度切换为两列。 */
@container (max-width: 740px) {
  .metric-card { grid-column: span 2; }
  .metric-detail { white-space: normal; overflow-wrap: anywhere; }
}
@media (forced-colors: active) { .meter div { background: Highlight; forced-color-adjust: none; } }
</style>
