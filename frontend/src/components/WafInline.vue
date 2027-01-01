<template>
  <a-spin :spinning="busy">
    <a-result v-if="!view || !draft || !health" status="info" :title="t('edge.unavailable')">
      <template #extra><a-button @click="load">{{ t('common.refresh') }}</a-button></template>
    </a-result>
    <section v-else class="edge">
      <div class="pipeline">
        <span class="pipe-title">{{ t('waf.pipeline.title') }}</span>
        <span class="pipe-node" :class="modeState"><i class="pipe-dot"></i>{{ t('edge.pipeline.detect') }} · {{ pipelineModeText }}</span>
        <span class="pipe-arrow">→</span>
        <span class="pipe-node" :class="ccState"><i class="pipe-dot"></i>{{ t('edge.cc') }} · {{ ccTag }}</span>
        <span class="pipe-arrow">→</span>
        <span class="pipe-node" :class="enforceState"><i class="pipe-dot"></i>{{ t('edge.pipeline.enforce') }} · {{ healthShort }}</span>
        <HelpTip :text="healthMessage" />
        <a-tag v-if="props.active && saving" color="processing" class="pipe-tag">{{ t('edge.saving') }}</a-tag>
        <a-tag v-else-if="props.active && saveFailed" color="error" class="pipe-tag">{{ t('edge.saveFailed') }}</a-tag>
        <a-tag v-if="props.active && incomplete" color="warning" class="pipe-tag">{{ t('edge.incompleteAutoSave') }}</a-tag>
        <a-button size="small" class="pipe-refresh" @click="reload">{{ t('common.refresh') }}</a-button>
      </div>
      <a-alert v-if="props.active && stale" show-icon type="warning" :message="t('edge.stale')" />
      <a-alert v-if="props.active && saveInvalid" show-icon type="warning" :message="t('edge.invalidAutoSave')" />
      <a-alert v-if="healthLevel === 'warning' || healthLevel === 'error'" :type="healthLevel" show-icon :message="healthMessage" />

      <nav class="section-nav" :aria-label="t('edge.secNav')">
        <div class="nav-links">
          <a href="#waf-band-policy" @click.prevent="jump('waf-band-policy')">{{ t('edge.navPolicy') }}</a>
          <a href="#waf-band-coverage" @click.prevent="jump('waf-band-coverage')">{{ t('edge.navCoverage') }}</a>
          <a href="#waf-band-access" @click.prevent="jump('waf-band-access')">{{ t('edge.navAccess') }}</a>
          <a href="#waf-band-verify" @click.prevent="jump('waf-band-verify')">{{ t('edge.navVerify') }}</a>
        </div>
        <span class="auto-save-hint"><i class="auto-dot"></i>{{ t('edge.autoSaveHint') }}</span>
      </nav>

      <section id="waf-band-policy" class="policy-band">
        <div class="band-head">
          <span class="band-index">01</span>
          <div>
            <h3 class="band-title">{{ t('edge.band1Title') }}</h3>
            <p class="band-sub">{{ t('edge.band1Sub') }}</p>
          </div>
        </div>

        <a-card id="waf-scope-card" size="small" class="config-card quick-config-card">
          <template #title>{{ t('edge.policyMainTitle') }}<HelpTip :text="t('edge.quickSyncHint')" /></template>
          <div class="scope-bar">
            <span class="scope-label">{{ t('edge.configScope') }}</span>
            <a-select v-model:value="selectedSite" :options="scopeOptions" class="scope-select" />
            <template v-if="selectedSite">
              <a-tag :color="hasCustom ? 'blue' : 'default'">{{ t(hasCustom ? 'edge.customPolicyTag' : 'edge.followGlobal') }}</a-tag>
              <a-button v-if="!hasCustom" size="small" type="primary" @click="customize">{{ t('edge.customizeSite') }}</a-button>
              <a-button v-else size="small" @click="restoreGlobal">{{ t('edge.restoreInherit') }}</a-button>
            </template>
            <span v-if="overrides" class="dim">{{ t('edge.overrideCount', { n: overrides }) }}</span>
          </div>
          <p class="dim scope-hint">{{ scopeHint }}</p>

          <div class="config-grid">
            <section v-if="activeProfile" class="config-block">
              <div class="block-head">
                <span class="block-title">{{ selectedSite || t('edge.defaultPolicy') }}<HelpTip :text="t('edge.policyHint')" :width="360" /></span>
                <a-tag :color="modeTagColor">{{ modeTagText }}</a-tag>
              </div>
              <a-form layout="vertical" class="form-grid cols-3">
                <a-form-item>
                  <template #label>{{ t('edge.mode') }}<HelpTip :text="t('edge.modeRelationHint')" :width="360" /></template>
                  <a-select v-model:value="activeProfile.mode" :options="options(['off','observe','block'])" :disabled="!canEdit" />
                </a-form-item>
                <a-form-item :label="t('edge.bodyLimitMode')">
                  <a-select :value="activeProfile.bodyLimitMode || 'off'" :options="options(['off','observe','block'])" :disabled="!canEdit" @change="(v: string) => setDisposition('body', v)" />
                </a-form-item>
                <a-form-item :label="t('edge.timeoutMode')">
                  <a-select :value="activeProfile.timeoutMode || 'off'" :options="options(['off','observe','block'])" :disabled="!canEdit" @change="(v: string) => setDisposition('timeout', v)" />
                </a-form-item>
                <a-form-item :label="t('edge.bodyLimit')">
                  <a-input-number v-model:value="activeProfile.bodyKB" :min="1" :max="16384" :precision="0" :disabled="!canEdit" />
                </a-form-item>
                <a-form-item :label="t('edge.parseMode')">
                  <a-select v-model:value="activeProfile.parseMode" :options="options(['off','observe','block'])" :disabled="!canEdit" />
                </a-form-item>
                <a-form-item :label="t('edge.inspection')">
                  <a-select v-model:value="activeProfile.inspection" :options="options(['off','observe','block'])" :disabled="!canEdit" />
                </a-form-item>
              </a-form>
              <p class="dim detect-note">{{ t('edge.bodyLimitHint') }}</p>
            </section>

            <section v-if="activeProfile" class="config-block cc-block">
              <div class="block-head">
                <span class="block-title">{{ t('edge.cc') }}<HelpTip :text="t('edge.rateHint')" /></span>
                <a-tag :color="ccOn ? 'green' : 'default'">{{ ccOn ? t('waf.pipeline.on') : t('waf.pipeline.off') }}</a-tag>
              </div>
              <a-form layout="vertical" class="form-grid cols-3">
                <a-form-item :label="t('edge.rate')"><a-input-number v-model:value="activeProfile.rate" :min="0" :max="100000" :disabled="!canEdit" /></a-form-item>
                <a-form-item :label="t('edge.burst')"><a-input-number v-model:value="activeProfile.burst" :min="0" :max="100000" :disabled="!canEdit" /></a-form-item>
                <a-form-item :label="t('edge.onLimit')"><a-select v-model:value="activeProfile.onLimit" :options="options(['log','limit','challenge','captcha','ban'])" :disabled="!canEdit" /></a-form-item>
              </a-form>
              <p class="dim detect-note">{{ t('edge.rateHint') }}</p>
            </section>
          </div>

          <ScopeAdvancedFields v-if="activeProfile" :profile="activeProfile" :config="draft" :disabled="!canEdit">
            <template #panels>
              <a-collapse-panel key="rules" class="detector-collapse" :header="t('edge.detectors') + ' · ' + ruleSummary">
                <p class="dim detector-note">{{ detectorModeNote }}</p>
                <div class="detector-grid">
                  <div v-for="(reason, id) in detectors" :key="id" class="detector-row" :class="{ 'detector-inactive': isExtendedRule(Number(id)) && activeProfile.inspection === 'off' }">
                    <span>{{ reasonText(Number(id), reason) }}</span>
                    <a-select :value="profileRuleMode(activeProfile, Number(id))" :options="ruleModeOptions" :disabled="!canEdit" @change="(v: string) => changeRule(Number(id), v)" />
                  </div>
                </div>
              </a-collapse-panel>
            </template>
          </ScopeAdvancedFields>
        </a-card>
      </section>

      <PolicySections :selected-site="selectedSite" @edit-site="editSiteFromOverview" />
    </section>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getQuiet } from '../api'
