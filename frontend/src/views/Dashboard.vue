<script setup lang="ts">
import { computed, defineAsyncComponent, inject, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { ArrowRightOutlined, CloudServerOutlined, GlobalOutlined, ReloadOutlined, SafetyCertificateOutlined, SafetyOutlined } from '@ant-design/icons-vue'
import { hostApi, panelApi, siteApi } from '../api/resources'
import { useResource } from '../composables/useResource'
import { expiring, failedSite, offline, priority } from '../features/dashboard/health'
import SiteStatus from '../features/dashboard/SiteStatus.vue'
import { usePanelMetrics } from '../features/dashboard/usePanelMetrics'
import DataState from '../shared/ui/DataState.vue'
import MetricCard from '../shared/ui/MetricCard.vue'
import PanelSection from '../shared/ui/PanelSection.vue'
import StatusBadge from '../shared/ui/StatusBadge.vue'
import { isNumber } from '../shared/ui/metrics'
import { fmtDateTime, fmtDuration, fmtNumber, fmtVer } from '../utils/format'

const { t } = useI18n()
const version = inject('panelVersion', ref(''))
const sites = useResource(() => siteApi.list(true), 15000)
const hosts = useResource(() => hostApi.list(true), 15000)
const nginx = useResource(panelApi.nginx, 15000)
const security = useResource(panelApi.security, 15000)
const { snapshot, phase, metrics, disksSummary, retry } = usePanelMetrics()
const sortedSites = computed(() => [...(sites.data ?? [])].sort((a, b) => priority(a) - priority(b)))
const summary = computed(() => [
  { key: 'sites', icon: GlobalOutlined, to: '/apps?tab=sites', count: sites.data?.filter(failedSite).length, source: sites },
  { key: 'hosts', icon: CloudServerOutlined, to: '/hosts', count: hosts.data?.filter(offline).length, source: hosts },
  { key: 'certs', icon: SafetyCertificateOutlined, to: '/certs', count: sites.data?.filter(expiring).length, source: sites },
  { key: 'security', icon: SafetyOutlined, to: '/waf', count: security.data?.active, source: security },
])
const sources = [sites, nginx, hosts, security]
const refresh = () => { sources.forEach(s => void s.refresh()); retry() }
const loadAverage = computed(() => [snapshot.value?.load1, snapshot.value?.load5, snapshot.value?.load15]
  .map(v => isNumber(v) ? fmtNumber(v, { minimumFractionDigits: 2, maximumFractionDigits: 2 }) : '—').join(' / '))

// 地图靠近视口才加载依赖与底图，首屏优先交付异常列表。挂载后仍由地图自行管理实时流。
const RequestMap = defineAsyncComponent(() => import('../components/RequestMap.vue'))
const mapSlot = ref<HTMLElement>()
const showMap = ref(false)
let observer: IntersectionObserver | undefined
onMounted(() => {
  if (!mapSlot.value || !('IntersectionObserver' in window)) { showMap.value = true; return }
  observer = new IntersectionObserver(([entry]) => {
    if (entry?.isIntersecting) { showMap.value = true; observer?.disconnect() }
  })
  observer.observe(mapSlot.value)
})
onUnmounted(() => observer?.disconnect())
</script>

<template>
  <div class="dash">
    <PanelSection :title="t('overview.attention')" class="attention">
      <template #extra>
        <div class="overview-tools">
          <StatusBadge v-if="nginx.phase === 'ready' && typeof nginx.data?.running === 'boolean'" :tone="nginx.data.running ? 'ok' : 'critical'">
            Nginx {{ nginx.data.running ? t('dashboard.sites.running') : t('dashboard.sites.notRunning') }}
          </StatusBadge>
          <StatusBadge v-else tone="muted">Nginx · {{ nginx.phase === 'loading' ? t('dashboard.sites.checking') : t('common.unknown') }}</StatusBadge>
          <a-button size="small" type="text" :loading="sources.some(s => s.pending)" :aria-label="t('common.refresh')" :title="t('common.refresh')" @click="refresh"><ReloadOutlined /></a-button>
        </div>
      </template>
      <div class="summary">
        <router-link v-for="item in summary" :key="item.key" :to="item.to" :data-tone="item.count ? (item.key === 'certs' ? 'warn' : 'critical') : 'muted'">
          <component :is="item.icon" /><span>{{ t(`overview.${item.key}`) }}</span>
          <strong v-if="item.source.phase === 'error' || item.source.phase === 'stale'" class="unknown">{{ t(`uiState.${item.source.phase}`) }}</strong>
          <strong v-else>{{ isNumber(item.count) ? fmtNumber(item.count) : '—' }}</strong><ArrowRightOutlined />
        </router-link>
      </div>
    </PanelSection>

    <DataState v-if="phase !== 'loading'" :phase="phase" retry :label="phase === 'error' ? t('uiState.metricsError') : undefined" @retry="retry" />
    <div class="metric-row"><MetricCard v-for="metric in metrics" :key="metric.label" :metric="metric" :loading="phase === 'loading'" /></div>
    <div class="overview-grid">
      <PanelSection :title="t('dashboard.sites.title')">
        <template #extra><router-link to="/apps?tab=sites">{{ t('apps.tabs.sites') }} <ArrowRightOutlined /></router-link></template>
        <DataState :phase="sites.phase" retry @retry="sites.refresh" />
        <SiteStatus v-if="sortedSites.length" :rows="sortedSites" />
      </PanelSection>
      <PanelSection :title="t('dashboard.system.title')">
        <template #extra><span v-if="snapshot?.time" class="sample-time">{{ fmtDateTime(snapshot.time) }}</span></template>
        <dl>
          <dt>{{ t('dashboard.system.hostname') }}</dt><dd>{{ snapshot?.hostname || '—' }}</dd>
          <dt>{{ t('dashboard.system.os') }}</dt><dd>{{ snapshot?.os || '—' }}</dd>
          <dt>{{ t('dashboard.system.load') }}</dt><dd>{{ loadAverage }}</dd>
          <dt>{{ t('dashboard.system.disk') }}</dt><dd>{{ disksSummary || '—' }}</dd>
          <dt>{{ t('dashboard.system.uptime') }}</dt><dd>{{ isNumber(snapshot?.uptime) ? fmtDuration(snapshot.uptime) : '—' }}</dd>
          <dt>{{ t('dashboard.system.panelVersion') }}</dt><dd>{{ fmtVer(version) || '—' }}</dd>
        </dl>
        <nav :aria-label="t('dashboard.quick.title')">
          <router-link to="/apps">{{ t('dashboard.quick.importSite') }}</router-link>
          <router-link to="/certs">{{ t('dashboard.quick.certs') }}</router-link>
          <router-link to="/map">{{ t('dashboard.quick.map') }}</router-link>
        </nav>
      </PanelSection>
    </div>
    <PanelSection :title="t('dashboard.requestMap.title')">
      <template #extra><router-link to="/map">{{ t('dashboard.requestMap.more') }}</router-link></template>
      <div ref="mapSlot" class="map-slot"><RequestMap v-if="showMap" compact :height="320" /></div>
    </PanelSection>
  </div>
</template>

<style scoped>
.dash { display: flex; flex-direction: column; gap: var(--page-gap); min-width: 0; }
.overview-tools, .summary a { display: flex; align-items: center; gap: var(--row-gap); }
.summary { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: var(--row-gap); }
.summary a { padding: 10px 12px; font-size: 13px; color: var(--color-ink); border-radius: var(--radius-buttons); background: var(--surface-canvas); transition: background var(--motion-fast); }
.summary a:hover { background: var(--bg-selected); }
.summary .anticon { color: var(--tone); font-size: 16px; }
.summary .anticon:last-child { font-size: 11px; color: var(--color-slate); }
.summary strong { margin-inline-start: auto; font-size: 20px; color: var(--tone); font-variant-numeric: tabular-nums; }
.summary .unknown { font-size: 12px; }
.overview-grid { display: grid; grid-template-columns: minmax(0, 1.9fr) minmax(300px, 1fr); gap: var(--page-gap); }
dl { display: grid; grid-template-columns: auto 1fr; gap: 8px 15px; font-size: 13px; }
dt, .sample-time { color: var(--color-slate); font-weight: 400; }
.sample-time { font-size: 12px; }
dd { margin: 0; overflow-wrap: anywhere; }
nav { border-top: 1px solid var(--border-card); display: grid; gap: 6px; padding-top: 12px; font-size: 13px; }
.map-slot { min-height: 360px; }
@media (max-width: 1160px) { .overview-grid { grid-template-columns: minmax(0, 1fr); } .summary { grid-template-columns: 1fr 1fr; } }
@media (max-width: 767px) {
  .summary a { flex-wrap: wrap; font-size: 12px; gap: 4px; padding: 7px; }
  .summary .anticon:last-child { display: none; }
  .summary strong { font-size: 17px; }
}
</style>
