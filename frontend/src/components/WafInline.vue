<template>
  <a-spin :spinning="busy">
    <a-result v-if="!view || !draft || !health" status="info" :title="t('edge.unavailable')">
      <template #extra><a-button @click="load">{{ t('common.refresh') }}</a-button></template>
    </a-result>
    <section v-else class="edge" :style="wafSurfaceVars">
      <div class="status-bar">
        <div class="pipeline">
          <span class="pipe-node" :class="modeState"><i class="pipe-dot" aria-hidden="true"></i>{{ t('edge.pipeline.detect') }} · {{ pipelineModeText }}</span>
          <span class="pipe-arrow" aria-hidden="true">→</span>
          <span class="pipe-node" :class="ccState"><i class="pipe-dot" aria-hidden="true"></i>{{ t('edge.cc') }} · {{ ccTag }}</span>
          <span class="pipe-arrow" aria-hidden="true">→</span>
          <span class="pipe-node" :class="enforceState"><i class="pipe-dot" aria-hidden="true"></i>{{ t('edge.pipeline.enforce') }} · {{ healthShort }}</span>
          <HelpTip :text="healthMessage" :width="360" />
        </div>
        <div class="status-actions">
          <span class="save-pill" :class="saveState.tone" role="status" aria-live="polite" aria-atomic="true">
            <i class="save-dot" aria-hidden="true"></i>{{ saveState.label }}
          </span>
          <a-button size="small" class="pipe-refresh" :loading="busy" @click="reload">{{ t('common.refresh') }}</a-button>
        </div>
      </div>

      <a-alert v-if="props.active && stale" show-icon type="warning" :message="t('edge.stale')" />
      <a-alert v-if="props.active && saveInvalid" show-icon type="warning" :message="t('edge.invalidAutoSave')" />
      <a-alert v-if="props.active && saveFailed" show-icon type="error" :message="t('edge.saveFailed')" />
      <a-alert v-if="healthLevel === 'warning' || healthLevel === 'error'" :type="healthLevel" show-icon :message="healthMessage" />

      <div class="workspace">
        <aside class="workspace-side">
          <nav class="side-nav" :aria-label="t('edge.secNav')">
            <button
              v-for="item in sideItems"
              :key="item.key"
              type="button"
              class="side-link"
              :class="{ active: activeView === item.key }"
              :data-view="item.key"
              :aria-current="activeView === item.key ? 'page' : undefined"
              :aria-controls="`waf-view-${item.key}`"
              @click="setView(item.key)"
            >
              <component :is="item.icon" class="side-icon" aria-hidden="true" />
              <span class="side-label">{{ item.label }}</span>
              <a-tag v-if="item.tag" :color="item.tagColor">{{ item.tag }}</a-tag>
              <span v-else class="side-count">{{ item.count }}</span>
            </button>
          </nav>
          <div class="side-foot">
            <span>{{ t('edge.revisionSummary', { id: view.revision ?? '—' }) }}</span>
            <span>{{ t('edge.overrideCount', { n: overrides }) }}</span>
          </div>
        </aside>

        <main class="workspace-main">
          <section v-show="activeView === 'policy'" id="waf-view-policy" class="view-section">
            <div class="view-head">
              <h3 class="view-title">{{ t('edge.navPolicy') }}</h3>
              <p class="view-sub">{{ t('edge.band1Sub') }}</p>
            </div>
            <a-card id="waf-scope-card" size="small" class="config-card quick-config-card">
              <template #title>
                <span class="title-with-help">{{ t('edge.policyMainTitle') }}<HelpTip :text="t('edge.quickSyncHint')" :width="360" /></span>
              </template>
              <div class="scope-bar">
                <span class="scope-label">{{ t('edge.configScope') }}<HelpTip :text="scopeHint" :width="380" /></span>
                <a-select v-model:value="selectedSite" :options="scopeOptions" class="scope-select" />
                <template v-if="selectedSite">
                  <a-tag :color="hasCustom ? 'blue' : 'default'">{{ t(hasCustom ? 'edge.customPolicyTag' : 'edge.followGlobal') }}</a-tag>
                  <a-button v-if="!hasCustom" size="small" type="primary" @click="customize">{{ t('edge.customizeSite') }}</a-button>
                  <a-button v-else size="small" @click="restoreGlobal">{{ t('edge.restoreInherit') }}</a-button>
                </template>
                <span v-if="overrides" class="scope-count">{{ t('edge.overrideCount', { n: overrides }) }}</span>
              </div>

              <div v-if="activeProfile" class="active-scope">
                <div class="block-head">
                  <span class="block-title">
                    {{ selectedSite || t('edge.defaultPolicy') }}
                    <HelpTip :text="t('edge.policyHint')" :width="380" />
                  </span>
                </div>
                <ProfileCoreFields :profile="activeProfile" :disabled="!canEdit" />
                <ScopeAdvancedFields :profile="activeProfile" :config="draft" :disabled="!canEdit">
                  <template #panels>
                    <a-collapse-panel key="rules" class="detector-collapse">
                      <template #header>
                        <span class="panel-head">
                          <span class="panel-title">{{ t('edge.detectors') }}</span>
                          <a-tag>{{ ruleSummary }}</a-tag>
                        </span>
                      </template>
                      <template #extra><span @click.stop><HelpTip :text="t('edge.detectorHint')" :width="380" /></span></template>
                      <div class="detector-note">{{ detectorModeNote }}</div>
                      <div class="detector-grid">
                        <div v-for="(reason, id) in detectors" :key="id" class="detector-row" :class="{ 'detector-inactive': isExtendedRule(Number(id)) && activeProfile.inspection === 'off' }">
                          <span>{{ reasonText(Number(id), reason) }}</span>
                          <a-select :value="profileRuleMode(activeProfile, Number(id))" :options="ruleModeOptions" :disabled="!canEdit" @change="(v: string) => changeRule(Number(id), v)" />
                        </div>
                      </div>
                    </a-collapse-panel>
                  </template>
                </ScopeAdvancedFields>
              </div>
            </a-card>
          </section>

          <section v-show="activeView === 'templates'" id="waf-view-templates" class="view-section">
            <div class="view-head">
              <h3 class="view-title">{{ t('edge.templateLibraryTitle') }}</h3>
              <p class="view-sub">{{ t('edge.templatesSub') }}</p>
            </div>
            <PolicyTemplates />
          </section>

          <PolicySections :selected-site="selectedSite" :view="activeView" @edit-site="editSiteFromOverview" />
        </main>
      </div>
    </section>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { theme as antTheme } from 'ant-design-vue'