import { usePolling } from '../composables/usePolling'
import { useEdgeWaf } from '../composables/useEdgeWaf'
import {
  edgeURL, detectors, effectiveSiteProfile, ensureSiteProfile, inheritSitePolicy,
  profileRuleMode, setRuleMode, siteHasCustomPolicy,
  type DispositionMode, type EdgeHealth,
} from './edgeWaf'
import PolicySections from './waf/PolicySections.vue'
import ScopeAdvancedFields from './waf/ScopeAdvancedFields.vue'
import HelpTip from '../shared/ui/HelpTip.vue'

const { t } = useI18n()
const props = defineProps<{ active: boolean }>()
const {
  busy, saving, saveFailed, saveInvalid, incomplete, view, health, healthUnknown, draft,
  stale, healthLevel, healthShort, healthMessage, options, profile, domainNames,
  load, ensureLoaded, reload, markChanged,
} = useEdgeWaf()

const selectedSite = ref('')
const hasCustom = computed(() => !!draft.value && !!selectedSite.value && siteHasCustomPolicy(draft.value, selectedSite.value))
const canEdit = computed(() => !selectedSite.value || hasCustom.value)
const activeProfile = computed(() => {
  const d = draft.value
  if (!d) return undefined
  return selectedSite.value ? effectiveSiteProfile(d, selectedSite.value) : d.profiles[d.default]
})
const scopeOptions = computed(() => [
  { value: '', label: t('edge.globalScopeOption') },
  ...domainNames.value.map(d => ({ value: d.value, label: `${d.label} · ${t(siteHasCustomPolicy(draft.value!, d.value) ? 'edge.customPolicyTag' : 'edge.followGlobal')}` })),
])
const scopeHint = computed(() => t(!selectedSite.value ? 'edge.scopeGlobalHint' : hasCustom.value ? 'edge.scopeCustomHint' : 'edge.scopeFollowHint'))
const ruleModeOptions = computed(() => options(['block', 'observe', 'off']))
const ruleSummary = computed(() => {
  const p = activeProfile.value
  if (!p) return ''
  const counts = { block: 0, observe: 0, off: 0 }
  for (const id of Object.keys(detectors)) {
    const n = Number(id)
    if (p.mode === 'block' && isExtendedRule(n) && p.inspection === 'off') continue
    counts[profileRuleMode(p, n)]++
  }
  if (p.mode !== 'block') return t('edge.rulePresetSummary', counts)
  return t('edge.ruleActiveSummary', counts) + (p.inspection === 'off' ? t('edge.extendedInactiveSuffix') : '')
})
const detectorModeNote = computed(() => {
  const p = activeProfile.value
  if (!p || p.mode === 'off') return t('edge.modeOffRulesHint')
  if (p.mode === 'observe') return t('edge.modeObserveRulesHint')
  return t(p.inspection === 'off' ? 'edge.rulesActiveExtendedOffHint' : 'edge.detectorHint')
})
function isExtendedRule(id: number) { return id >= 910250 }
function reasonText(id: number, reason: string) {
  return `${t('edge.reason.' + reason)}${isExtendedRule(id) ? ' · ' + t('edge.extended') : ''}`
}
function customize() {
  if (draft.value && selectedSite.value) ensureSiteProfile(draft.value, selectedSite.value)
}
function restoreGlobal() {
  if (draft.value && selectedSite.value) inheritSitePolicy(draft.value, selectedSite.value)
}
function setDisposition(kind: 'body' | 'timeout', value: string) {
  const p = activeProfile.value
  if (!p) return
  const mode = value as DispositionMode
  if (kind === 'body') p.bodyLimitMode = mode
  else { p.timeoutMode = mode; p.failOpen = mode !== 'block' }
}
function changeRule(id: number, value: string) {
  if (activeProfile.value) setRuleMode(activeProfile.value, id, value as DispositionMode)
}
function jump(id: string) {
  document.getElementById(id)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}
