<template>
  <div v-if="draft" class="policy-bands">
    <div id="waf-band-coverage" class="coverage-grid">
      <a-card size="small" class="spread-card site-policy-card" :title="t('edge.siteOverviewTitle')">
        <p class="note">{{ t('edge.siteOverviewHint') }}</p>
        <SitePolicyOverview :config="draft" :selected-site="selectedSite" @edit="emit('editSite', $event)" />
      </a-card>

      <div class="coverage-side">
        <a-card size="small" class="spread-card route-policy-card" :title="t('edge.pathRoutes')">
          <p class="note">{{ t('edge.routeHint') }}</p>
          <div v-for="(r, i) in draft.routes" :key="i" class="route-item">
            <div class="route-fields">
              <label class="cell"><span>{{ t('edge.site') }}</span><a-select v-model:value="r.site" :options="domainNames" show-search /></label>
              <label class="cell"><span>{{ t('edge.prefix') }}</span><a-input v-model:value="r.prefix" :placeholder="t('edge.prefix')" /></label>
              <label class="cell method-cell"><span>{{ t('edge.method') }}</span><a-input v-model:value="r.method" :placeholder="t('edge.method')" @blur="r.method = r.method.trim().toUpperCase()" /></label>
              <label class="cell"><span>{{ t('edge.profiles') }}</span><a-select v-model:value="r.profile" :options="profiles" /></label>
            </div>
            <a-button type="text" danger size="small" @click="draft.routes.splice(i, 1)">{{ t('common.remove') }}</a-button>
          </div>
          <a-button size="small" :disabled="!domainNames.length" @click="addRoute">+ {{ t('common.add') }}</a-button>
        </a-card>

        <a-card size="small" class="spread-card template-library-card" :body-style="{ padding: '8px 12px' }">
          <a-collapse class="template-collapse">
            <a-collapse-panel key="templates" :header="t('edge.templateLibrary')">
              <div class="template-body">
                <ProfileSettings v-model:name="selectedTemplate" :config="draft" @use-default="confirmGlobal" />
              </div>
            </a-collapse-panel>
          </a-collapse>
        </a-card>
      </div>
    </div>

    <section id="waf-band-access" class="policy-band">
      <div class="band-head">
        <span class="band-index">02</span>
        <div>
          <h3 class="band-title">{{ t('edge.band2Title') }}</h3>
          <p class="band-sub">{{ t('edge.band2Sub') }}</p>
        </div>
      </div>

      <a-card size="small" class="spread-card access-policy-card" :title="t('edge.access')">
        <AccessRules :config="draft" />
      </a-card>

      <a-collapse v-model:activeKey="advancedOpen" class="detail-collapse exception-collapse">
        <a-collapse-panel key="exceptions">
          <template #header>{{ t('edge.exact') }} ({{ draft.exceptions.length }})</template>
          <template #extra><span @click.stop><HelpTip :text="t('edge.exactHint')" /></span></template>
          <div class="panel-tools">
            <span class="note">{{ t('edge.exceptions') }}</span>
            <a-button size="small" @click="startAdd">{{ t('common.add') }}</a-button>
          </div>
          <div v-if="!draft.exceptions.length && !adding" class="note">{{ t('edge.exactEmpty') }}</div>
          <div v-for="(x, i) in entries" :key="i" class="exception-row">
            <a-select v-model:value="x.site" :options="domainNames" show-search />
            <a-input v-model:value="x.method" placeholder="POST" />
            <a-input v-model:value="x.path" :placeholder="t('edge.path')" />
            <a-select v-model:value="x.rule" :options="detectorOptions" :placeholder="t('edge.ruleId')" />
            <a-select v-model:value="x.location" :options="locationOptions" />
            <a-input v-model:value="x.arg" :placeholder="t('edge.arg')" />
            <a-select :value="expiryLabel(x)" :options="expiryOptions" :aria-label="t('edge.expiry')" @change="(v: number) => setExpiry(x, v)" />
            <template v-if="adding && i === draft.exceptions.length">
              <a-button type="primary" :disabled="!x.site || !x.arg || !x.path || !x.method || !x.location" @click="addException(x); adding = undefined">{{ t('common.save') }}</a-button>
              <a-button @click="adding = undefined">{{ t('common.cancel') }}</a-button>
            </template>
            <a-button v-else danger type="text" @click="draft.exceptions.splice(i, 1)">{{ t('common.remove') }}</a-button>
          </div>
        </a-collapse-panel>
      </a-collapse>

      <a-card size="small" class="spread-card pack-policy-card" :title="t('edge.packs')">
        <PackEditor :config="draft" />
      </a-card>
    </section>

    <section id="waf-band-verify" class="policy-band">
      <div class="band-head">
        <span class="band-index">03</span>
        <div>
          <h3 class="band-title">{{ t('edge.band3Title') }}</h3>
          <p class="band-sub">{{ t('edge.band3Sub') }}</p>
        </div>
      </div>
      <div class="verify-grid">
        <a-card size="small" class="spread-card verify-policy-card" :title="t('edge.verify')">
          <PolicyChecks :config="draft" :history="view?.history || []" :history-mode="false" auto-save />
        </a-card>
        <a-card size="small" class="spread-card history-policy-card" :title="t('edge.history')">
          <PolicyChecks :config="draft" :history="view?.history || []" :history-mode="true" auto-save @restore="restoreVersion" />
        </a-card>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { Modal } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { detectors, locations, type Exception, type Policy } from '../edgeWaf'
