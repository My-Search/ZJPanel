<template>
  <template v-if="draft">
  <section v-show="view === 'coverage'" id="waf-view-coverage" class="view-section">
    <div class="view-head">
      <h3 class="view-title">{{ t('edge.navCoverage') }}</h3>
      <p class="view-sub">{{ t('edge.bandCoverageSub') }}</p>
    </div>
    <div class="coverage-grid">
      <a-card size="small" class="spread-card site-policy-card">
        <template #title>
          <span class="title-with-help">{{ t('edge.siteOverviewTitle') }}<HelpTip :text="t('edge.siteOverviewHint')" :width="380" /></span>
        </template>
        <template #extra><a-tag>{{ t('edge.siteCount', { n: domainNames.length }) }}</a-tag></template>
        <SitePolicyOverview :config="draft" :selected-site="selectedSite" @edit="emit('editSite', $event)" />
      </a-card>

      <a-card size="small" class="spread-card route-policy-card">
        <template #title>
          <span class="title-with-help">{{ t('edge.pathRoutes') }}<HelpTip :text="t('edge.routeHint')" :width="380" /></span>
        </template>
        <template #extra><a-tag>{{ t('edge.routeCount', { n: draft.routes.length }) }}</a-tag></template>
        <div v-for="(r, i) in draft.routes" :key="routeKey(r)" class="route-item">
          <div class="route-fields">
            <label class="cell"><span>{{ t('edge.site') }}</span><a-select v-model:value="r.site" :options="domainNames" show-search :aria-label="t('edge.site')" /></label>
            <label class="cell"><span>{{ t('edge.prefix') }}</span><a-input v-model:value="r.prefix" :placeholder="t('edge.prefix')" :aria-label="t('edge.prefix')" /></label>
            <label class="cell method-cell"><span>{{ t('edge.method') }}</span><a-input v-model:value="r.method" :placeholder="t('edge.method')" :aria-label="t('edge.method')" @blur="r.method = r.method.trim().toUpperCase()" /></label>
            <label class="cell"><span>{{ t('edge.profiles') }}</span><a-select v-model:value="r.profile" :options="profiles" :aria-label="t('edge.profiles')" /></label>
          </div>
          <a-button type="text" danger size="small" :aria-label="`${t('common.remove')} · ${r.prefix || i + 1}`" @click="draft.routes.splice(i, 1)">{{ t('common.remove') }}</a-button>
        </div>
        <a-button size="small" :disabled="!domainNames.length" @click="addRoute">+ {{ t('common.add') }}</a-button>
      </a-card>
    </div>
  </section>

  <section v-show="view === 'access'" id="waf-view-access" class="view-section">
    <div class="view-head">
      <h3 class="view-title">{{ t('edge.band2Title') }}</h3>
      <p class="view-sub">{{ t('edge.band2Sub') }}</p>
    </div>

    <a-card size="small" class="spread-card access-policy-card">
      <template #title>
        <span class="title-with-help">{{ t('edge.access') }}<HelpTip :text="t('edge.accessHint')" :width="380" /></span>
      </template>
      <AccessRules :config="draft" />
    </a-card>

    <a-collapse v-model:activeKey="advancedOpen" class="detail-collapse exception-collapse">
      <a-collapse-panel key="exceptions">
        <template #header>
          <span class="collapse-head">
            <span class="collapse-title">{{ t('edge.exact') }} ({{ draft.exceptions.length }})</span>
          </span>
        </template>
        <template #extra><span @click.stop><HelpTip :text="t('edge.exactHint')" :width="360" /></span></template>
        <div class="panel-tools">
          <span class="note">{{ t('edge.exceptions') }}</span>
          <a-button size="small" @click="startAdd">{{ t('common.add') }}</a-button>
        </div>
        <div v-if="!draft.exceptions.length && !adding" class="note">{{ t('edge.exactEmpty') }}</div>
        <div v-for="(x, i) in entries" :key="i" class="exception-row">
          <a-select v-model:value="x.site" :options="domainNames" show-search :aria-label="t('edge.site')" />
          <a-input v-model:value="x.method" placeholder="POST" :aria-label="t('edge.method')" />
          <a-input v-model:value="x.path" :placeholder="t('edge.path')" :aria-label="t('edge.path')" />
          <a-select v-model:value="x.rule" :options="detectorOptions" :placeholder="t('edge.ruleId')" :aria-label="t('edge.ruleId')" />
          <a-select v-model:value="x.location" :options="locationOptions" :aria-label="t('edge.paramLocation')" />
          <a-input v-model:value="x.arg" :placeholder="t('edge.arg')" :aria-label="t('edge.arg')" />
          <a-select :value="expiryLabel(x)" :options="expiryOptions" :aria-label="t('edge.expiry')" @change="(v: number) => setExpiry(x, v)" />
          <template v-if="adding && i === draft.exceptions.length">
            <a-button type="primary" :disabled="!x.site || !x.arg || !x.path || !x.method || !x.location" @click="addException(x); adding = undefined">{{ t('common.save') }}</a-button>
            <a-button @click="adding = undefined">{{ t('common.cancel') }}</a-button>
          </template>
          <a-button v-else danger type="text" @click="draft.exceptions.splice(i, 1)">{{ t('common.remove') }}</a-button>
        </div>
      </a-collapse-panel>
    </a-collapse>

    <a-card size="small" class="spread-card pack-policy-card">
      <template #title>
        <span class="title-with-help">{{ t('edge.packs') }}<HelpTip :text="t('edge.packHint')" :width="380" /></span>
      </template>
      <PackEditor :config="draft" />
    </a-card>
  </section>

  <section v-show="view === 'verify'" id="waf-view-verify" class="view-section">
    <div class="view-head">
      <h3 class="view-title">{{ t('edge.band3Title') }}</h3>
      <p class="view-sub">{{ t('edge.band3Sub') }}</p>
    </div>
    <div class="verify-grid">
      <a-card size="small" class="spread-card verify-policy-card">
        <template #title>{{ t('edge.verify') }}</template>
        <PolicyChecks :config="draft" :history="viewHistory" :history-mode="false" auto-save />
      </a-card>
      <a-card size="small" class="spread-card history-policy-card">
        <template #title>
          <span class="title-with-help">{{ t('edge.history') }}<HelpTip :text="t('edge.historyAutoHint')" :width="360" /></span>
        </template>
        <template #extra><a-tag>{{ t('edge.historyCount', { n: viewHistory.length }) }}</a-tag></template>
        <PolicyChecks :config="draft" :history="viewHistory" :history-mode="true" auto-save :current-revision="edgeView?.revision" @restore="restoreVersion" />
      </a-card>
    </div>
  </section>
  </template>
