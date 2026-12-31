<template>
  <a-spin :spinning="busy">
    <a-result v-if="!view || !draft || !health" status="info" :title="t('edge.unavailable')">
      <template #extra><a-button @click="load">{{ t('common.refresh') }}</a-button></template>
    </a-result>
    <section v-else class="edge">
      <div class="edge-bar">
        <div class="edge-status">
          <a-tag :color="healthColor">{{ healthShort }}</a-tag>
          <a-tag v-if="dirty">{{ t('edge.draft') }}</a-tag>
          <HelpTip :text="healthMessage" />
        </div>
        <a-space wrap :size="8">
          <a-button size="small" @click="reload">{{ t('common.refresh') }}</a-button>
          <a-dropdown>
            <a-button size="small">{{ t('common.more') }} <DownOutlined /></a-button>
            <template #overlay>
              <a-menu @click="onMore">
                <a-menu-item key="export">{{ t('edge.export') }}</a-menu-item>
                <a-menu-item key="import">{{ t('edge.import') }}</a-menu-item>
              </a-menu>
            </template>
          </a-dropdown>
          <input ref="upload" type="file" hidden accept="application/json,.json" @change="importConfig" />
          <a-button size="small" @click="preview">{{ t('edge.preview') }}</a-button>
          <a-button size="small" type="primary" :disabled="stale || !health.configured || (!health.worker.online && active)" @click="publish">{{ t('edge.publish') }}</a-button>
        </a-space>
      </div>
      <a-alert v-if="stale" show-icon type="warning" :message="t('edge.stale')" />
      <a-alert v-if="healthLevel === 'warning' || healthLevel === 'error'" :type="healthLevel" show-icon :message="healthMessage" />
      <a-alert v-if="previewText" show-icon type="info" :message="previewText">
        <template #description><span class="dim">{{ t('edge.previewHint') }}</span></template>
      </a-alert>

      <nav class="sub-nav" :aria-label="t('edge.nav')">
        <button
          v-for="k in sections" :key="k" type="button"
          :aria-pressed="section === k" :data-section="k"
          @click="section = k"
        >{{ t(`edge.sections.${k}`) }}</button>
      </nav>

      <!-- 站点：所有站点走默认模板；历史单独指定的站点只提供恢复默认，不再逐站配置 -->
      <template v-if="section === 'sites'">
        <a-card size="small">
          <div class="tools">
            <label>{{ t('edge.default') }}</label>
            <a-select v-model:value="draft.default" :options="profileNames" />
            <HelpTip :text="t('edge.inheritance')" />
          </div>
          <a-table :data-source="domains.map(domain => ({ domain }))" row-key="domain" size="small" :pagination="{ pageSize: 8 }" :scroll="{ x: 420 }">
            <a-table-column key="domain" :title="t('edge.site')" data-index="domain" />
            <a-table-column key="running" :title="t('edge.current')">
              <template #default="{ record }">{{ modeOf(view.config, record.domain) }}</template>
            </a-table-column>
            <a-table-column v-if="hasOverrides" key="profile" :title="t('edge.assignment')">
              <template #default="{ record }">
                <a-tag v-if="draft.sites[record.domain]" closable @close.prevent="assign(record.domain)">
                  {{ profileLabel(draft.sites[record.domain]) }}
                </a-tag>
                <span v-else class="dim">{{ t('edge.inherit') }}</span>
              </template>
            </a-table-column>
          </a-table>
        </a-card>
      </template>

      <!-- 默认模板：只保留最常用的开关，其余收进高级设置 -->
      <template v-if="section === 'policies'">
        <a-card size="small" :title="t('edge.defaultPolicy')">
          <a-form v-if="profile" layout="vertical" class="fields three">
            <a-form-item :label="t('edge.mode')">
              <a-select v-model:value="profile.mode" :options="options(['off','observe','block'])" />
            </a-form-item>
            <a-form-item :label="t('edge.level')">
              <a-select v-model:value="profile.level" :options="[1,2,3,4].map(value => ({ value, label: t('edge.level'+value) }))" />
            </a-form-item>
            <a-form-item :label="t('edge.threshold')">
              <a-input-number v-model:value="profile.threshold" :min="1" :max="100" />
            </a-form-item>
          </a-form>
        </a-card>
        <a-card v-if="profile" size="small" :title="t('edge.cc')">
          <a-form layout="vertical" class="fields three">
            <a-form-item :label="t('edge.rate')"><a-input-number v-model:value="profile.rate" :min="0" :max="100000" /></a-form-item>
            <a-form-item :label="t('edge.burst')"><a-input-number v-model:value="profile.burst" :min="0" :max="100000" /></a-form-item>
            <a-form-item :label="t('edge.onLimit')"><a-select v-model:value="profile.onLimit" :options="options(['log','limit','challenge','ban'])" /></a-form-item>
          </a-form>
        </a-card>
      </template>

      <!-- 规则例外 -->
      <template v-if="section === 'exceptions'">
        <a-card size="small">
          <template #title>{{ t('edge.exact') }}<HelpTip :text="t('edge.exactHint')" /></template>
          <template #extra><a-button size="small" @click="addException()">{{ t('common.add') }}</a-button></template>
          <div v-if="!draft.exceptions.length" class="dim">{{ t('edge.exactEmpty') }}</div>
          <div v-for="(x,i) in draft.exceptions" :key="i" class="tools">
            <a-select v-model:value="x.site" :options="domainNames" show-search />
            <a-input v-model:value="x.method" placeholder="POST" />
            <a-input v-model:value="x.path" :placeholder="t('edge.path')" />
            <a-input-number v-model:value="x.rule" :min="910000" :max="948999" placeholder="CRS ID" />
            <a-input v-model:value="x.arg" :placeholder="t('edge.arg')" />
            <a-button danger type="text" @click="draft.exceptions.splice(i, 1)">{{ t('common.remove') }}</a-button>
          </div>
        </a-card>
      </template>

      <!-- 事件与误报：同一份实时事件列表，按「是否只含误报」筛选 -->
      <template v-if="section === 'events'">
        <a-card size="small" :title="t('edge.events')">
          <template #extra>
            <a-radio-group v-model:value="eventFilter" size="small" button-style="solid">
              <a-radio-button value="all">{{ t('edge.eventAll') }}</a-radio-button>
              <a-radio-button value="reviews">{{ t('edge.reviewOnly') }}</a-radio-button>
            </a-radio-group>
          </template>
          <WafEvents :domains="domains" :only-reviews="eventFilter === 'reviews'" @exception="addException" />
        </a-card>
      </template>

      <!-- 版本与设置：保留天数、运行明细属于低频项，默认折叠 -->
      <template v-if="section === 'settings'">
        <a-card size="small" :title="t('edge.history')">
          <a-list size="small" :data-source="view.history">
            <template #renderItem="{item}"><a-list-item>
              <span class="mono">#{{ item.id }} · {{ fmtDateTime(item.createdAt) }}</span>
              <a-button size="small" @click="restore(item.id)">{{ t('edge.restore') }}</a-button>
            </a-list-item></template>
          </a-list>
          <a-collapse ghost class="sub-collapse">
            <a-collapse-panel key="advanced" :header="t('edge.advancedPolicy')">
              <div class="tools">
                <label>{{ t('edge.days') }}</label>
                <a-input-number v-model:value="draft.days" :min="1" :max="365" />
                <HelpTip :text="t('edge.updateHint')" />
              </div>
              <div class="history-title">{{ t('edge.runtime') }}</div>
              <a-descriptions :column="{ xs: 1, sm: 2, lg: 3 }" size="small" bordered>
                <a-descriptions-item :label="t('edge.queue')">{{ health.worker.queue }}</a-descriptions-item>
                <a-descriptions-item :label="t('edge.errors')">{{ health.worker.errors }}</a-descriptions-item>
                <a-descriptions-item :label="t('edge.duration')">{{ health.worker.lastMicros }} µs</a-descriptions-item>
              </a-descriptions>
            </a-collapse-panel>
          </a-collapse>
        </a-card>
      </template>
    </section>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { isAxiosError } from 'axios'
