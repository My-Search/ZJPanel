<template>
  <a-card :title="t('apps.sitesPage.title')" size="small">
    <template #extra>
      <a-space>
        <a-button @click="goCheckSettings">{{ t('apps.check.globalSettings') }}</a-button>
        <a-button type="primary" @click="openCreate">{{ t('apps.sitesPage.create') }}</a-button>
      </a-space>
    </template>
    <a-table :data-source="sortedSites" :columns="cols" size="small" row-key="id" :pagination="false" :scroll="{ x: 1200 }">
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'status'">
          <a-tag v-if="record.disabled" color="default" :title="t('apps.sitesPage.disabledTip')">{{ t('apps.status.appDisabled') }}</a-tag>
          <a-tag v-else-if="record.maintenance" color="orange">{{ t('apps.status.maintenance') }}</a-tag>
          <a-tag v-else-if="record.enabled === false" color="default">{{ t('common.disabled') }}</a-tag>
          <a-tag v-else color="blue">{{ t('apps.status.running') }}</a-tag>
        </template>
        <template v-else-if="column.key === 'check'">
          <span v-if="record.maintenance" class="dim">{{ t('apps.status.maintenance') }}</span>
          <span v-else-if="record.enabled === false" class="dim">-</span>
          <span v-else-if="record.checkEnabled === false" class="dim check-cell" @click="openCheck(record)">{{ t('apps.check.disabled') }}</span>
          <a-tooltip v-else-if="record.check" :title="checkTip(record.check)">
            <span class="check-cell" @click="openCheck(record)">
              <a-tag v-if="record.disabled && record.check.status !== 'online'" color="default">{{ t('apps.status.noAlert') }}</a-tag>
              <a-tag v-else :color="statusColor(record.check.status)">{{ statusLabel(record.check.status) }}</a-tag>
              <span v-if="record.check.latencyMs != null" class="dim">{{ record.check.latencyMs }}ms</span>
              <span v-if="record.check.certDaysLeft >= 0" class="dim cert" :class="certClass(record.check.certDaysLeft)">
                SSL {{ record.check.certDaysLeft }}d
              </span>
            </span>
          </a-tooltip>
          <a-tooltip v-else-if="record.checkEnabled !== false" :title="t('apps.check.pendingTip')">
            <span class="dim check-cell" @click="openCheck(record)">{{ t('apps.check.pending') }}</span>
          </a-tooltip>
          <span v-else class="dim">-</span>
        </template>
        <template v-else-if="column.key === 'ssl'">
          <a-tag v-if="record.ssl" color="green">HTTPS</a-tag><a-tag v-else>HTTP</a-tag>
        </template>
        <template v-else-if="column.key === 'compose'">
          <span v-if="record.composeProjectId">Compose #{{ record.composeProjectId }}</span><span v-else class="dim">-</span>
        </template>
        <template v-else-if="column.key === 'action'">
          <SiteActions :site="record" :delete-title="t('apps.sitesPage.deleteTitle')" @changed="load" />
        </template>
      </template>
    </a-table>

    <!-- 新建站点（编辑/配置等行内操作见 SiteActions 组件） -->
    <a-modal v-model:open="editOpen" :title="t('apps.sitesPage.create')" @ok="saveSite" :width="560">
      <a-form layout="vertical">
        <a-form-item :label="t('apps.fields.domain')">
          <a-input v-model:value="form.domain" placeholder="panel.example.com" />
        </a-form-item>
        <a-form-item :label="t('common.type')">
          <a-radio-group v-model:value="form.type">
            <a-radio value="proxy">{{ t('apps.sitesPage.proxy') }}</a-radio>
            <a-radio value="static">{{ t('apps.sitesPage.static') }}</a-radio>
          </a-radio-group>
        </a-form-item>
        <a-form-item v-if="form.type === 'proxy'" :label="t('apps.fields.upstream')">
          <a-input v-model:value="form.upstream" placeholder="127.0.0.1:8080" />
        </a-form-item>
        <a-form-item v-if="form.type === 'static'" :label="t('apps.fields.staticRoot')">
          <a-input v-model:value="form.root" :placeholder="t('apps.sitesPage.rootPlaceholder')" />
        </a-form-item>
        <a-form-item label="HTTPS">
          <a-switch v-model:checked="form.ssl" />
          <span class="dim" style="margin-left: 8px">{{ t('apps.sitesPage.certHint') }}</span>
        </a-form-item>
        <SiteSSLSource :form="form" />
        <a-form-item :label="t('apps.fields.remark')"><a-input v-model:value="form.remark" /></a-form-item>
      </a-form>
    </a-modal>

    <SiteCheckModal v-model:open="checkOpen" :site="checkSite" @saved="load" />
  </a-card>
