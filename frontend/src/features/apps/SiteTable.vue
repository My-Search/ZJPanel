<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { CaretRightOutlined, ExportOutlined } from '@ant-design/icons-vue'
import { getQuiet } from '../../api'
import { fmtBytes } from '../../utils/format'
import type { Site } from '../../api/resources'
import { usePolling } from '../../composables/usePolling'
import SiteActions from '../../components/SiteActions.vue'
import SiteCheckModal from '../../components/SiteCheckModal.vue'
import ResourceTable from '../../shared/ui/ResourceTable.vue'
import StatusBadge from '../../shared/ui/StatusBadge.vue'
import { checkStatusLabel, checkTip } from '../../utils/siteCheck'

const props = defineProps<{ rows: Site[]; projectId?: number; empty?: string; active: boolean }>()
const emit = defineEmits<{ changed: [] }>()
const { t } = useI18n()
const inProject = computed(() => props.projectId !== undefined)
const columns = computed(() => [
  { key: 'domain', title: t('apps.fields.domain') },
  { key: 'status', title: t('common.status') },
  { key: 'check', title: t('apps.fields.check') },
  ...(inProject.value ? [] : [{ key: 'source', title: t('apps.sitesPage.source') }]),
])
const checkOpen = ref(false)
const checkSite = ref<Site | null>(null)
function openCheck(site: Site) { checkSite.value = site; checkOpen.value = true }

// 请求树只在展开时订阅。切换项目或文件时丢掉已不在列表的展开项，防止无用轮询。
interface SiteRequests { site: string; count: number; pathCount: number; bytes: number; paths: { path: string; count: number }[] | null }
const expanded = ref(new Set<number>())
const requests = ref<Map<string, SiteRequests>>()
const failed = ref(false)
watch(() => props.rows, rows => {
  const ids = new Set(rows.map(row => row.id))
  for (const id of expanded.value) if (!ids.has(id)) expanded.value.delete(id)
})
function toggle(id: number) {
  if (expanded.value.has(id)) expanded.value.delete(id)
  else expanded.value.add(id)
}
usePolling(async () => {
  try {
    const result = await getQuiet<{ sites: SiteRequests[] | null }>('/api/logmap/summary', { minutes: 1440, recent: 0, paths: 1 })
    requests.value = new Map(result.sites?.map(item => [item.site, item]))
    failed.value = false
  } catch { failed.value = true }
}, 30000, { enabled: () => props.active && expanded.value.size > 0 })
</script>