import { message, Modal } from 'ant-design-vue'
import { DownOutlined } from '@ant-design/icons-vue'
import { useI18n } from 'vue-i18n'
import { get, getQuiet, post, put } from '../api'
import { usePolling } from '../composables/usePolling'
import type { EdgeHealth } from './edgeWaf'
import { fmtDateTime } from '../utils/format'
import { download, edgeURL, sections, type EdgeView, type Policy, type Exception, type WafSection } from './edgeWaf'
import WafEvents from './WafEvents.vue'
import HelpTip from '../shared/ui/HelpTip.vue'

const { t, te } = useI18n()
const props = defineProps<{ active: boolean }>()
const busy = ref(false)
const view = ref<EdgeView>()
const health = ref<EdgeHealth>()
const healthUnknown = ref(false)
const conflict = ref(false)
const section = ref<WafSection>('sites')
const stale = computed(() => conflict.value || (!!view.value && !!health.value && view.value.revision !== health.value.revision))
const healthLevel = computed(() => {
  const h = health.value
  if (healthUnknown.value || !h) return 'warning'
  if (!h.configured || !h.worker.online) return h.active ? 'error' : 'warning'
  if (!h.ready) return 'error'
  return h.active ? 'success' : 'info'
})
const healthColor = computed(() => {
  if (!health.value || healthUnknown.value) return 'default'
  return ({ success: 'green', info: 'default', warning: 'orange', error: 'red' } as Record<string, string>)[healthLevel.value] || 'default'
})
const healthShort = computed(() => {
  const h = health.value
  if (!h || healthUnknown.value) return t('edge.statusUnknown')
  if (!h.configured || !h.worker.online) return t('edge.statusOffline')
  if (!h.ready) return t('edge.statusDrift')
  return h.active ? t('edge.readyShort', { id: h.revision }) : t('edge.statusInactive')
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
}, 15000, { immediate: false, enabled: () => props.active && !!view.value })