</template>

<script setup lang="ts">
import { onActivated, onMounted, onUnmounted, computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { message } from 'ant-design-vue'
import { get, post, wsTopic } from '../api'
import { sortSites } from '../utils/siteOrder'
import { buildSiteSavePayload } from '../utils/siteSSL'
import SiteActions from '../components/SiteActions.vue'
import SiteSSLSource from '../components/SiteSSLSource.vue'
import SiteCheckModal from '../components/SiteCheckModal.vue'
import { certClass as certTone, checkStatusColor, checkStatusLabel, checkTip as checkTooltip } from '../utils/siteCheck'

const { t } = useI18n()
const router = useRouter()
const sites = ref<any[]>([])
const editOpen = ref(false)
const form = ref<any>({})
const checkOpen = ref(false)
const checkSite = ref<any>(null)
let stopCheckWs: (() => void) | undefined

const cols = computed(() => [
  { title: t('apps.fields.domain'), dataIndex: 'domain', key: 'domain' },
  { title: t('common.type'), dataIndex: 'type', key: 'type', width: 80 },
  { title: t('apps.fields.target'), dataIndex: 'upstream', key: 'upstream', width: 160 },
  { title: 'SSL', key: 'ssl', width: 90 },
  { title: t('common.status'), key: 'status', width: 90 },
  { title: t('apps.fields.check'), key: 'check', width: 190 },
  { title: t('apps.sitesPage.source'), key: 'compose', width: 110 },
  { title: t('common.actions'), key: 'action', width: 280 },
])

const load = async () => { sites.value = await get('/api/sites') }
// 与仪表盘「站点状态」同款排序（共享 utils/siteOrder）
const sortedSites = computed(() => sortSites(sites.value))

const statusLabel = (s?: string) => checkStatusLabel(t, s)
const statusColor = (s?: string) => checkStatusColor(s)
const certClass = (days?: number | null) => certTone(days)
const checkTip = (c: any) => checkTooltip(t, c)

const openCheck = (record: any) => {
  checkSite.value = record
  checkOpen.value = true
}
const goCheckSettings = () => router.push('/settings?tab=sitecheck')

const openCreate = () => {
  form.value = { domain: '', type: 'proxy', upstream: '', root: '', ssl: false, sslCertPath: '', sslKeyPath: '', sslCertInfoId: null, remark: '' }
  editOpen.value = true
}
const saveSite = async () => {
  const built = buildSiteSavePayload(form.value)
  if (built.error) { message.warning(built.error); return }
  try {
    await post('/api/sites', built.payload)
    message.success(t('apps.sitesPage.saved'))
    editOpen.value = false
    load()
  } catch { /* 失败提示已由 axios 拦截器输出 */
  }
}

const mergeCheck = (msg: any) => {
  if (msg?.type !== 'update' || !msg.sites) return
  const byDomain = msg.sites as Record<string, any>
  for (const site of sites.value) {
    if (byDomain[site.domain]) site.check = byDomain[site.domain]
  }
}

onMounted(() => {
  load()
  stopCheckWs = wsTopic('sitecheck', mergeCheck)
})
onActivated(load)
onUnmounted(() => stopCheckWs?.())
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; }
.check-cell { display: inline-flex; align-items: center; gap: 6px; cursor: pointer; }
.cert.warn { color: #faad14; }
.cert.crit { color: #ff4d4f; font-weight: 600; }
</style>