</template>

<script setup lang="ts">
import { computed, h, ref } from 'vue'
import { Modal } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { detectors, locations, siteHasCustomPolicy, type Exception, type Policy } from '../edgeWaf'
import { fmtDateTime } from '../../utils/format'
import AccessRules from './AccessRules.vue'
import PackEditor from './PackEditor.vue'
import PolicyChecks from './PolicyChecks.vue'
import SitePolicyOverview from './SitePolicyOverview.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'

defineProps<{ selectedSite?: string; view: string }>()
const emit = defineEmits<{ editSite: [site: string] }>()
const { t } = useI18n()
const { draft, view: edgeView, domainNames, advancedOpen, addException } = useEdgeWaf()
const viewHistory = computed(() => edgeView.value?.history || [])

const profiles = computed(() => Object.keys(draft.value?.profiles || {}).map(value => ({ value, label: value })))
const adding = ref<Exception>()
const entries = computed(() => adding.value ? [...(draft.value?.exceptions || []), adding.value] : draft.value?.exceptions || [])
const detectorOptions = computed(() => Object.entries(detectors).map(([id, reason]) => ({ value: Number(id), label: `${id} · ${t('edge.reason.' + reason)}` })))
const locationOptions = computed(() => locations.map(value => ({ value, label: t('edge.loc.' + value) })))
const expiryOptions = computed(() => [0, 10, 60, 1440, 10080].map(value => ({ value, label: t('edge.duration.' + value) })))
function startAdd() {
  adding.value = { site: domainNames.value[0]?.value || '', method: 'POST', path: '/', arg: '', rule: 910200, location: 'form' }
}
function expiryLabel(x: Exception) {
  if (!x.expires) return t('edge.duration.0')
  return x.expires * 1000 <= Date.now() ? t('edge.expired') : fmtDateTime(x.expires * 1000)
}
function setExpiry(x: Exception, minutes: number) {
  if (minutes) x.expires = Math.floor(Date.now() / 1000) + minutes * 60
  else delete x.expires
}
// 使用 WeakMap 生成稳定 key：删除中间路径规则时避免输入框状态随下标错位。
const routeKeyMap = new WeakMap<object, number>()
let routeKeySeq = 0
function routeKey(route: object) {
  let id = routeKeyMap.get(route)
  if (!id) { id = ++routeKeySeq; routeKeyMap.set(route, id) }
  return id
}
function addRoute() {
  if (!draft.value || !domainNames.value.length) return
  draft.value.routes.push({ site: domainNames.value[0]!.value, method: '', prefix: '/', profile: draft.value.default })
}
function policyDiff(next: Policy): string[] {
  const current = draft.value
  if (!current) return []
  const lines: string[] = []
  if (current.default !== next.default) lines.push(t('edge.historyDiffDefault', { from: current.default, to: next.default }))
  const customSites = (policy: Policy) => domainNames.value.filter(d => siteHasCustomPolicy(policy, d.value)).length
  const counters: [number, number, string][] = [
    [customSites(current), customSites(next), 'edge.historyDiffSites'],
    [current.routes.length, next.routes.length, 'edge.historyDiffRoutes'],
    [current.rules.length, next.rules.length, 'edge.historyDiffRules'],
    [current.exceptions.length, next.exceptions.length, 'edge.historyDiffExceptions'],
    [current.packs?.length || 0, next.packs?.length || 0, 'edge.historyDiffPacks'],
  ]
  for (const [from, to, key] of counters) if (from !== to) lines.push(t(key, { from, to }))
  const names = new Set([...Object.keys(current.profiles), ...Object.keys(next.profiles)])
  let changedProfiles = 0
  for (const name of names) if (JSON.stringify(current.profiles[name]) !== JSON.stringify(next.profiles[name])) changedProfiles++
  if (changedProfiles) lines.push(t('edge.historyDiffProfiles', { n: changedProfiles }))
  return lines
}
function restoreVersion(value: Policy) {
  const lines = policyDiff(value)
  Modal.confirm({
    title: t('edge.applyVersion'),
    content: h('div', { class: 'history-confirm' }, [
      h('p', { style: 'margin: 0 0 8px' }, t('edge.historyInlineConfirm')),
      ...(lines.length ? [h('div', { style: 'font-size: 12px; line-height: 1.7; color: var(--color-slate)' }, [
        h('div', { style: 'font-weight: 600; margin-bottom: 2px' }, t('edge.historyDiffHeading')),
        ...lines.map(line => h('div', line)),
      ])] : []),
    ]),
    onOk: () => { draft.value = JSON.parse(JSON.stringify(value)) },
  })
}
</script>