import { SafetyOutlined, GlobalOutlined, FilterOutlined, ProfileOutlined, ExperimentOutlined } from '@ant-design/icons-vue'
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
import ProfileCoreFields from './waf/ProfileCoreFields.vue'
import ScopeAdvancedFields from './waf/ScopeAdvancedFields.vue'
import PolicyTemplates from './waf/PolicyTemplates.vue'
import HelpTip from '../shared/ui/HelpTip.vue'

type ViewKey = 'policy' | 'coverage' | 'access' | 'templates' | 'verify'

const { t } = useI18n()
const { token } = antTheme.useToken()
const wafSurfaceVars = computed(() => ({ '--waf-card-bg': token.value.colorBgContainer } as Record<string, string>))
const props = defineProps<{ active: boolean }>()
const {
  busy, saving, saveFailed, saveInvalid, incomplete, view, health, healthUnknown, draft,
  stale, dirty, healthLevel, healthShort, healthMessage, options, profile, domainNames, advancedOpen,
  load, ensureLoaded, reload, markChanged,
} = useEdgeWaf()

const activeView = ref<ViewKey>('policy')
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
function changeRule(id: number, value: string) {
  if (activeProfile.value) setRuleMode(activeProfile.value, id, value as DispositionMode)
}
function prefersReducedMotion() {
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}
function scrollWorkspaceTop() {
  const ws = document.querySelector('.workspace')
  if (ws && ws.getBoundingClientRect().top < 72) {
    ws.scrollIntoView({ behavior: prefersReducedMotion() ? 'auto' : 'smooth', block: 'start' })
  }
}
function setView(key: ViewKey) {
  activeView.value = key
  void nextTick(scrollWorkspaceTop)
}
function editSiteFromOverview(site: string) {
  selectedSite.value = site
  activeView.value = 'policy'
  void nextTick(scrollWorkspaceTop)
}

