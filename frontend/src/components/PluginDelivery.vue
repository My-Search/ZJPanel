<template>
  <div class="delivery-actions">
    <a-upload class="zip-upload" :show-upload-list="false" :before-upload="selectZip" accept=".zip" :disabled="busy">
      <a-button type="primary" class="zip-btn" :loading="zipBusy">
        <template #icon><UploadOutlined /></template>
        {{ t('plugins.installZip') }}
      </a-button>
    </a-upload>
    <a-button class="github-btn" :disabled="busy" @click="githubOpen = true">
      <template #icon><GithubOutlined /></template>
      {{ t('plugins.installGithub') }}
    </a-button>
    <a-button class="catalog-btn" :disabled="busy" @click="openCatalog">
      <template #icon><ShopOutlined /></template>
      {{ t('plugins.catalog') }}
    </a-button>
  </div>
  <a-modal v-model:open="githubOpen" :title="t('plugins.githubTitle')" :confirm-loading="busy"
    :ok-text="t('plugins.inspect')" @ok="inspectGithub">
    <a-alert type="info" show-icon :message="t('plugins.githubAlert')" />
    <a-input v-model:value="githubURL" class="url" :placeholder="t('plugins.githubPlaceholder')" @press-enter="inspectGithub" />
    <p>{{ t('plugins.githubHint') }}</p>
  </a-modal>
  <a-drawer v-model:open="catalogOpen" :title="t('plugins.catalog')" width="min(540px, 100vw)">
    <a-spin :spinning="busy">
      <a-alert v-if="!configured" type="info" show-icon :message="t('plugins.catalogConfig')" />
      <a-list v-else :data-source="entries">
        <template #renderItem="{ item }">
          <a-list-item>
            <a-list-item-meta :title="`${item.name} · v${item.version}`" :description="item.description || item.id" />
            <a-button :disabled="busy || item.current" @click="inspect({id:item.id, sha256:item.sha256})">
              {{ t(item.current ? 'plugins.current' : 'plugins.inspect') }}
            </a-button>
          </a-list-item>
        </template>
      </a-list>
    </a-spin>
  </a-drawer>
  <a-modal :open="!!preview" :title="title" :confirm-loading="busy" :ok-text="title" :cancel-button-props="{disabled:busy}"
    :mask-closable="false" @ok="apply" @cancel="clear">
    <template v-if="preview">
      <h3>{{ preview.name }} · {{ preview.id }}</h3>
      <p><template v-if="upgrade">v{{ installed?.version }} → </template>v{{ preview.version }} · SDK {{ preview.apiVersion }}</p>
      <p>{{ preview.description }}</p>
      <a-alert :type="verified ? 'success' : 'warning'" show-icon :message="t(verified ? 'plugins.signed' : 'plugins.unsigned')" />
      <h4>{{ t('plugins.permissions') }}</h4>
      <p>{{ t('plugins.accessNote') }}</p>
      <div v-for="permission in preview.permissions" :key="permission" class="permission">
        <a-tag :color="highImpact.has(permission) ? 'red' : 'blue'">{{ permission }}</a-tag>
        {{ t(`plugins.permission.${permission.replaceAll('.', '_')}`) }}
      </div>
      <a-alert v-if="upgrade && addedPermissions.length" type="warning" show-icon style="margin-bottom: 12px"
        :message="t('plugins.newPermissionsAlert', { list: addedPermissions.join(', ') })" />
      <p v-for="(constraint,dep) in preview.dependencies" :key="dep">{{ t('plugins.dependency') }}: {{ dep }} {{ constraint }}</p>
      <p class="digest">SHA-256 · {{ preview.digest }}</p>
      <a-alert type="info" :message="t(upgrade ? 'plugins.upgradeHint' : source ? 'plugins.installHint' : 'plugins.approveHint')" />
    </template>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { GithubOutlined, ShopOutlined, UploadOutlined } from '@ant-design/icons-vue'
import { get, post, upload } from '../api'