<style scoped>
.view-section { display: grid; gap: 12px; min-width: 0; }
.view-head { display: grid; gap: 2px; padding: 2px 2px 0; }
.view-title { margin: 0; font-size: 15px; font-weight: 600; line-height: 1.4; color: var(--color-ink); }
.view-sub { margin: 0; font-size: 12px; line-height: 1.5; color: var(--color-slate); }
.coverage-grid { display: grid; grid-template-columns: minmax(0, 1.15fr) minmax(0, 0.85fr); gap: 12px; align-items: start; }
.verify-grid { display: grid; grid-template-columns: minmax(0, 1.25fr) minmax(0, 0.75fr); gap: 12px; align-items: start; }
.spread-card { min-width: 0; }
.spread-card :deep(.ant-card-body) { padding-top: 12px; }
.spread-card :deep(.ant-card-extra .ant-tag) { margin-inline-end: 0; font-size: 11px; }
.collapse-head { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
.title-with-help { display: inline-flex; align-items: center; gap: 2px; }
.route-item { padding: 10px; border: 1px solid var(--border-card); border-radius: var(--radius-cards); margin-bottom: 8px; display: flex; align-items: flex-end; gap: 8px; }
.route-fields { flex: 1; min-width: 0; display: grid; grid-template-columns: 1.2fr 1fr 86px 1fr; gap: 8px; }
.cell { display: grid; gap: 4px; min-width: 0; font-size: 12px; color: var(--color-slate); }
.cell :deep(.ant-select) { width: 100%; }
.spread-card :deep(.row) { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 8px 0; }
.spread-card :deep(.row > :is(.ant-select, .ant-input, .ant-input-number, strong, span:not(.ant-tag))) { flex: 1 1 120px; min-width: 0; overflow-wrap: anywhere; }
.spread-card :deep(.group) { border: 1px solid var(--border-card); border-radius: var(--radius-cards); padding: 10px; }
.spread-card :deep(.grid) { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 14px; }
.spread-card :deep(.note), .note { font-size: 12px; color: var(--color-slate); line-height: 1.6; margin: 0 0 8px; }
.spread-card :deep(.ant-input-number) { width: 100%; }
.spread-card :deep(.ant-form-item) { margin-bottom: 12px; }
.spread-card :deep(.ant-form-item-label) { white-space: normal; }
.detail-collapse { background: var(--waf-card-bg, var(--surface-card)); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.detail-collapse :deep(.ant-collapse-item) { border-bottom: 0; }
.detail-collapse :deep(.ant-collapse-header) { padding: 0 12px !important; min-height: 38px; align-items: center !important; font-size: 14px !important; }
.detail-collapse :deep(.ant-collapse-item-active > .ant-collapse-header) { border-bottom: 1px solid var(--border-card); }
.detail-collapse :deep(.ant-collapse-content-box) { padding: 12px !important; }
.detail-collapse :deep(.collapse-head) { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.detail-collapse :deep(.collapse-title) { font-weight: 600; font-size: 14px; color: var(--color-ink); }
.panel-tools { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px; }
.exception-row { display: grid; grid-template-columns: 1.2fr 80px 1.2fr 1.3fr 100px 1fr 110px auto; gap: 6px; align-items: center; margin: 8px 0; }
.exception-row .ant-input, .exception-row .ant-select { width: 100%; min-width: 0; }
@media (max-width: 1199px) {
  .coverage-grid, .verify-grid { grid-template-columns: minmax(0, 1fr); }
  .exception-row { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 767px) {
  .route-fields { grid-template-columns: minmax(0, 1fr); }
  .route-item { flex-direction: column; align-items: stretch; }
  .route-item > .ant-btn { align-self: flex-end; }
  .spread-card :deep(.grid) { grid-template-columns: minmax(0, 1fr); }
}
</style>