import { fmtDateTime } from '../../utils/format'
import ProfileSettings from './ProfileSettings.vue'
import AccessRules from './AccessRules.vue'
import PackEditor from './PackEditor.vue'
import PolicyChecks from './PolicyChecks.vue'
import SitePolicyOverview from './SitePolicyOverview.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'

defineProps<{ selectedSite?: string }>()
const emit = defineEmits<{ editSite: [site: string] }>()
const { t } = useI18n()
const { draft, view, domainNames, advancedOpen, addException } = useEdgeWaf()
const selectedTemplate = ref(draft.value?.default || '')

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
function addRoute() {
  if (!draft.value || !domainNames.value.length) return
  draft.value.routes.push({ site: domainNames.value[0]!.value, method: '', prefix: '/', profile: draft.value.default })
}
function confirmGlobal(name: string) {
  const c = draft.value
  const profile = c?.profiles[name]
  if (!c || !profile) return
  Modal.confirm({
    title: t('edge.useDefault'),
    content: [
      t('edge.profileSwitch', { from: c.default, to: name }),
      t('edge.sensitiveChange', { inspection: t('edge.' + profile.inspection), timeout: t('edge.' + (profile.timeoutMode || 'off')) }),
    ].join(' '),
    onOk: () => {
      if (draft.value?.profiles[name]) draft.value.default = name
      selectedTemplate.value = name
    },
  })
}
function restoreVersion(value: Policy) {
  Modal.confirm({
    title: t('edge.applyVersion'),
    content: t('edge.historyInlineConfirm'),
    onOk: () => { draft.value = JSON.parse(JSON.stringify(value)) },
  })
}
</script>

<style scoped>
.policy-bands { display: grid; gap: 24px; min-width: 0; }
.coverage-grid { display: grid; grid-template-columns: minmax(0, 1.05fr) minmax(0, 0.95fr); gap: 12px; align-items: start; }
.coverage-side { display: grid; gap: 12px; min-width: 0; }
.policy-band { display: grid; gap: 12px; min-width: 0; scroll-margin-top: 16px; }
.band-head { display: flex; align-items: center; gap: 10px; padding: 2px 2px 0; }
.band-index { display: inline-flex; align-items: center; justify-content: center; width: 28px; height: 28px; border-radius: 8px; background: rgba(59, 130, 246, 0.14); color: #60a5fa; font-size: 13px; font-weight: 700; flex-shrink: 0; }
.band-title { margin: 0; font-size: 15px; font-weight: 600; color: var(--color-ink); line-height: 1.4; }
.band-sub { margin: 2px 0 0; font-size: 12px; color: var(--color-slate); line-height: 1.5; }
.verify-grid { display: grid; grid-template-columns: minmax(0, 1.15fr) minmax(0, 0.85fr); gap: 12px; align-items: start; }
.spread-card { min-width: 0; }
.spread-card :deep(.ant-card-body) { padding-top: 12px; }
.route-item { padding: 10px; border: 1px solid var(--border-card); border-radius: var(--radius-cards); margin-bottom: 8px; display: flex; align-items: flex-end; gap: 8px; }
.route-fields { flex: 1; min-width: 0; display: grid; grid-template-columns: 1.2fr 1fr 86px 1fr; gap: 8px; }
.cell { display: grid; gap: 4px; min-width: 0; font-size: 12px; color: var(--color-slate); }
.cell :deep(.ant-select) { width: 100%; }
.template-collapse { background: transparent; border: 0; }
.template-body { min-width: 0; }
.spread-card :deep(.row) { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 8px 0; }
.spread-card :deep(.row > :is(.ant-select, .ant-input, .ant-input-number, span, strong)) { flex: 1 1 120px; min-width: 0; overflow-wrap: anywhere; }
.spread-card :deep(.group) { border: 1px solid var(--border-card); border-radius: var(--radius-cards); padding: 10px; }
.spread-card :deep(.grid) { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 14px; }
.spread-card :deep(.note), .note { font-size: 12px; color: var(--color-slate); line-height: 1.6; margin: 0 0 8px; }
.spread-card :deep(.ant-input-number) { width: 100%; }
.spread-card :deep(.ant-form-item) { margin-bottom: 12px; }
.spread-card :deep(.ant-form-item-label) { white-space: normal; }
.detail-collapse { background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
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