type PackageInfo = { id: string; name: string; version: string; apiVersion: number; digest: string; description: string; permissions?: string[]; dependencies?: Record<string,string>; signed?: boolean; source?: string }
type CatalogEntry = Pick<PackageInfo, 'id'|'name'|'description'|'version'> & {sha256: string; current: boolean}
type Source = File | {url: string} | {id: string; sha256: string}
const props = defineProps<{ plugins: PackageInfo[] }>()
const emit = defineEmits<{ changed: [] }>()
const { t } = useI18n()
const busy = ref(false)
const zipBusy = ref(false)
const githubOpen = ref(false)
const githubURL = ref('')
const catalogOpen = ref(false)
const configured = ref(false)
const entries = ref<CatalogEntry[]>([])
const preview = shallowRef<PackageInfo>()
const source = shallowRef<Source>()
const installed = computed(() => props.plugins.find(p => p.id === preview.value?.id))
const upgrade = computed(() => !!source.value && !!installed.value)
const verified = computed(() => preview.value?.signed || preview.value?.source === 'catalog' || !!source.value && 'sha256' in source.value)
const title = computed(() => t(!source.value ? 'plugins.approve' : upgrade.value ? 'plugins.upgrade' : 'plugins.install'))
const highImpact = new Set(['host.exec', 'http.public', 'cert.deploy', 'cert.dns', 'network.http', 'mcp.inherit'])
const addedPermissions = computed(() => {
  const allowed = new Set(installed.value?.permissions || [])
  return (preview.value?.permissions || []).filter(p => !allowed.has(p))
})
const cfg = {timeout: 120000}
function clear() { if (!busy.value) { preview.value = undefined; source.value = undefined } }
function approve(p: PackageInfo) { source.value = undefined; preview.value = p }
function updateFrom(u: { id: string; source: string; sha256?: string; url?: string }) {
  return inspect(u.source === 'catalog' ? { id: u.id, sha256: u.sha256 || '' } : { url: u.url || '' })
}
defineExpose({approve, updateFrom})
async function openCatalog() {
  busy.value = true
  try {
    const data = await get<{configured: boolean; entries?: CatalogEntry[]}>('/api/plugins/catalog')
    configured.value = data.configured
    entries.value = data.entries || []
    catalogOpen.value = true
  } finally { busy.value = false }
}
function submit(path: string, from: Source) {
  return from instanceof File ? upload(path, from, 'file', cfg) : post<PackageInfo>(path, from, cfg)
}
function selectZip(file: File) { void inspect(file); return false }
function inspectGithub() {
  if (!githubURL.value.trim()) return message.warning(t('plugins.githubRequired'))
  return inspect({url:githubURL.value.trim()})
}
async function inspect(from: Source) {
  if (busy.value) return
  busy.value = true
  zipBusy.value = from instanceof File
  try {
    preview.value = await submit('/api/plugins/inspect', from)
    source.value = from
    githubOpen.value = false
    catalogOpen.value = false
  } catch { /* API 拦截器统一提示 */ } finally { busy.value = false; zipBusy.value = false }
}
async function apply() {
  if (busy.value || !preview.value) return
  const {id, digest} = preview.value
  const from = source.value
  busy.value = true
  try {
    if (!from) {
      await post(`/api/plugins/${id}/approval`, {digest})
      message.success(t('plugins.approved'))
    } else if (upgrade.value) {
      await submit(`/api/plugins/${id}/upgrade?digest=${digest}`, from)
      message.success(t('plugins.upgraded'))
    } else {
      const action = from instanceof File ? 'install' : 'url' in from ? 'install-github' : 'install-catalog'
      await submit(`/api/plugins/${action}?digest=${digest}`, from)
      message.success(t('plugins.installedToast', {id}))
    }
    githubURL.value = ''
    preview.value = undefined
    source.value = undefined
  } catch { /* 错误由 API 拦截器提示，保留审核内容并刷新回滚后的状态 */ }
  finally { busy.value = false; emit('changed') }
}
</script>

<style scoped>
.delivery-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.delivery-actions :deep(.ant-btn) {
  height: 36px;
  border-radius: var(--radius-buttons);
  white-space: nowrap;
}
.zip-upload { display: inline-flex; }
.zip-btn { min-width: 156px; }
@media (max-width: 575px) {
  .delivery-actions { display: grid; grid-template-columns: minmax(0, 1fr); }
  .zip-upload { width: 100%; }
  .zip-upload :deep(.ant-upload) { display: block; width: 100%; }
  .zip-btn { min-width: 0; }
  .delivery-actions :deep(.ant-btn) { width: 100%; height: 40px; }
}
.url { margin: 12px 0; }
.digest { font: 12px/1.6 monospace; overflow-wrap: anywhere; }
h4 { margin: 16px 0 6px; }
.permission { margin-bottom: 8px; }
</style>