const overrides = computed(() => Object.keys(draft.value?.sites || {}).length + (draft.value?.routes.length || 0))
const ruleCount = computed(() => draft.value?.rules.length || 0)
const templateCount = computed(() => Object.keys(draft.value?.profiles || {}).length)
const sideItems = computed(() => [
  {
    key: 'policy' as const, icon: SafetyOutlined, label: t('edge.navPolicy'),
    tag: t(`edge.${profile.value?.mode || 'off'}`),
    tagColor: profile.value?.mode === 'block' ? 'red' : profile.value?.mode === 'observe' ? 'orange' : 'default',
    count: 0,
  },
  { key: 'coverage' as const, icon: GlobalOutlined, label: t('edge.navCoverage'), tag: '', tagColor: '', count: domainNames.value.length },
  { key: 'access' as const, icon: FilterOutlined, label: t('edge.navAccess'), tag: '', tagColor: '', count: ruleCount.value },
  { key: 'templates' as const, icon: ProfileOutlined, label: t('edge.navTemplates'), tag: '', tagColor: '', count: templateCount.value },
  { key: 'verify' as const, icon: ExperimentOutlined, label: t('edge.navVerify'), tag: '', tagColor: '', count: view.value?.history?.length || 0 },
])

const saveState = computed(() => {
  if (stale.value) return { tone: 'danger', label: t('edge.saveState.stale') }
  if (saving.value) return { tone: 'info', label: t('edge.saveState.saving') }
  if (saveFailed.value) return { tone: 'danger', label: t('edge.saveState.failed') }
  if (saveInvalid.value) return { tone: 'warning', label: t('edge.saveState.invalid') }
  if (incomplete.value) return { tone: 'warning', label: t('edge.incompleteAutoSave') }
  if (dirty.value) return { tone: 'info', label: t('edge.saveState.pending') }
  return { tone: 'ok', label: t('edge.saveState.synced') }
})
const modeState = computed(() => profile.value?.mode === 'block' ? 'on' : profile.value?.mode === 'observe' ? 'warn' : 'off')
const pipelineModeText = computed(() => t(`edge.${profile.value?.mode || 'off'}`))
const ccOn = computed(() => ((activeProfile.value?.rate || activeProfile.value?.scopeRate || activeProfile.value?.maxPerIP || activeProfile.value?.maxConcurrent) || 0) > 0)
const ccState = computed(() => ccOn.value ? 'on' : 'off')
const ccTag = computed(() => ccOn.value ? t('waf.pipeline.on') : t('waf.pipeline.off'))
const enforceState = computed(() => healthLevel.value === 'success' ? 'on' : healthLevel.value === 'error' ? 'warn' : 'off')

watch(draft, () => { markChanged() }, { deep: true })
watch(() => props.active, on => {
  if (on) void ensureLoaded()
}, { immediate: true })
// 从日志标记误报或重复例外会自动展开例外：同时切到“访问与规则”面板，避免折叠在不显示的页面里。
watch(advancedOpen, keys => {
  if (keys.includes('exceptions')) activeView.value = 'access'
}, { immediate: true })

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
</script>