function editSiteFromOverview(site: string) {
  selectedSite.value = site
  void nextTick(() => jump('waf-scope-card'))
}

const overrides = computed(() => Object.keys(draft.value?.sites || {}).length + (draft.value?.routes.length || 0))
const modeState = computed(() => profile.value?.mode === 'block' ? 'on' : profile.value?.mode === 'observe' ? 'warn' : 'off')
const pipelineModeText = computed(() => t(`edge.${profile.value?.mode || 'off'}`))
const modeText = computed(() => t(`edge.${activeProfile.value?.mode || 'off'}`))
const modeTagText = computed(() => activeProfile.value?.mode === 'block' || activeProfile.value?.mode === 'observe' ? modeText.value : t('waf.mode.closed'))
const modeTagColor = computed(() => activeProfile.value?.mode === 'block' ? 'red' : activeProfile.value?.mode === 'observe' ? 'orange' : 'default')
const ccOn = computed(() => ((activeProfile.value?.rate || activeProfile.value?.scopeRate || activeProfile.value?.maxPerIP || activeProfile.value?.maxConcurrent) || 0) > 0)
const ccState = computed(() => ccOn.value ? 'on' : 'off')
const ccTag = computed(() => ccOn.value ? t('waf.pipeline.on') : t('waf.pipeline.off'))
const enforceState = computed(() => healthLevel.value === 'success' ? 'on' : healthLevel.value === 'error' ? 'warn' : 'off')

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

