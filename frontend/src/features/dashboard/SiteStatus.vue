<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { Site } from '../../api/resources'
import StatusBadge from '../../shared/ui/StatusBadge.vue'
import { checkStatusLabel, checkTip } from '../../utils/siteCheck'
import { certificateDays, monitored } from './health'

defineProps<{ rows: Site[] }>()
const { t } = useI18n()
function status(site: Site) {
  if (site.disabled) return t('dashboard.sites.disabled')
  if (site.enabled === false) return t('dashboard.sites.stopped')
  if (site.maintenance) return t('dashboard.sites.maintenance')
  if (site.checkEnabled === false) return t('apps.check.disabled')
  return checkStatusLabel(t, site.check?.status)
}
</script>

<template>
  <div class="sites-scroll">
    <table :aria-label="t('dashboard.sites.title')">
      <thead><tr>
        <th>{{ t('dashboard.sites.col.domain') }}</th><th>{{ t('common.status') }}</th>
        <th>{{ t('dashboard.sites.col.latency') }}</th><th>{{ t('dashboard.sites.col.cert') }}</th><th>{{ t('dashboard.sites.col.maint') }}</th>
      </tr></thead>
      <tbody><tr v-for="site in rows" :key="site.id">
        <td class="domain"><router-link to="/apps?tab=sites">{{ site.domain }}</router-link></td>
        <td :title="site.disabled ? t('dashboard.sites.disabledTitle') : checkTip(t, site.check)">
          <StatusBadge :tone="!monitored(site) || !site.check?.status ? 'muted' : site.check.status === 'online' ? 'ok' : site.check.status === 'offline' ? 'critical' : 'warn'">{{ status(site) }}</StatusBadge>
        </td>
        <td :data-title="t('dashboard.sites.col.latency')">{{ monitored(site) && site.check?.latencyMs != null ? site.check.latencyMs + ' ms' : '—' }}</td>
        <td :data-title="t('dashboard.sites.col.cert')">
          <template v-if="certificateDays(site) !== null">
            <StatusBadge v-if="certificateDays(site)! <= 30" :tone="certificateDays(site)! <= 7 ? 'critical' : 'warn'">{{ t('dashboard.sites.certDaysLeft', { days: certificateDays(site) }) }}</StatusBadge>
            <template v-else>{{ t('dashboard.sites.certDaysLeft', { days: certificateDays(site) }) }}</template>
          </template>
          <template v-else>—</template>
        </td>
        <td :data-title="t('dashboard.sites.col.maint')">{{ site.maintenance ? t('dashboard.sites.maintenance') : site.enabled === false ? t('dashboard.sites.stopped') : t('dashboard.sites.running') }}</td>
      </tr></tbody>
    </table>
  </div>
</template>

<style scoped>
.sites-scroll { max-height: 370px; overflow: auto; container-type: inline-size; }
table { width: 100%; font-size: 13px; font-variant-numeric: tabular-nums; border-collapse: collapse; text-align: start; }
th, td { padding: 10px 8px; white-space: nowrap; border-bottom: 1px solid var(--border-card); }
th { color: var(--color-slate); background: var(--surface-canvas); font-size: 12px; font-weight: 500; position: sticky; top: 0; }
.domain { white-space: normal; overflow-wrap: anywhere; font-weight: 500; }
tbody tr:hover { background: var(--bg-selected); }
@container (max-width: 600px) {
  table, tbody { display: block; }
  thead { display: none; }
  tr { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; border-top: 1px solid var(--border-card); padding: 10px 0; }
  td { padding: 0; border: none; white-space: normal; }
  .domain { flex: 1; min-width: 50%; }
  [data-title] { display: inline-flex; flex-direction: column; font-size: 12px; }
  [data-title]::before { content: attr(data-title); color: var(--color-slate); }
}
</style>