<style scoped>
.edge { display: grid; min-width: 0; grid-template-columns: minmax(0, 1fr); gap: 14px; }
.status-bar {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 16px;
  padding: 8px 12px; background: var(--waf-card-bg, var(--surface-card));
  border: 1px solid var(--border-card); border-radius: var(--radius-cards);
}
.pipeline { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; font-size: 12px; min-width: 0; }
.pipe-node { display: inline-flex; align-items: center; flex-shrink: 0; gap: 6px; padding: 2px 9px; border-radius: 999px; background: rgba(128, 128, 128, 0.09); color: var(--color-ink); white-space: nowrap; }
.pipe-dot { width: 6px; height: 6px; border-radius: 50%; background: #94a3b8; display: inline-block; }
.pipe-node.on .pipe-dot { background: #10b981; }
.pipe-node.warn .pipe-dot { background: #f59e0b; }
.pipe-node.off { color: var(--color-slate); }
.pipe-arrow { color: var(--color-slate); }
.status-actions { display: flex; align-items: center; flex-shrink: 0; gap: 10px; margin-left: auto; }
.save-pill { display: inline-flex; align-items: center; gap: 5px; padding: 2px 9px; border-radius: 999px; font-size: 12px; background: rgba(128, 128, 128, 0.08); color: var(--color-ink); white-space: nowrap; }
.save-dot { width: 6px; height: 6px; border-radius: 50%; background: #94a3b8; }
.save-pill.ok .save-dot { background: #10b981; }
.save-pill.info .save-dot { background: var(--color-action-blue); }
.save-pill.warning .save-dot { background: #f59e0b; }
.save-pill.danger .save-dot { background: #ef4444; }
.pipe-refresh { width: 58px; flex-shrink: 0; }

/* 左导航 + 单面板工作区：导航在独立列吸顶，不会覆盖右侧表单或键盘焦点。 */
.workspace { display: grid; grid-template-columns: 212px minmax(0, 1fr); gap: 16px; align-items: start; scroll-margin-top: 12px; }
.workspace-side { position: sticky; top: 0; display: grid; gap: 8px; min-width: 0; }
.side-nav { display: grid; gap: 4px; padding: 6px; background: var(--waf-card-bg, var(--surface-card)); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.side-link {
  position: relative; display: flex; align-items: center; gap: 8px; width: 100%; min-height: 40px;
  padding: 8px 10px; border: 0; border-radius: 8px; background: transparent; color: var(--color-ink);
  font-size: 13px; font-family: inherit; text-align: left; cursor: pointer;
  transition: background-color var(--motion-fast);
}
.side-link:hover { background: rgba(128, 128, 128, 0.08); }
.side-link.active { background: rgba(59, 130, 246, 0.13); font-weight: 600; }
.side-icon { flex-shrink: 0; font-size: 15px; color: var(--color-slate); }
.side-link.active .side-icon { color: var(--color-action-blue); }
.side-label { flex: 1 1 auto; min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.side-count { flex-shrink: 0; font-size: 12px; font-weight: 400; color: var(--color-slate); }
.side-link :deep(.ant-tag) { flex-shrink: 0; margin-inline-end: 0; font-size: 11px; line-height: 18px; padding: 0 6px; }
.side-foot { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 4px 8px; padding: 0 8px; font-size: 12px; color: var(--color-slate); }

.workspace-main { min-width: 0; }
.view-section { display: grid; gap: 12px; min-width: 0; scroll-margin-top: 12px; }
.view-head { display: grid; gap: 2px; padding: 2px 2px 0; }
.view-title { margin: 0; font-size: 15px; font-weight: 600; line-height: 1.4; color: var(--color-ink); }
.view-sub { margin: 0; font-size: 12px; line-height: 1.5; color: var(--color-slate); }
.title-with-help { display: inline-flex; align-items: center; gap: 2px; }
.config-card :deep(.ant-card-body) { padding-top: 12px; }
.scope-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 10px 12px; background: rgba(128, 128, 128, 0.06); border-radius: var(--radius-cards); }
.scope-label { display: inline-flex; align-items: center; gap: 2px; font-size: 13px; font-weight: 600; color: var(--color-ink); }
.scope-select { width: min(100%, 380px); }
.scope-count { font-size: 12px; color: var(--color-slate); }
.active-scope { margin-top: 10px; }
.block-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; min-height: 24px; margin-bottom: 6px; }
.block-title { display: inline-flex; align-items: center; gap: 2px; font-size: 13px; font-weight: 600; color: var(--color-ink); }
.detector-collapse { margin: 0 !important; }
.panel-head { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
.panel-title { font-weight: 500; }
.panel-head :deep(.ant-tag) { margin-inline-end: 0; font-weight: 400; font-size: 11px; }
.detector-note { margin: 0 0 10px; padding: 8px 10px; border-radius: 6px; background: rgba(128, 128, 128, 0.07); color: var(--color-slate); font-size: 12px; line-height: 1.6; }
.detector-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px 14px; }
.detector-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 12px; }
.detector-row > span { min-width: 0; overflow-wrap: anywhere; }
.detector-inactive > span { opacity: 0.65; }
.detector-row > .ant-select { width: 104px; flex-shrink: 0; }

@media (max-width: 991px) {
  .workspace { grid-template-columns: minmax(0, 1fr); gap: 12px; }
  .workspace-side { position: static; }
  .side-nav { display: flex; overflow-x: auto; padding: 4px; gap: 4px; scrollbar-width: thin; }
  .side-link { width: auto; flex: 0 0 auto; min-height: 36px; padding: 6px 10px; }
  .side-link.active { box-shadow: none; }
  .side-foot { display: none; }
}
@media (max-width: 767px) {
  .status-actions { margin-left: 0; }
  .detector-grid { grid-template-columns: minmax(0, 1fr); }
  .scope-select { width: 100%; }
}
</style>
