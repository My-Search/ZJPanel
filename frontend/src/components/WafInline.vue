<template>
  <template v-if="section === 'overview'">
    <a-alert v-if="healthUnknown || health" show-icon :type="healthLevel" :message="healthMessage">
      <template #action>
        <a-button size="small" @click="emit('navigate', 'sites')">{{ t('edge.sections.sites') }}</a-button>
      </template>
    </a-alert>
  </template>
  <a-spin v-else :spinning="busy">
    <a-result v-if="!view || !draft || !health" status="info" :title="t('edge.unavailable')">
      <template #extra><a-button @click="load">{{ t('common.refresh') }}</a-button></template>
    </a-result>
    <section v-else class="edge">
      <div class="tools">
        <strong>Coraza · OWASP CRS {{ view.bundled }}</strong>
        <a-tag>{{ t('edge.revision', { id: view.revision, active: health.running || '—' }) }}</a-tag>
        <a-tag v-if="dirty">{{ t('edge.draft') }}</a-tag>
        <a-button @click="reload">{{ t('common.refresh') }}</a-button>
        <template v-if="editing">
          <a-button @click="download(draft, 'waf-policy')">{{ t('edge.export') }}</a-button>
          <a-button @click="upload?.click()">{{ t('edge.import') }}</a-button>
          <input ref="upload" type="file" hidden accept="application/json,.json" @change="importConfig" />
          <a-button @click="preview">{{ t('edge.preview') }}</a-button>
          <a-button type="primary" :disabled="stale || !health.configured || (!health.worker.online && active)" @click="publish">{{ t('edge.publish') }}</a-button>
        </template>
      </div>
      <a-alert v-if="stale" show-icon type="warning" :message="t('edge.stale')" />
      <a-alert v-if="healthLevel === 'warning' || healthLevel === 'error'" :type="healthLevel" show-icon :message="healthMessage" />
      <a-alert v-if="editing && previewText" show-icon type="info" :message="previewText" :description="t('edge.previewHint')" />
      <div v-if="section === 'sites'">
        <a-card size="small">
          <div class="tools">
            <label>{{ t('edge.default') }}</label>
            <a-select v-model:value="draft.default" :options="profileNames" />
            <span class="dim">{{ t('edge.inheritance') }}</span>
          </div>
          <a-table :data-source="domains.map(domain => ({ domain }))" row-key="domain" size="small" :pagination="{ pageSize: 8 }" :scroll="{ x: 520 }">
            <a-table-column key="domain" :title="t('edge.site')" data-index="domain" />
            <a-table-column key="running" :title="t('edge.current')">
              <template #default="{ record }">{{ modeOf(view.config, record.domain) }}</template>
            </a-table-column>
            <a-table-column key="profile" :title="t('edge.assignment')">
              <template #default="{ record }">
                <a-select allow-clear :value="draft.sites[record.domain]" :placeholder="t('edge.inherit')" :options="profileNames" @change="(n: string) => assign(record.domain, n)" />
              </template>
            </a-table-column>
            <a-table-column key="mode" :title="t('edge.after')">
              <template #default="{ record }">{{ modeOf(draft, record.domain) }}</template>
            </a-table-column>
          </a-table>
          <div class="tools">
            <a-select v-model:value="batch" mode="multiple" :options="domainNames" :placeholder="t('edge.batch')" style="min-width:230px" />
            <a-select v-model:value="batchName" :options="profileNames" />
            <a-button :disabled="!batch.length" @click="batch.forEach(d => assign(d, batchName))">{{ t('edge.assign') }}</a-button>
          </div>
        </a-card>
        <a-card size="small" :title="t('edge.routes')">
          <template #extra><a-button size="small" @click="draft.routes.push({ site: domains[0] || '', method: '', prefix: '/', profile: draft.default })">{{ t('common.add') }}</a-button></template>
          <div v-for="(r,i) in draft.routes" :key="i" class="tools">
            <a-select v-model:value="r.site" show-search :options="domainNames" :placeholder="t('edge.site')" />
            <a-input v-model:value="r.method" :placeholder="t('edge.method')" />
            <a-input v-model:value="r.prefix" :placeholder="t('edge.prefix')" />
            <a-select v-model:value="r.profile" :options="profileNames" />
            <a-button type="text" danger @click="draft.routes.splice(i, 1)">{{ t('common.remove') }}</a-button>
          </div>
          <div class="dim">{{ t('edge.routeHint') }}</div>
        </a-card>
      </div>
      <div v-if="section === 'profiles'">
        <a-card size="small">
          <div class="tools">
            <a-select v-model:value="selected" :options="profileNames" />
            <a-input v-model:value="copyName" :placeholder="t('edge.copyName')" />
            <a-button @click="copyProfile">{{ t('edge.copy') }}</a-button>
            <a-button danger :disabled="used" @click="removeProfile">{{ t('common.delete') }}</a-button>
          </div>
          <a-form v-if="profile" layout="vertical" class="fields">
            <a-form-item :label="t('edge.mode')"><a-select v-model:value="profile.mode" :options="options(['off','observe','block'])" /></a-form-item>
            <a-form-item :label="t('edge.level')"><a-select v-model:value="profile.level" :options="[1,2,3,4].map(value => ({ value, label: t('edge.level'+value) }))" /></a-form-item>
            <a-form-item :label="t('edge.threshold')"><a-input-number v-model:value="profile.threshold" :min="1" :max="100" /></a-form-item>
            <a-form-item :label="t('edge.bundle')"><a-select v-model:value="profile.bundle" :options="bundles" /></a-form-item>
            <a-form-item :label="t('edge.body')"><a-input-number v-model:value="profile.bodyKB" :min="1" :max="16384" /></a-form-item>
            <a-form-item :label="t('edge.files')"><a-input-number v-model:value="profile.files" :min="-1" :max="256" /></a-form-item>
            <a-form-item :label="t('edge.fileSize')"><a-input-number v-model:value="profile.fileKB" :min="0" :max="16384" /></a-form-item>
            <a-form-item :label="t('edge.extensions')"><a-select v-model:value="profile.extensions" mode="tags" :token-separators="[',',' ']" /></a-form-item>
          </a-form>
          <a-alert show-icon type="info" :message="t('edge.bodyHint')" />
        </a-card>
      </div>
      <div v-if="section === 'cc'">
        <a-card size="small">
          <div class="tools"><label>{{ t('edge.profiles') }}</label><a-select v-model:value="selected" :options="profileNames" /></div>
          <a-form v-if="profile" layout="vertical" class="fields">
            <a-form-item :label="t('edge.rate')"><a-input-number v-model:value="profile.rate" :min="0" :max="100000" /></a-form-item>
            <a-form-item :label="t('edge.burst')"><a-input-number v-model:value="profile.burst" :min="0" :max="100000" /></a-form-item>
            <a-form-item :label="t('edge.onLimit')"><a-select v-model:value="profile.onLimit" :options="options(['log','limit','challenge','ban'])" /></a-form-item>
            <a-form-item :label="t('edge.banSeconds')"><a-input-number v-model:value="profile.banSeconds" :min="1" :max="86400" /></a-form-item>
            <a-form-item :label="t('edge.adaptive')"><a-switch v-model:checked="profile.adaptive" /></a-form-item>
          </a-form>
          <a-alert type="info" show-icon :message="t('edge.rateHint')" />
        </a-card>
      </div>
      <div v-if="section === 'access'">
        <WafAccess :draft="draft" :domains="domains" />
      </div>
      <div v-if="section === 'rules'">
        <a-card size="small" :title="t('edge.exact')">
          <template #extra><a-button size="small" @click="addException()">{{ t('common.add') }}</a-button></template>
          <div class="dim">{{ t('edge.exactHint') }}</div>
          <div v-for="(x,i) in draft.exceptions" :key="i" class="tools">
            <a-select v-model:value="x.site" :options="domainNames" show-search />
            <a-input v-model:value="x.method" placeholder="POST" />
            <a-input v-model:value="x.path" :placeholder="t('edge.path')" />
            <a-input-number v-model:value="x.rule" :min="910000" :max="948999" placeholder="CRS ID" />
            <a-input v-model:value="x.arg" :placeholder="t('edge.arg')" />
            <a-button danger type="text" @click="draft.exceptions.splice(i,1)">{{ t('common.remove') }}</a-button>
          </div>
        </a-card>
      </div>
      <div v-if="section === 'settings'">
        <a-card size="small">
          <a-descriptions :column="{ xs: 1, sm: 2, lg: 3 }" size="small" bordered>
            <a-descriptions-item :label="t('edge.queue')">{{ health.worker.queue }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.errors')">{{ health.worker.errors }}</a-descriptions-item>
            <a-descriptions-item :label="t('edge.duration')">{{ health.worker.lastMicros }} µs</a-descriptions-item>
          </a-descriptions>
          <div class="tools">{{ t('edge.days') }} <a-input-number v-model:value="draft.days" :min="1" :max="365" /></div>
          <p class="dim">{{ t('edge.updateHint') }}</p>
          <a-list size="small" :data-source="view.history">
            <template #renderItem="{item}"><a-list-item>
              <span>#{{ item.id }} · {{ fmtDateTime(item.createdAt) }}</span>
              <a-button size="small" @click="restore(item.id)">{{ t('edge.restore') }}</a-button>
            </a-list-item></template>
          </a-list>
        </a-card>
      </div>
      <a-card v-if="section === 'hits' || section === 'reviews'" size="small" :title="t(section === 'hits' ? 'edge.events' : 'edge.reviewOnly')">
        <WafEvents :domains="domains" :only-reviews="section === 'reviews'" @exception="addException" />
      </a-card>
    </section>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { isAxiosError } from 'axios'
import { message, Modal } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { get, getQuiet, post, put } from '../api'
import { usePolling } from '../composables/usePolling'
import type { EdgeHealth } from './edgeWaf'
import { fmtDateTime } from '../utils/format'
import { download, edgeURL, type EdgeView, type Policy, type Exception, type WafSection } from './edgeWaf'
import WafAccess from './WafAccess.vue'
import WafEvents from './WafEvents.vue'

const { t, te } = useI18n()
const props = defineProps<{ section: WafSection }>()
const emit = defineEmits<{ navigate: [section: WafSection] }>()
const editing = computed(() => !['hits', 'reviews', 'overview'].includes(props.section))
const busy = ref(false)
const view = ref<EdgeView>()
const health = ref<EdgeHealth>()
const healthUnknown = ref(false)
const conflict = ref(false)
const stale = computed(() => conflict.value || (!!view.value && !!health.value && view.value.revision !== health.value.revision))
const healthLevel = computed(() => {
  const h = health.value
  if (healthUnknown.value || !h) return 'warning'
  if (!h.configured || !h.worker.online) return h.active ? 'error' : 'warning'
  if (!h.ready) return 'error'
  return h.active ? 'success' : 'info'
})
const healthMessage = computed(() => {
  const h = health.value
  if (healthUnknown.value || !h) return t('edge.healthUnknown')
  if (!h.configured || !h.worker.online) return t('edge.offline')
  if (h.worker.writeFailed) return t('edge.writeFailed')
  if (!h.ready) return t('edge.drift')
  return h.active ? t('edge.ready', { id: h.revision }) : t('edge.inactive')
})
usePolling(async () => {
  const current = view.value
  if (busy.value) return
  try {
    const h = await getQuiet<EdgeHealth>(edgeURL + '/health')
    if (view.value !== current || busy.value) return
    healthUnknown.value = false
    health.value = h
  } catch { if (view.value === current && !busy.value) healthUnknown.value = true }
}, 15000)
const draft = ref<Policy>()
const selected = ref('standard')
const batch = ref<string[]>([])
const batchName = ref('off')
const previewText = ref('')
const upload = ref<HTMLInputElement>()
const copyName = ref('')
const options = (values: string[]) => values.map(value => ({ value, label: t(`edge.${value}`) }))
const profile = computed(() => draft.value?.profiles[selected.value])
const dirty = computed(() => JSON.stringify(view.value?.config) !== JSON.stringify(draft.value))
const active = computed(() => {
  const d = draft.value
  return d && [d.default, ...Object.values(d.sites), ...d.routes.map(r => r.profile)].some(n => d.profiles[n]?.mode !== 'off')
})
const domains = computed(() => [...new Set([...(view.value?.sites || []).map(s => s.domain.toLowerCase()), ...Object.keys(draft.value?.sites || {})])].sort())
const domainNames = computed(() => domains.value.map(value => ({ value, label: value })))
const profileNames = computed(() => Object.keys(draft.value?.profiles || {}).sort().map(value => ({ value, label: te('edge.templates.' + value) ? t('edge.templates.' + value) : value })))
const bundles = computed(() => [{ value: '', label: `CRS ${view.value?.bundled}` }, ...(view.value?.bundles || []).map(value => ({ value, label: value.slice(0,16) }))])
const used = computed(() => {
  const d = draft.value
  return !d || te('edge.templates.' + selected.value) || [d.default, ...Object.values(d.sites), ...d.routes.map(r => r.profile)].includes(selected.value)
})
function assign(domain: string, n?: string) {
  if (!draft.value) return
  if (n) draft.value.sites[domain] = n
  else delete draft.value.sites[domain]
}
function modeOf(d: Policy, site: string) {
  const mode = d.profiles[d.sites[site] || d.default]?.mode
  return mode ? t(`edge.${mode}`) : '—'
}
function copyProfile() {
  const d = draft.value, n = copyName.value.trim()
  if (!d || !profile.value || !/^[A-Za-z0-9_-]{1,48}$/.test(n) || n in d.profiles) return message.warning(t('edge.invalidName'))
  d.profiles[n] = JSON.parse(JSON.stringify(profile.value))
  selected.value = n
  copyName.value = ''
}
function removeProfile() {
  if (used.value || !draft.value) return
  delete draft.value.profiles[selected.value]
  selected.value = draft.value.default
}
function addException(x?: Exception) {
  if (x && draft.value?.exceptions.some(e => e.site === x.site && e.method === x.method && e.path === x.path && e.rule === x.rule && e.arg === x.arg)) {
    emit('navigate', 'rules')
    return
  }
  draft.value?.exceptions.push(x || { site: domains.value[0] || '', method: 'POST', path: '/', arg: '', rule: 941100 })
  emit('navigate', 'rules')
}
function adopt(c: Policy) {
  draft.value = JSON.parse(JSON.stringify(c))
  selected.value = c.profiles.standard ? 'standard' : c.default
  batchName.value = c.default
  batch.value = []
}
watch(draft, () => { previewText.value = '' }, { deep: true })
async function load() {
  busy.value = true
  try {
    const v = await get<EdgeView>(edgeURL + '/view')
    if (v?.config) {
      health.value = v
      conflict.value = false
      healthUnknown.value = false
      view.value = v
      adopt(v.config)
    }
  } catch { healthUnknown.value = true } finally { busy.value = false }
}
function replaceDraft(fn: () => Promise<void>) {
  if (!dirty.value) return fn()
  Modal.confirm({ title: t('edge.discard'), onOk: fn })
}
const reload = () => replaceDraft(load)
const restore = (id: number) => replaceDraft(async () => adopt(await get<Policy>(`${edgeURL}/versions/${id}`)))
async function importConfig(e: Event) {
  const input = e.target as HTMLInputElement, file = input.files?.[0]
  input.value = ''
  if (!file) return
  try {
    if (file.size > 1000000) throw new Error()
    const c = JSON.parse(await file.text())
    if (!c?.profiles || !c.sites || !c.groups || ![c.routes, c.rules, c.exceptions].every(Array.isArray)) throw new Error()
    await post(edgeURL + '/preview', c, { timeout: 60000 })
    await replaceDraft(async () => adopt(c))
  } catch { message.error(t('edge.invalidImport')) }
}
async function preview() {
  busy.value = true
  try {
    const p = await post<Record<string,number>>(edgeURL + '/preview', draft.value, { timeout: 60000 })
    previewText.value = t('edge.previewResult', p)
  } catch { previewText.value = '' } finally { busy.value = false }
}
function publish() {
  const payload = JSON.parse(JSON.stringify({ revision: view.value?.revision, config: draft.value }))
  Modal.confirm({ title: t('edge.publish'), content: t('edge.confirm'), async onOk() {
    busy.value = true
    try {
      await put(edgeURL + '/policy', payload, { timeout: 90000 })
      message.success(t('edge.published'))
      // 即使紧接着读取新版本失败，也不能让旧基准再次提交。
      conflict.value = true
      await load()
    } catch (err) {
      // 响应拦截器提示具体错误。冲突时关闭确认框，保留可导出的本地草稿。
      if (isAxiosError(err) && err.response?.status === 409) conflict.value = true
    } finally { busy.value = false }
  } })
}
watch(() => props.section, key => {
  if (key !== 'overview' && !view.value && !busy.value) void load()
}, { immediate: true })
</script>

<style scoped>
.edge { display: grid; min-width: 0; grid-template-columns: minmax(0,1fr); gap: 10px; }
.edge :deep(.ant-card + .ant-card) { margin-top: 12px; }
.edge :deep(.tools) { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 8px 0; }
.edge :deep(.tools > .ant-input), .edge :deep(.tools > .ant-select), .edge :deep(.ant-table .ant-select) { width: 165px; max-width: 100%; }
.edge :deep(.fields) { display: grid; grid-template-columns: repeat(auto-fit,minmax(min(210px,100%),1fr)); gap: 0 14px; }
.edge :deep(.fields .ant-input-number) { width: 100%; }
.edge :deep(.dim) { font-size: 12px; color: var(--color-slate); overflow-wrap: anywhere; }
</style>