<template>
  <ResourceTable :rows="rows" :columns="columns" :title="t('apps.sitesPage.title')" :empty="empty">
    <template #domain="{ row }">
      <div class="domain">
        <template v-if="inProject">
          <button type="button" class="text-action" :aria-expanded="expanded.has(row.id)" :title="t(expanded.has(row.id) ? 'apps.sites.collapseReq' : 'apps.sites.expandReq')" @click="toggle(row.id)">
            <CaretRightOutlined :rotate="expanded.has(row.id) ? 90 : 0" /> {{ row.domain }}
          </button>
          <a :href="`${row.ssl ? 'https' : 'http'}://${row.domain}`" target="_blank" rel="noopener noreferrer" :aria-label="t('apps.sites.openInNewTab')" :title="t('apps.sites.openInNewTab')"><ExportOutlined /></a>
        </template>
        <span v-else>{{ row.domain }}</span>
      </div>
      <div class="detail">{{ row.type }} · {{ row.type === 'static' ? row.root : row.upstream }}</div>
    </template>
    <template #status="{ row }">
      <StatusBadge v-if="row.disabled" tone="muted" :title="t('apps.sitesPage.disabledTip')">{{ t('apps.status.appDisabled') }}</StatusBadge>
      <StatusBadge v-else-if="row.maintenance" tone="warn">{{ t('apps.status.maintenance') }}</StatusBadge>
      <StatusBadge v-else-if="row.enabled === false" tone="muted">{{ t('common.disabled') }}</StatusBadge>
      <StatusBadge v-else tone="info">{{ t('apps.status.running') }}</StatusBadge>
      <div class="detail">{{ row.ssl ? 'HTTPS' : 'HTTP' }}</div>
    </template>
    <template #check="{ row }">
      <span v-if="row.maintenance || row.enabled === false">—</span>
      <button v-else type="button" class="text-action" :title="row.check ? checkTip(t, row.check) : t('apps.check.pendingTip')" @click="openCheck(row)">
        <template v-if="row.checkEnabled === false">{{ t('apps.check.disabled') }}</template>
        <template v-else-if="row.check">
          <StatusBadge v-if="row.disabled && row.check.status !== 'online'" tone="muted">{{ t('apps.status.noAlert') }}</StatusBadge>
          <StatusBadge v-else :tone="row.check.status === 'online' ? 'ok' : row.check.status === 'offline' ? 'critical' : 'warn'">{{ checkStatusLabel(t, row.check.status) }}</StatusBadge>
          <span class="detail">
            <span v-if="row.check.latencyMs != null">{{ row.check.latencyMs }}ms </span>
            <span v-if="row.ssl && row.check.certDaysLeft != null && row.check.certDaysLeft >= 0" :data-tone="row.check.certDaysLeft <= 7 ? 'critical' : row.check.certDaysLeft <= 30 ? 'warn' : 'muted'" class="expiry">SSL {{ row.check.certDaysLeft }}d</span>
          </span>
        </template>
        <template v-else>{{ t('apps.check.pending') }}</template>
      </button>
    </template>
    <template #source="{ row }">{{ row.composeProjectId ? `Compose #${row.composeProjectId}` : '—' }}</template>
    <template #actions="{ row }">
      <SiteActions :site="row" :compose-project-id="projectId" :delete-title="inProject ? undefined : t('apps.sitesPage.deleteTitle')" @changed="emit('changed')" />
    </template>
    <template #expanded="{ row, span }">
      <tr v-if="expanded.has(row.id)"><td :colspan="span" class="requests">
        <span v-if="failed">{{ t(requests ? 'uiState.stale' : 'errors.loadFailed') }}</span>
        <a-spin v-if="!requests && !failed" size="small" />
        <template v-else-if="requests?.get(row.domain)?.paths?.length">
          <template v-for="item in [requests.get(row.domain)!]" :key="item.site">
            {{ t('apps.sites.recent', { count: item.count, paths: item.pathCount, bytes: fmtBytes(item.bytes) }) }}
            <a-tree :tree-data="item.paths?.map(p => ({ key: p.path, title: t('apps.sites.reqNode', { path: p.path, count: p.count }), selectable: false, isLeaf: true }))" block-node :height="260" />
          </template>
        </template>
        <span v-else-if="!failed">{{ t('apps.sites.noRequests') }}</span>
      </td></tr>
    </template>
  </ResourceTable>
  <SiteCheckModal v-model:open="checkOpen" :site="checkSite" @saved="emit('changed')" />
</template>

<style scoped>
.domain { display: flex; gap: 6px; align-items: center; overflow-wrap: anywhere; }
.text-action { padding: 0; background: transparent; border: none; color: inherit; cursor: pointer; text-align: start; font-weight: inherit; overflow-wrap: anywhere; }
.text-action:hover { color: var(--status-info); }
.detail { display: block; color: var(--color-slate); font-weight: 400; font-size: 12px; margin-top: 4px; }
.requests { color: var(--color-slate); font-size: 12px; padding: 10px 8px; border-bottom: 1px solid var(--border-card); overflow-wrap: anywhere; }
.requests :deep(.ant-tree) { margin-top: 6px; background: transparent; overflow-wrap: anywhere; }
.expiry { color: var(--tone); }
</style>