const draft = ref<Policy>()
const previewText = ref('')
const upload = ref<HTMLInputElement>()
const eventFilter = ref<'all' | 'reviews'>('all')
const options = (values: string[]) => values.map(value => ({ value, label: t(`edge.${value}`) }))
const profile = computed(() => draft.value && draft.value.profiles[draft.value.default])
const dirty = computed(() => JSON.stringify(view.value?.config) !== JSON.stringify(draft.value))
const active = computed(() => {
  const d = draft.value
  return d && [d.default, ...Object.values(d.sites), ...d.routes.map(r => r.profile)].some(n => d.profiles[n]?.mode !== 'off')
})
const domains = computed(() => [...new Set([...(view.value?.sites || []).map(s => s.domain.toLowerCase()), ...Object.keys(draft.value?.sites || {})])].sort())
const hasOverrides = computed(() => Object.keys(draft.value?.sites || {}).length > 0)
const domainNames = computed(() => domains.value.map(value => ({ value, label: value })))
const profileLabel = (name: string) => (te('edge.templates.' + name) ? t('edge.templates.' + name) : name)
const profileNames = computed(() => Object.keys(draft.value?.profiles || {}).sort().map(value => ({ value, label: profileLabel(value) })))
function assign(domain: string, n?: string) {
  if (!draft.value) return
  if (n) draft.value.sites[domain] = n
  else delete draft.value.sites[domain]
}
function modeOf(d: Policy, site: string) {
  const mode = d.profiles[d.sites[site] || d.default]?.mode
  return mode ? t(`edge.${mode}`) : '—'
}
function addException(x?: Exception) {
  if (x && draft.value?.exceptions.some(e => e.site === x.site && e.method === x.method && e.path === x.path && e.rule === x.rule && e.arg === x.arg)) {
    section.value = 'exceptions'
    return
  }
  draft.value?.exceptions.push(x || { site: domains.value[0] || '', method: 'POST', path: '/', arg: '', rule: 941100 })
  section.value = 'exceptions'
}
function adopt(c: Policy) {
  draft.value = JSON.parse(JSON.stringify(c))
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
function onMore(e: { key: string }) {
  if (e.key === 'export') download(draft.value, 'waf-policy')
  else if (e.key === 'import') upload.value?.click()
}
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
    const p = await post<Record<string, number>>(edgeURL + '/preview', draft.value, { timeout: 60000 })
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
watch(() => props.active, on => {
  if (on && !view.value && !busy.value) void load()
}, { immediate: true })
</script>

<style scoped>
.edge { display: grid; min-width: 0; grid-template-columns: minmax(0, 1fr); gap: 10px; }
.edge-bar { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; }
.edge-status { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.sub-nav { display: flex; flex-wrap: wrap; gap: 4px; padding: 3px; background: var(--surface-canvas); border: 1px solid var(--border-card); border-radius: 8px; width: fit-content; max-width: 100%; }
.sub-nav button { padding: 4px 12px; font-size: 13px; color: var(--color-slate); background: transparent; border: 0; border-radius: 6px; cursor: pointer; }
.sub-nav button:hover { color: var(--color-ink); }
.sub-nav button[aria-pressed='true'] { color: var(--color-ink); background: var(--surface-card); font-weight: 500; box-shadow: 0 1px 2px rgba(0, 0, 0, .08); }
.tools { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 8px 0; }
.tools > label { font-size: 13px; color: var(--color-slate); }
.tools > .ant-input, .tools > .ant-select { width: 165px; max-width: 100%; }
.tools .push { margin-inline-start: auto; }
.override-bar { padding: 8px; background: var(--surface-canvas); border-radius: 8px; }
.fields { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(200px, 100%), 1fr)); gap: 0 14px; }
.fields.three { grid-template-columns: repeat(auto-fit, minmax(min(170px, 100%), 1fr)); }
.fields .ant-input-number { width: 100%; }
.dim { font-size: 12px; color: var(--color-slate); overflow-wrap: anywhere; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12px; }
.sub-collapse { margin-top: 4px; }
.sub-collapse :deep(.ant-collapse-header) { padding-inline: 0 !important; }
.sub-collapse :deep(.ant-collapse-content-box) { padding-inline: 0 !important; }
.route-collapse { background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.history-title { margin: 12px 0 4px; font-size: 13px; font-weight: 500; color: var(--color-ink); }
.edge :deep(.ant-table .ant-select) { width: 165px; max-width: 100%; }
@media (max-width: 767px) {
  .sub-nav { width: 100%; overflow-x: auto; flex-wrap: nowrap; }
  .sub-nav button { flex: 0 0 auto; }
  .tools > .ant-input, .tools > .ant-select { width: 100%; }
  .tools > .ant-btn { flex: 1 1 auto; }
}
</style>
