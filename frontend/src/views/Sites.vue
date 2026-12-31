<template>
  <PanelSection :title="t('apps.sitesPage.title')">
    <template #extra>
      <a-space wrap>
        <a-button @click="router.push('/settings?tab=sitecheck')">{{ t('apps.check.globalSettings') }}</a-button>
        <a-button type="primary" @click="openCreate">{{ t('apps.sitesPage.create') }}</a-button>
      </a-space>
    </template>
    <DataState v-if="sites.phase !== 'empty'" :phase="sites.phase" retry @retry="sites.refresh" />
    <SiteTable v-if="sites.data" :rows="sortedSites" :active="active" @changed="sites.reload" />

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
  </PanelSection>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { message } from 'ant-design-vue'
import { post, wsTopic } from '../api'
import { siteApi, type Site } from '../api/resources'
import { usePageVisible } from '../composables/usePolling'
import { useResource } from '../composables/useResource'
import { sortSites } from '../utils/siteOrder'
import { buildSiteSavePayload } from '../utils/siteSSL'
import SiteSSLSource from '../components/SiteSSLSource.vue'
import SiteTable from '../features/apps/SiteTable.vue'
import DataState from '../shared/ui/DataState.vue'
import PanelSection from '../shared/ui/PanelSection.vue'

const props = defineProps<{ active: boolean }>()
const { t } = useI18n()
const router = useRouter()
const sites = useResource(() => siteApi.list(true))
// sitecheck 推送的是完整探测快照，可能早于列表返回。按采样时间合并，避免互相覆盖。
type Checks = Record<string, Site['check']>
const live = shallowRef<Checks>({})
const sortedSites = computed(() => sortSites((sites.data ?? []).map(site => {
  const check = live.value[site.domain]
  if (!check || (site.check?.checkedAt && check.checkedAt && Date.parse(site.check.checkedAt) > Date.parse(check.checkedAt))) return site
  return { ...site, check }
})))
const editOpen = ref(false)
const newSite = () => ({ domain: '', type: 'proxy', upstream: '', root: '', ssl: false, sslCertPath: '', sslKeyPath: '', sslCertInfoId: null, remark: '' })
const form = ref(newSite())

const openCreate = () => {
  form.value = newSite()
  editOpen.value = true
}
const saveSite = async () => {
  const built = buildSiteSavePayload(form.value)
  if (built.error) { message.warning(built.error); return }
  try {
    await post('/api/sites', built.payload)
    message.success(t('apps.sitesPage.saved'))
    editOpen.value = false
    void sites.reload()
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

// Tabs 隐藏不会卸载组件。只在「全部网站」可见时订阅，恢复时用列表补齐漏掉的变化。
const visible = usePageVisible()
type CheckUpdate = { type: string; sites?: Checks }
watch(() => visible.value && props.active, (active, _, cleanup) => {
  if (!active) return
  live.value = {}
  void sites.refresh()
  cleanup(wsTopic<CheckUpdate>('sitecheck', ({ type, sites: checks }) => {
    if (type === 'update' && checks) live.value = checks
  }))
}, { immediate: true })
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; }
</style>