watch(draft, () => { markChanged() }, { deep: true })
watch(() => props.active, on => {
  if (on) void ensureLoaded()
}, { immediate: true })
</script>

<style scoped>
.edge { display: grid; min-width: 0; grid-template-columns: minmax(0, 1fr); gap: 14px; }
.pipeline {
  display: flex; align-items: center; flex-wrap: wrap; gap: 8px;
  padding: 10px 12px; font-size: 12px;
  background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards);
}
.pipe-title { color: var(--color-slate); font-weight: 500; }
.pipe-node { display: inline-flex; align-items: center; gap: 6px; padding: 2px 9px; border-radius: 999px; background: rgba(128, 128, 128, 0.09); color: var(--color-ink); }
.pipe-dot { width: 6px; height: 6px; border-radius: 50%; background: #94a3b8; display: inline-block; }
.pipe-node.on .pipe-dot { background: #10b981; }
.pipe-node.warn .pipe-dot { background: #f59e0b; }
.pipe-node.off { color: var(--color-slate); }
.pipe-arrow { color: var(--color-slate); }
.pipe-tag { margin: 0; }
.pipe-refresh { margin-left: auto; }
.section-nav {
  display: flex; align-items: center; justify-content: space-between; gap: 12px;
  padding: 8px 12px; background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards);
}
.nav-links { display: flex; align-items: center; gap: 4px; min-width: 0; overflow-x: auto; scrollbar-width: none; }
.nav-links a { white-space: nowrap; padding: 4px 10px; border-radius: 6px; font-size: 12px; color: var(--color-slate); text-decoration: none; }
.nav-links a:hover { color: var(--color-ink); background: rgba(128, 128, 128, 0.09); }
.auto-save-hint { display: inline-flex; align-items: center; gap: 6px; white-space: nowrap; font-size: 12px; color: var(--color-slate); flex-shrink: 0; }
.auto-dot { width: 6px; height: 6px; border-radius: 50%; background: #10b981; display: inline-block; }
.policy-band { display: grid; gap: 12px; min-width: 0; scroll-margin-top: 16px; }
.band-head { display: flex; align-items: center; gap: 10px; padding: 4px 2px 0; }
.band-index { display: inline-flex; align-items: center; justify-content: center; width: 28px; height: 28px; border-radius: 8px; background: rgba(59, 130, 246, 0.14); color: #60a5fa; font-size: 13px; font-weight: 700; flex-shrink: 0; }
.band-title { margin: 0; font-size: 15px; font-weight: 600; color: var(--color-ink); line-height: 1.4; }
.band-sub { margin: 2px 0 0; font-size: 12px; color: var(--color-slate); line-height: 1.5; }
.config-card { scroll-margin-top: 16px; }
.config-card :deep(.ant-card-body) { padding-top: 12px; }
.scope-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 10px 12px; background: rgba(128, 128, 128, 0.06); border-radius: var(--radius-cards); }
.scope-label { font-size: 13px; font-weight: 600; color: var(--color-ink); }
.scope-select { width: min(100%, 380px); }
.scope-hint { margin: 8px 0 14px; line-height: 1.6; }
.detector-collapse { margin: 0 !important; }
.detector-note { margin: 0 0 10px; line-height: 1.6; }
.detector-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px 14px; }
.detector-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 12px; }
.detector-row > span { min-width: 0; overflow-wrap: anywhere; }
.detector-inactive > span { opacity: 0.65; }
.detector-row > .ant-select { width: 104px; flex-shrink: 0; }
.config-grid { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; }
.config-block { min-width: 0; }
.cc-block { border-top: 1px solid var(--border-card); padding-top: 12px; }
.block-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; min-height: 24px; margin-bottom: 8px; }
.block-title { display: inline-flex; align-items: center; gap: 2px; font-size: 13px; font-weight: 600; color: var(--color-ink); }
.form-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 0 14px; }
.form-grid .ant-input-number, .form-grid .ant-select { width: 100%; }
.dim { font-size: 12px; color: var(--color-slate); overflow-wrap: anywhere; }
.detect-note { margin: 0 0 4px; line-height: 1.6; }

@media (max-width: 767px) {
  .auto-save-hint { display: none; }
  .scope-select { width: 100%; }
  .detector-grid { grid-template-columns: minmax(0, 1fr); }
}
@media (max-width: 575px) {
  .form-grid, .form-grid.cols-3 { grid-template-columns: minmax(0, 1fr); }
}
</style>
